package fastdl

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// parseContentRange 解析 "bytes start-end/total"。
func parseContentRange(h string) (start, end, total int64, ok bool) {
	h = strings.TrimSpace(strings.TrimPrefix(h, "bytes "))
	slash := strings.LastIndex(h, "/")
	if slash < 0 {
		return 0, 0, 0, false
	}
	rng, tot := h[:slash], h[slash+1:]
	dash := strings.Index(rng, "-")
	if dash < 0 {
		return 0, 0, 0, false
	}
	var err error
	if start, err = strconv.ParseInt(rng[:dash], 10, 64); err != nil {
		return 0, 0, 0, false
	}
	if end, err = strconv.ParseInt(rng[dash+1:], 10, 64); err != nil {
		return 0, 0, 0, false
	}
	if tot != "*" {
		if total, err = strconv.ParseInt(tot, 10, 64); err != nil {
			return 0, 0, 0, false
		}
	}
	return start, end, total, true
}

// stallWatchdog 连接停滞看门狗：超过 stall 无新数据就 cancel。
type stallWatchdog struct {
	cancel context.CancelFunc
	stall  time.Duration
	mu     sync.Mutex
	last   time.Time
	stop   chan struct{}
	done   chan struct{}
}

func newStallWatchdog(cancel context.CancelFunc, stall time.Duration) *stallWatchdog {
	w := &stallWatchdog{cancel: cancel, stall: stall, last: time.Now(),
		stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(w.done)
		t := time.NewTicker(500 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-w.stop:
				return
			case now := <-t.C:
				w.mu.Lock()
				idle := now.Sub(w.last)
				w.mu.Unlock()
				if idle > w.stall {
					w.cancel()
					return
				}
			}
		}
	}()
	return w
}

func (w *stallWatchdog) touch() {
	w.mu.Lock()
	w.last = time.Now()
	w.mu.Unlock()
}

func (w *stallWatchdog) close() {
	close(w.stop)
	<-w.done
}

var errStalled = errors.New("连接停滞无数据，已掐断换源")

// fetchChunk 从一条车道 Range 下载 [start,end] 写入 w 的对应偏移。
// 返回 200（不支持 Range）时绝不读正文，返回 ErrRangeUnsupported。
func (s *Session) fetchChunk(ctx context.Context, l *lane, start, end int64,
	w io.WriterAt, partial func(int64)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := s.newRequest(ctx, http.MethodGet, l.url)
	if err != nil {
		return err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	resp, err := l.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return ErrRangeUnsupported // 不读正文，防整包下载
	}
	if resp.StatusCode != http.StatusPartialContent {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if s.opts.RejectContentType != nil &&
		s.opts.RejectContentType(resp.Header.Get("Content-Type")) {
		return fmt.Errorf("下载链接返回的不是文件（Content-Type: %s）",
			resp.Header.Get("Content-Type"))
	}
	if cr := resp.Header.Get("Content-Range"); cr != "" {
		cs, ce, ct, ok := parseContentRange(cr)
		if !ok || cs != start || ce != end || (ct > 0 && s.total > 0 && ct != s.total) {
			return fmt.Errorf("Content-Range 不符（%s），源不可信", cr)
		}
	}
	want := end - start + 1
	if resp.ContentLength >= 0 && resp.ContentLength != want {
		return fmt.Errorf("分片大小不符（%d ≠ %d），源不可信", resp.ContentLength, want)
	}
	wd := newStallWatchdog(cancel, s.opts.StallTimeout)
	defer wd.close()
	buf := make([]byte, 512*1024)
	var got int64
	for got < want {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			wd.touch()
			if got+int64(n) > want {
				return errors.New("下载体积超过预期，源不可信")
			}
			if _, err := w.WriteAt(buf[:n], start+got); err != nil {
				return err
			}
			got += int64(n)
			if partial != nil {
				partial(got)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			if ctx.Err() != nil && got < want {
				// 可能是看门狗掐的，也可能是上层取消/对冲落败，
				// 由调用方按 ctx 状态区分。
				return readErr
			}
			return readErr
		}
	}
	if got != want {
		return fmt.Errorf("分片不完整：%d/%d 字节", got, want)
	}
	return nil
}

// ---- 分片调度引擎 ----

type chunkTask struct {
	idx       int
	start     int64
	end       int64
	done      bool
	partial   int64 // 已见最大部分进度（进度显示用）
	attempts  int
	hedged    bool
	startedAt time.Time
	lastLane  *lane
	inflight  map[int]context.CancelFunc
}

type engine struct {
	s          *Session
	ctx        context.Context
	cancel     context.CancelFunc
	w          io.WriterAt
	base       int64 // 断点续传已完成字节（进度基数）
	total      int64
	chunks     []*chunkTask
	pending    []int
	doneCount  int
	fatal      error
	tracker    *tracker
	onDone     func(idx int)
	singleLane bool
	fixedLane  *lane
	lanesUsed  map[*lane]bool

	mu   sync.Mutex
	cond *sync.Cond
	seq  int
}

func (e *engine) downloadedLocked() int64 {
	var sum int64
	for _, c := range e.chunks {
		if c.done {
			sum += c.end - c.start + 1
		} else {
			sum += c.partial
		}
	}
	return e.base + sum
}

// run 执行分片下载。initialDone 为续传已完成分片（可 nil）。
func (e *engine) run(initialDone []bool) error {
	e.cond = sync.NewCond(&e.mu)
	if e.singleLane {
		e.fixedLane = e.s.bestRangeLane()
		if e.fixedLane == nil {
			return ErrRangeUnsupported
		}
	}
	e.lanesUsed = map[*lane]bool{}
	for i, c := range e.chunks {
		if initialDone != nil && i < len(initialDone) && initialDone[i] {
			c.done = true
			e.doneCount++
		} else {
			e.pending = append(e.pending, i)
		}
	}
	if e.tracker != nil {
		e.tracker.set(e.downloadedLocked(), true)
	}
	if e.doneCount == len(e.chunks) {
		return nil
	}
	// 定时唤醒：让空闲 worker 检查尾部分片对冲时机。
	stopTick := make(chan struct{})
	go func() {
		t := time.NewTicker(250 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-stopTick:
				return
			case <-t.C:
				e.mu.Lock()
				e.cond.Broadcast()
				e.mu.Unlock()
			}
		}
	}()
	defer close(stopTick)

	workers := e.s.opts.Workers
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.worker()
		}()
	}
	wg.Wait()
	if e.fatal != nil {
		return e.fatal
	}
	if e.ctx.Err() != nil {
		return e.ctx.Err()
	}
	if e.tracker != nil {
		e.tracker.set(e.base+e.total, true)
	}
	return nil
}

func (e *engine) setFatalLocked(err error) {
	if e.fatal == nil {
		e.fatal = err
	}
	e.cancel()
	e.cond.Broadcast()
}

// pickTask 取一个待下分片；没有待下分片时，若某在途分片拖太久
// 且尚未对冲，返回它做对冲重复下载。返回 nil 表示暂无活干。
func (e *engine) pickTask() *chunkTask {
	if len(e.pending) > 0 {
		idx := e.pending[0]
		e.pending = e.pending[1:]
		return e.chunks[idx]
	}
	now := time.Now()
	for _, c := range e.chunks {
		if c.done || c.hedged || len(c.inflight) != 1 {
			continue
		}
		if now.Sub(c.startedAt) > e.s.opts.HedgeAfter {
			c.hedged = true
			return c
		}
	}
	return nil
}

func (e *engine) worker() {
	maxAttempts := 6 + len(e.s.lanes)
	for {
		e.mu.Lock()
		for e.fatal == nil && e.doneCount < len(e.chunks) && e.ctx.Err() == nil {
			if task := e.pickTask(); task != nil {
				e.mu.Unlock()
				e.attempt(task, maxAttempts)
				e.mu.Lock()
				continue
			}
			e.cond.Wait()
		}
		e.mu.Unlock()
		return
	}
}

func (e *engine) attempt(task *chunkTask, maxAttempts int) {
	// 全局连接预算（多组件并发时不翻倍）
	select {
	case e.s.sem <- struct{}{}:
	case <-e.ctx.Done():
		return
	}
	defer func() { <-e.s.sem }()

	e.mu.Lock()
	if task.done || e.fatal != nil {
		e.mu.Unlock()
		return
	}
	exclude := task.lastLane
	if e.singleLane {
		exclude = nil
	}
	e.mu.Unlock()

	var l *lane
	if e.singleLane {
		// 只用最快车道（混源校验失败后的单源重试），全程不换源
		l = e.fixedLane
		e.s.reserveLane(l)
	} else {
		l = e.s.pickLane(exclude, true)
		if l == nil && exclude != nil {
			l = e.s.pickLane(nil, true)
		}
	}
	if l == nil {
		e.mu.Lock()
		e.setFatalLocked(ErrRangeUnsupported)
		e.mu.Unlock()
		return
	}

	attemptCtx, cancel := context.WithCancel(e.ctx)
	e.mu.Lock()
	if task.done || e.fatal != nil {
		e.mu.Unlock()
		cancel()
		e.s.releaseLane(l, 0, 0, nil)
		return
	}
	e.seq++
	id := e.seq
	if task.inflight == nil {
		task.inflight = map[int]context.CancelFunc{}
	}
	if len(task.inflight) == 0 {
		task.startedAt = time.Now()
	}
	task.inflight[id] = cancel
	task.attempts++
	task.lastLane = l
	e.lanesUsed[l] = true
	e.mu.Unlock()

	start := time.Now()
	err := e.s.fetchChunk(attemptCtx, l, task.start, task.end, e.w,
		func(got int64) {
			e.mu.Lock()
			if got > task.partial && !task.done {
				task.partial = got
				if e.tracker != nil {
					e.tracker.set(e.downloadedLocked(), false)
				}
			}
			e.mu.Unlock()
		})
	dur := time.Since(start)
	stalled := attemptCtx.Err() != nil
	cancel()

	e.mu.Lock()
	delete(task.inflight, id)
	alreadyDone := task.done
	e.mu.Unlock()

	if err == nil {
		e.s.releaseLane(l, task.end-task.start+1, dur, nil)
		e.mu.Lock()
		if !task.done {
			task.done = true
			task.partial = task.end - task.start + 1
			e.doneCount++
			for _, c := range task.inflight {
				c() // 对冲落败者掐断
			}
			if e.onDone != nil {
				e.onDone(task.idx)
			}
			if e.tracker != nil {
				e.tracker.set(e.downloadedLocked(), false)
			}
		}
		e.cond.Broadcast()
		e.mu.Unlock()
		return
	}

	if stalled && e.ctx.Err() == nil && !alreadyDone && !errors.Is(err, ErrRangeUnsupported) {
		err = errStalled // 看门狗掐断
	}
	// 失败：对冲落败/上层取消不算车道过错
	if alreadyDone || e.ctx.Err() != nil {
		e.s.releaseLane(l, 0, 0, nil)
		e.mu.Lock()
		e.cond.Broadcast()
		e.mu.Unlock()
		return
	}
	if errors.Is(err, ErrRangeUnsupported) {
		e.s.markRangeDead(l)
	}
	e.s.releaseLane(l, 0, dur, err)

	e.mu.Lock()
	defer e.mu.Unlock()
	if task.done {
		e.cond.Broadcast()
		return
	}
	if !e.s.anyRangeLane() {
		e.setFatalLocked(ErrRangeUnsupported)
		return
	}
	if len(task.inflight) == 0 {
		if task.attempts >= maxAttempts {
			e.setFatalLocked(fmt.Errorf("分片下载多次失败：%w", err))
			return
		}
		task.hedged = false
		e.pending = append(e.pending, task.idx)
	}
	e.cond.Broadcast()
}

// chunkSizeFor 自适应分片：约 6×连接数个分片便于负载均衡
// 与尾部对冲，钳制在 256KB~4MB（太小请求开销大，太大慢
// 车道一个分片拖几秒、尾部拖慢整包）。
func (s *Session) chunkSizeFor(total int64) int64 {
	if s.opts.ChunkSize > 0 {
		return s.opts.ChunkSize
	}
	cs := total / int64(s.opts.Workers*6)
	if cs < 256*1024 {
		cs = 256 * 1024
	}
	if cs > 4*1024*1024 {
		cs = 4 * 1024 * 1024
	}
	return cs
}

func splitChunks(start, end, chunkSize int64) []*chunkTask {
	var out []*chunkTask
	for off := start; off <= end; off += chunkSize {
		ce := off + chunkSize - 1
		if ce > end {
			ce = end
		}
		out = append(out, &chunkTask{idx: len(out), start: off, end: ce})
	}
	return out
}

// FetchOptions 单次 Range 抽取参数。
type FetchOptions struct {
	SingleLane bool // 只用最快车道（混源校验失败后重试）
}

// FetchRange 并行分片下载远程文件 [start,end] 到内存。
// 任一车道返回 200 都不读正文；全部不支持 Range 时返回
// ErrRangeUnsupported（防整包下载逻辑不破）。
func (s *Session) FetchRange(ctx context.Context, start, end int64,
	progress func(Progress)) ([]byte, error) {
	return s.FetchRangeOpts(ctx, start, end, FetchOptions{}, progress)
}

// FetchRangeOpts 同 FetchRange，可指定单车道。
func (s *Session) FetchRangeOpts(ctx context.Context, start, end int64,
	fo FetchOptions, progress func(Progress)) ([]byte, error) {
	if end < start {
		return nil, fmt.Errorf("Range 不合法：%d-%d", start, end)
	}
	total := end - start + 1
	buf := make([]byte, total)
	w := &sliceWriterAt{buf: buf, base: start}
	ectx, cancel := context.WithCancel(ctx)
	defer cancel()
	e := &engine{s: s, ctx: ectx, cancel: cancel, w: w, total: total,
		chunks:  splitChunks(start, end, s.chunkSizeFor(total)),
		tracker: newTracker(s, total, progress), singleLane: fo.SingleLane}
	if err := e.run(nil); err != nil {
		return nil, err
	}
	return buf, nil
}

type sliceWriterAt struct {
	buf  []byte
	base int64
}

func (w *sliceWriterAt) WriteAt(p []byte, off int64) (int, error) {
	return copy(w.buf[off-w.base:], p), nil
}

// ---- 文件下载（断点续传 + SHA 校验） ----

type partState struct {
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	ChunkSize int64  `json:"chunk_size"`
	Done      []bool `json:"done"`
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.CopyBuffer(h, f, make([]byte, 1024*1024)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// DownloadFile 下载完整文件到 dest：大小已知且源支持 Range 时
// 分片并行（.part + .part.state 断点续传），否则单流续传。
// sha 非空时校验通过才落盘；混源分片校验失败自动单源重下一次。
func (s *Session) DownloadFile(ctx context.Context, dest string,
	size int64, sha string, progress func(Progress)) error {
	return s.downloadFile(ctx, dest, size, sha, progress, false)
}

func (s *Session) downloadFile(ctx context.Context, dest string,
	size int64, sha string, progress func(Progress), singleLaneRetry bool) error {
	if size <= 0 {
		size = s.total
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	part := dest + ".part"
	const chunkThreshold = 2 * 1024 * 1024
	if size >= chunkThreshold && s.anyRangeLane() {
		lanesUsed, err := s.downloadChunked(ctx, part, size, sha, progress, singleLaneRetry)
		if err == nil {
			return s.installPart(part, dest, size, sha, progress)
		}
		if errors.Is(err, ErrRangeUnsupported) {
			// 源其实不支持分段：退回单流（整文件本就是要下的）
			_ = os.Remove(part + ".state")
			return s.downloadSingle(ctx, dest, size, sha, progress)
		}
		if errors.Is(err, errSHAMismatch) && lanesUsed > 1 && !singleLaneRetry {
			// 分片混源可能混入不同文件：单源重下一次再判
			_ = os.Remove(part)
			_ = os.Remove(part + ".state")
			return s.downloadFile(ctx, dest, size, sha, progress, true)
		}
		return err
	}
	return s.downloadSingle(ctx, dest, size, sha, progress)
}

var errSHAMismatch = errors.New("SHA-256 校验不通过")

// installPart 校验（chunked 路径已校过则 sha 传空跳过）并落盘。
func (s *Session) installPart(part, dest string, size int64, sha string,
	progress func(Progress)) error {
	_ = os.Remove(part + ".state")
	_ = os.Remove(dest)
	if err := os.Rename(part, dest); err != nil {
		return err
	}
	if progress != nil {
		idx, u := s.bestLaneInfo()
		progress(Progress{Downloaded: size, Total: size, Percent: 100,
			SourceIdx: idx, SourceURL: u, Lanes: len(s.lanes)})
	}
	return nil
}

// downloadChunked 分片并行下载到 part 并校验 SHA（sha 非空时）。
// 返回实际用过的车道数。失败保留 part+state 供续传（SHA 不符除外，
// 由调用方决定删/重下）。
func (s *Session) downloadChunked(ctx context.Context, part string,
	size int64, sha string, progress func(Progress), singleLane bool) (int, error) {
	chunkSize := s.chunkSizeFor(size)
	chunks := splitChunks(0, size-1, chunkSize)
	done := make([]bool, len(chunks))
	statePath := part + ".state"

	var partSize int64 = -1
	if info, err := os.Stat(part); err == nil {
		partSize = info.Size()
	}
	resumed := false
	if partSize == size {
		if st, err := readPartState(statePath); err == nil &&
			st.Size == size && st.ChunkSize == chunkSize &&
			strings.EqualFold(st.SHA256, sha) && len(st.Done) == len(chunks) {
			copy(done, st.Done)
			resumed = true
		} else if sha != "" {
			// 无状态但大小已满：可能是旧版下完未校验，先验哈希
			if hash, err := fileSHA256(part); err == nil &&
				strings.EqualFold(hash, sha) {
				for i := range done {
					done[i] = true
				}
				resumed = true
			}
		}
	} else if partSize > 0 && partSize < size {
		// 旧版单流 .part 前缀：整分片在前缀内的视为完成
		for i, c := range chunks {
			if c.end < partSize {
				done[i] = true
			}
		}
		resumed = true
	}
	_ = resumed

	f, err := os.OpenFile(part, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return 0, err
	}
	if err := f.Truncate(size); err != nil {
		_ = f.Close()
		return 0, err
	}

	var base int64
	for i, c := range chunks {
		if done[i] {
			base += c.end - c.start + 1
		}
	}
	// engine 进度 = 全部已完成分片（含续传）之和，不另加 base，
	// 避免重复计数；tracker 预置 base 免得速度首采样虚高。
	tracker := newTracker(s, size, progress)
	tracker.done = base
	tracker.lastGot = base

	var stateMu sync.Mutex
	persist := func() {
		stateMu.Lock()
		defer stateMu.Unlock()
		st := partState{Size: size, SHA256: sha, ChunkSize: chunkSize, Done: done}
		if data, err := json.Marshal(st); err == nil {
			tmp := statePath + ".tmp"
			if os.WriteFile(tmp, data, 0o644) == nil {
				_ = os.Rename(tmp, statePath)
			}
		}
	}
	persist()

	ectx, cancel := context.WithCancel(ctx)
	defer cancel()
	e := &engine{s: s, ctx: ectx, cancel: cancel, w: f,
		total: size, chunks: chunks, tracker: tracker,
		singleLane: singleLane,
		onDone: func(idx int) {
			stateMu.Lock()
			done[idx] = true
			stateMu.Unlock()
			persist()
		}}
	runErr := e.run(done)
	closeErr := f.Close()
	if runErr != nil {
		return len(e.lanesUsed), runErr
	}
	if closeErr != nil {
		return len(e.lanesUsed), closeErr
	}
	if sha != "" {
		hash, err := fileSHA256(part)
		if err != nil {
			return len(e.lanesUsed), err
		}
		if !strings.EqualFold(hash, sha) {
			return len(e.lanesUsed),
				fmt.Errorf("%w（期望 %s，实际 %s）", errSHAMismatch, sha, hash)
		}
	}
	return len(e.lanesUsed), nil
}

func readPartState(path string) (partState, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return partState{}, err
	}
	var st partState
	err = json.Unmarshal(data, &st)
	return st, err
}

// downloadSingle 单流下载（小文件/源不支持 Range/大小未知）：
// .part 前缀断点续传，失败换车道续传，不长时间等慢源
// （停滞看门狗 + 车道冷却）。
func (s *Session) downloadSingle(ctx context.Context, dest string,
	size int64, sha string, progress func(Progress)) error {
	part := dest + ".part"
	tracker := newTracker(s, size, progress)
	attempts := len(s.lanes) + 2
	if attempts < 3 {
		attempts = 3
	}
	hadResume := false
	if info, err := os.Stat(part); err == nil && info.Size() > 0 &&
		(size <= 0 || info.Size() < size) {
		hadResume = true
	}
	var lastErr error
	var lastLane *lane
	for attempt := 0; attempt < attempts; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		l := s.pickLane(lastLane, false)
		if l == nil {
			break
		}
		lastLane = l
		err := s.singleAttempt(ctx, l, part, size, tracker)
		if err == nil {
			// 完成：校验+落盘
			if sha != "" {
				hash, herr := fileSHA256(part)
				if herr != nil {
					return herr
				}
				if !strings.EqualFold(hash, sha) {
					_ = os.Remove(part)
					if hadResume && attempt == 0 {
						// 续传前缀可能已损坏：从头重下一次
						hadResume = false
						lastErr = errSHAMismatch
						continue
					}
					return fmt.Errorf("%w（期望 %s，实际 %s），已删除",
						errSHAMismatch, sha, hash)
				}
			}
			finalSize := size
			if info, err := os.Stat(part); err == nil {
				finalSize = info.Size()
			}
			return s.installPart(part, dest, finalSize, "", progress)
		}
		lastErr = err
		if errors.Is(err, errOversize) {
			_ = os.Remove(part)
			return err
		}
		// 其它错误保留 .part，换车道续传
	}
	if lastErr != nil {
		return lastErr
	}
	return errors.New("下载失败：无可用源")
}

var errOversize = errors.New("下载体积超过清单大小，源不可信")

// singleAttempt 一条车道单流续传一次。
func (s *Session) singleAttempt(ctx context.Context, l *lane, part string,
	size int64, tracker *tracker) error {
	select {
	case s.sem <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.sem }()

	var offset int64
	if info, err := os.Stat(part); err == nil {
		if size > 0 && info.Size() > size {
			_ = os.Remove(part)
		} else {
			offset = info.Size()
		}
	}
	if size > 0 && offset == size {
		s.releaseLane(l, 0, 0, nil)
		return nil // 已下完，走校验
	}

	actx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := s.newRequest(actx, http.MethodGet, l.url)
	if err != nil {
		s.releaseLane(l, 0, 0, err)
		return err
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	start := time.Now()
	resp, err := l.client.Do(req)
	if err != nil {
		s.releaseLane(l, 0, time.Since(start), err)
		return err
	}
	defer resp.Body.Close()
	if s.opts.RejectContentType != nil &&
		s.opts.RejectContentType(resp.Header.Get("Content-Type")) {
		err := fmt.Errorf("下载链接返回的不是文件（Content-Type: %s）",
			resp.Header.Get("Content-Type"))
		s.releaseLane(l, 0, time.Since(start), err)
		return err
	}
	switch {
	case resp.StatusCode == http.StatusPartialContent:
		if cr := resp.Header.Get("Content-Range"); cr != "" {
			if cs, _, _, ok := parseContentRange(cr); ok && cs != offset {
				err := fmt.Errorf("Content-Range 起点不符（%s），源不可信", cr)
				s.releaseLane(l, 0, time.Since(start), err)
				return err
			}
		}
	case resp.StatusCode == http.StatusOK:
		offset = 0 // 不支持 Range，从头来
	case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable &&
		size > 0 && offset == size:
		s.releaseLane(l, 0, 0, nil)
		return nil
	default:
		err := fmt.Errorf("HTTP %d", resp.StatusCode)
		s.releaseLane(l, 0, time.Since(start), err)
		return err
	}

	flags := os.O_CREATE | os.O_WRONLY
	if offset == 0 {
		flags |= os.O_TRUNC
	} else {
		flags |= os.O_APPEND
	}
	f, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		s.releaseLane(l, 0, 0, err)
		return err
	}
	wd := newStallWatchdog(cancel, s.opts.StallTimeout)
	defer wd.close()
	downloaded := offset
	tracker.set(downloaded, true)
	buf := make([]byte, 1024*1024)
	var readErr error
	for {
		var n int
		n, readErr = resp.Body.Read(buf)
		if n > 0 {
			wd.touch()
			if _, err := f.Write(buf[:n]); err != nil {
				_ = f.Close()
				s.releaseLane(l, downloaded-offset, time.Since(start), err)
				return err
			}
			downloaded += int64(n)
			if size > 0 && downloaded > size {
				_ = f.Close()
				s.releaseLane(l, downloaded-offset, time.Since(start), errOversize)
				return errOversize
			}
			tracker.set(downloaded, false)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			break
		}
	}
	closeErr := f.Close()
	if readErr != nil && readErr != io.EOF {
		if ctx.Err() != nil {
			s.releaseLane(l, 0, 0, nil)
			return ctx.Err()
		}
		err := readErr
		if actx.Err() != nil {
			err = errStalled
		}
		s.releaseLane(l, downloaded-offset, time.Since(start), err)
		return err
	}
	if closeErr != nil {
		s.releaseLane(l, downloaded-offset, time.Since(start), closeErr)
		return closeErr
	}
	if size > 0 && downloaded != size {
		err := fmt.Errorf("下载不完整：%d/%d 字节", downloaded, size)
		s.releaseLane(l, downloaded-offset, time.Since(start), err)
		return err
	}
	s.releaseLane(l, downloaded-offset, time.Since(start), nil)
	tracker.set(downloaded, true)
	return nil
}
