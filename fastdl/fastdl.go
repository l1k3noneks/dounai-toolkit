// Package fastdl 组件/更新包的快速下载引擎，三处共用：
// cloudflared（share.Downloader）、RIFE Range 抽取（interp）、
// 软件内更新包（update_download）。
//
// 旧实现慢的原因：源按序单连接下载、客户端无任何超时——github
// 直连慢/被墙时要等它慢慢磨完（甚至挂住）才轮到镜像；单连接
// 还会被 CDN/镜像按连接限速。fastdl 的打法：
//
//   - 多源并行竞速探测（官方/镜像 × 直连/本地代理车道），
//     2.5 秒内有可用源就开下，不等慢源超时；
//   - 分片并行 Range（默认 8 连接），快车道自动多拿分片，
//     慢/死车道冷却降权，分片失败快速换车道重下；
//   - 停滞看门狗：连接 8 秒没数据直接掐断换源，不长时间等；
//   - 尾部分片对冲：最后一个分片拖太久时用空闲连接重复下，
//     先到先得；
//   - 本地代理兜底：复用 update.go 的代理探测（环境变量→
//     系统代理→Clash 等常见端口，CONNECT 验证后才用）；
//   - 连接复用 + 大缓冲：同一车道共用 Transport 连接池。
//
// 校验不放松：Range 请求拿到 200（服务端不支持分段）绝不读
// 正文（防误下整包），该车道禁用分片；文件下载 SHA-256 不符
// 删除重下/报错，绝不启用。
package fastdl

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// ErrRangeUnsupported 所有车道都不支持 Range 分段（返回 200）。
// 文件下载可退回单流；远程 zip 抽取必须报错换源，防整包下载。
var ErrRangeUnsupported = errors.New("下载源不支持 Range 分段")

// Options 下载参数，零值即默认。
type Options struct {
	Workers      int          // 并行连接数，默认 16
	ChunkSize    int64        // 分片大小，0=按文件大小自适应（512KB~4MB）
	Client       *http.Client // 注入客户端（测试/自定义代理）；注入后不做代理探测
	DisableProxy bool         // 不探测本地代理车道
	ExpectedSize int64        // 期望总大小（清单钉死值）；探到的大小不符的源直接淘汰
	UserAgent    string
	ProbeTimeout time.Duration // 探测总上限，默认 7s（有可用源时 2.5s 就开下）
	StallTimeout time.Duration // 连接无数据停滞上限，默认 6s
	HedgeAfter   time.Duration // 尾部分片对冲触发，默认 2s
	// RejectContentType 返回 true 时该响应视为无效（如更新链接
	// 返回 HTML 确认页而不是文件）。
	RejectContentType func(string) bool
}

func (o Options) withDefaults() Options {
	if o.Workers <= 0 {
		o.Workers = 16
	}
	if o.Workers > 16 {
		o.Workers = 16
	}
	if o.ProbeTimeout <= 0 {
		o.ProbeTimeout = 7 * time.Second
	}
	if o.StallTimeout <= 0 {
		o.StallTimeout = 6 * time.Second
	}
	if o.HedgeAfter <= 0 {
		o.HedgeAfter = 2 * time.Second
	}
	if o.UserAgent == "" {
		o.UserAgent = "DounaiToolkit"
	}
	return o
}

// Progress 进度回调参数（速度为近几百毫秒的平滑值）。
type Progress struct {
	Downloaded int64
	Total      int64
	Percent    float64 // 0..100，Total 未知时为 0
	SpeedBps   float64
	SourceIdx  int // 当前最快车道的源序号（0 起）
	SourceURL  string
	Lanes      int // 参与下载的车道数（源 × 直连/代理）
}

// lane 一条下载车道：某个源 URL 经直连或某个本地代理。
type lane struct {
	url       string
	sourceIdx int
	proxy     string // ""=直连（仍尊重环境变量代理）
	client    *http.Client
	total     int64 // 探测到的总大小，0=未知
	rangeOK   bool  // 已确认/宣称支持 Range
	rangeDead bool  // 实测 Range 返回 200，分片禁用

	estBps        float64 // 预估吞吐（探测 TTFB 播种，分片实测修正）
	inflight      int
	failures      int
	cooldownUntil time.Time
}

// Session 一次下载任务的车道集合。NewSession 完成竞速探测后，
// 可并发调用 FetchRange（interp 多组件并行）或 DownloadFile；
// 全局连接数受 Workers 信号量限制，不会因并发组件翻倍。
type Session struct {
	opts  Options
	lanes []*lane
	total int64
	sem   chan struct{}
	mu    sync.Mutex // 保护 lane 的动态字段
}

// Total 探测/期望的文件总大小（0=未知）。
func (s *Session) Total() int64 { return s.total }

// Lanes 车道数。
func (s *Session) Lanes() int { return len(s.lanes) }

// newTransport 调优过的 Transport：短建连/握手/响应头超时快速
// 失败换源（旧实现无超时，慢源能挂几分钟），连接池复用 +
// 大读缓冲。proxy="" 时尊重环境变量代理。
func newTransport(proxy string) *http.Transport {
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		// 禁用 HTTP/2：多分片挤一条 h2 连接会共享拥塞窗口并被
		// CDN/镜像按连接限速，组件下载实测慢；HTTP/1.1 每分片
		// 独立 TCP 连接并行才是下载加速器的打法。
		TLSNextProto:          map[string]func(string, *tls.Conn) http.RoundTripper{},
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 8 * time.Second,
		ExpectContinueTimeout: time.Second,
		ReadBufferSize:        256 * 1024,
		WriteBufferSize:       64 * 1024,
		DisableCompression:    true, // 组件本身已压缩，避免 gzip 干扰 Range
	}
	if proxy != "" {
		if u, err := url.Parse("http://" + proxy); err == nil {
			tr.Proxy = http.ProxyURL(u)
		}
	}
	return tr
}

func (s *Session) newRequest(ctx context.Context, method, rawURL string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", s.opts.UserAgent)
	return req, nil
}

// probeResult 单车道探测结果。
type probeResult struct {
	l   *lane
	err error
}

// probeLane HEAD 探测（拿大小/Range 宣称/TTFB）；HEAD 被拒
// （403/405 等）时退回 GET Range 0-0 实测。传输层错误直接判死，
// 不再重试——快速失败正是竞速的意义。
func (s *Session) probeLane(ctx context.Context, l *lane) error {
	start := time.Now()
	req, err := s.newRequest(ctx, http.MethodHead, l.url)
	if err != nil {
		return err
	}
	resp, err := l.client.Do(req)
	if err != nil {
		return err
	}
	ct := resp.Header.Get("Content-Type")
	status := resp.StatusCode
	cl := resp.ContentLength
	acceptRanges := strings.Contains(strings.ToLower(resp.Header.Get("Accept-Ranges")), "bytes")
	resp.Body.Close()
	if s.opts.RejectContentType != nil && s.opts.RejectContentType(ct) {
		return fmt.Errorf("下载链接返回的不是文件（Content-Type: %s）", ct)
	}
	if status == http.StatusOK {
		l.total = cl
		if l.total < 0 {
			l.total = 0
		}
		l.rangeOK = acceptRanges
		l.estBps = estFromTTFB(time.Since(start))
		return nil
	}
	// HEAD 不可用：Range 0-0 实测（只读 1 字节，200 则不读正文）
	req, err = s.newRequest(ctx, http.MethodGet, l.url)
	if err != nil {
		return err
	}
	req.Header.Set("Range", "bytes=0-0")
	resp, err = l.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if s.opts.RejectContentType != nil &&
		s.opts.RejectContentType(resp.Header.Get("Content-Type")) {
		return fmt.Errorf("下载链接返回的不是文件（Content-Type: %s）",
			resp.Header.Get("Content-Type"))
	}
	switch resp.StatusCode {
	case http.StatusPartialContent:
		l.rangeOK = true
		if _, _, total, ok := parseContentRange(resp.Header.Get("Content-Range")); ok {
			l.total = total
		}
	case http.StatusOK:
		l.rangeOK = false
		l.rangeDead = true
		l.total = resp.ContentLength
		if l.total < 0 {
			l.total = 0
		}
	default:
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	l.estBps = estFromTTFB(time.Since(start))
	return nil
}

func estFromTTFB(d time.Duration) float64 {
	// TTFB 100ms→约 5MB/s，1s→约 0.9MB/s，仅作初始排序，
	// 分片实测吞吐会很快修正。
	return float64(1<<20) / (d.Seconds() + 0.1)
}

func isLoopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// NewSession 并行竞速探测全部源（直连 + 本地代理车道）。
// 有可用车道后最多再等 2.5 秒收集其它车道就开下；一个都
// 没有时最多等 ProbeTimeout。大小与 ExpectedSize 不符、或与
// 官方源大小不一致的车道淘汰（镜像内容不可信）。
func NewSession(ctx context.Context, urls []string, opts Options) (*Session, error) {
	if len(urls) == 0 {
		return nil, errors.New("没有下载源")
	}
	opts = opts.withDefaults()
	s := &Session{opts: opts, sem: make(chan struct{}, opts.Workers)}

	probeCtx, cancelProbe := context.WithCancel(ctx)
	defer cancelProbe()

	results := make(chan probeResult, 16)
	launch := func(l *lane) {
		go func() { results <- probeResult{l, s.probeLane(probeCtx, l)} }()
	}
	pending := 0
	for i, u := range urls {
		l := &lane{url: u, sourceIdx: i}
		if opts.Client != nil {
			l.client = opts.Client
		} else {
			l.client = &http.Client{Transport: newTransport("")}
		}
		launch(l)
		pending++
	}

	// 本地代理探测与直连探测并行；回环地址/注入客户端时跳过。
	proxyCh := make(chan string, 1)
	proxyDone := opts.Client != nil || opts.DisableProxy || isLoopbackURL(urls[0])
	if !proxyDone {
		host := ""
		if u, err := url.Parse(urls[0]); err == nil {
			host = u.Hostname()
		}
		go func() { proxyCh <- DetectProxy(probeCtx, host) }()
	} else {
		proxyCh <- ""
	}

	var okLanes []*lane
	var lastErr error
	proxyPending := 0
	start := time.Now()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
loop:
	for {
		elapsed := time.Since(start)
		switch {
		case pending == 0 && proxyDone && proxyPending == 0:
			break loop
		case len(okLanes) >= 2 && proxyDone && proxyPending == 0 &&
			elapsed > 700*time.Millisecond:
			break loop // 已有两条车道且代理车道已定，不等慢源
		case len(okLanes) > 0 && proxyDone && proxyPending == 0 &&
			elapsed > 1500*time.Millisecond:
			break loop // 已有可用车道且代理车道已定，不等慢源
		// 注意：代理探测未完成时绝不提前开下——直连 HEAD 能通
		// 不等于吞吐够，国内直连 github/镜像常是慢车道，本地
		// 代理车道往往快得多，提前结束会把快车道挤掉（实测慢）。
		// 无代理时本地端口拒绝连接很快，等待成本可忽略；
		// 有车道时总等待仍由下面 2.5s 上限兜底。
		case len(okLanes) > 0 && elapsed > 2500*time.Millisecond:
			break loop
		case elapsed > opts.ProbeTimeout:
			break loop
		}
		select {
		case r := <-results:
			pending--
			if r.l.proxy != "" {
				proxyPending--
			}
			if r.err != nil {
				lastErr = r.err
			} else {
				okLanes = append(okLanes, r.l)
			}
		case proxy := <-proxyCh:
			proxyDone = true
			if proxy != "" {
				for i, u := range urls {
					l := &lane{url: u, sourceIdx: i, proxy: proxy,
						client: &http.Client{Transport: newTransport(proxy)}}
					launch(l)
					pending++
					proxyPending++
				}
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-tick.C:
		}
	}
	cancelProbe()

	if len(okLanes) == 0 {
		if lastErr != nil {
			return nil, fmt.Errorf("全部下载源连不上：%w", lastErr)
		}
		return nil, errors.New("全部下载源连不上（探测超时）")
	}

	// 总大小裁决：期望值优先；否则以序号最小的源（官方）为准，
	// 大小对不上的镜像淘汰，避免分片混下不同文件。
	s.total = opts.ExpectedSize
	if s.total <= 0 {
		best := okLanes[0]
		for _, l := range okLanes {
			if l.total > 0 && (best.total <= 0 || l.sourceIdx < best.sourceIdx ||
				(l.sourceIdx == best.sourceIdx && l.proxy == "" && best.proxy != "")) {
				best = l
			}
		}
		s.total = best.total
	}
	var kept []*lane
	for _, l := range okLanes {
		if s.total > 0 && l.total > 0 && l.total != s.total {
			continue
		}
		kept = append(kept, l)
	}
	if len(kept) == 0 {
		return nil, fmt.Errorf("下载源文件大小与清单不符（期望 %d 字节），源不可信", s.total)
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].estBps > kept[j].estBps })
	if len(kept) > 5 {
		kept = kept[:5]
	}
	s.lanes = kept
	return s, nil
}

// pickLane 选一条车道：预估吞吐除以在途数最高者胜（快车道
// 自动多拿分片，慢车道自然少拿）；冷却中的车道最后考虑；
// exclude 为上次失败车道，有替代时避开。requireRange 时跳过
// 已确认不支持 Range 的车道。返回 nil 表示无可用车道。
func (s *Session) pickLane(exclude *lane, requireRange bool) *lane {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	var best, bestCooling *lane
	bestScore, bestCoolingScore := -1.0, -1.0
	for _, l := range s.lanes {
		if requireRange && l.rangeDead {
			continue
		}
		if l == exclude && len(s.lanes) > 1 {
			continue
		}
		score := l.estBps / float64(l.inflight+1)
		if now.Before(l.cooldownUntil) {
			if score > bestCoolingScore {
				bestCooling, bestCoolingScore = l, score
			}
			continue
		}
		if score > bestScore {
			best, bestScore = l, score
		}
	}
	if best == nil {
		best = bestCooling
	}
	if best != nil {
		best.inflight++
	}
	return best
}

// bestRangeLane 当前预估最快且支持 Range 的车道。
func (s *Session) bestRangeLane() *lane {
	s.mu.Lock()
	defer s.mu.Unlock()
	var best *lane
	for _, l := range s.lanes {
		if l.rangeDead {
			continue
		}
		if best == nil || l.estBps > best.estBps {
			best = l
		}
	}
	return best
}

// reserveLane 占用一条指定车道（单源重试用）。
func (s *Session) reserveLane(l *lane) {
	s.mu.Lock()
	l.inflight++
	s.mu.Unlock()
}

// releaseLane 分片结束：修正吞吐预估，失败降权+冷却。
func (s *Session) releaseLane(l *lane, bytes int64, dur time.Duration, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l.inflight > 0 {
		l.inflight--
	}
	if err == nil {
		l.failures = 0
		if dur > 0 && bytes > 0 {
			measured := float64(bytes) / dur.Seconds()
			l.estBps = 0.6*l.estBps + 0.4*measured
		}
		return
	}
	l.failures++
	l.estBps *= 0.5
	if l.estBps < 1024 {
		l.estBps = 1024
	}
	cool := time.Duration(l.failures) * time.Second
	if cool > 5*time.Second {
		cool = 5 * time.Second
	}
	l.cooldownUntil = time.Now().Add(cool)
}

func (s *Session) markRangeDead(l *lane) {
	s.mu.Lock()
	l.rangeDead = true
	l.rangeOK = false
	s.mu.Unlock()
}

func (s *Session) anyRangeLane() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range s.lanes {
		if !l.rangeDead {
			return true
		}
	}
	return false
}

// bestLaneInfo 当前最快车道的源信息（进度显示用）。
func (s *Session) bestLaneInfo() (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	best := s.lanes[0]
	for _, l := range s.lanes {
		if l.estBps > best.estBps {
			best = l
		}
	}
	return best.sourceIdx, best.url
}

// tracker 进度+速度平滑，回调串行化。
type tracker struct {
	s       *Session
	cb      func(Progress)
	total   int64
	mu      sync.Mutex
	done    int64
	speed   float64
	lastAt  time.Time
	lastGot int64
	lastRep time.Time
}

func newTracker(s *Session, total int64, cb func(Progress)) *tracker {
	return &tracker{s: s, cb: cb, total: total, lastAt: time.Now()}
}

// set 更新已下载字节（单调不减），节流 200ms 回调。
func (t *tracker) set(done int64, force bool) {
	if t.cb == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if done > t.done {
		t.done = done
	}
	now := time.Now()
	if !force && now.Sub(t.lastRep) < 200*time.Millisecond {
		return
	}
	if dt := now.Sub(t.lastAt).Seconds(); dt >= 0.1 {
		inst := float64(t.done-t.lastGot) / dt
		if t.speed == 0 {
			t.speed = inst
		} else {
			t.speed = 0.65*t.speed + 0.35*inst
		}
		t.lastAt = now
		t.lastGot = t.done
	}
	t.lastRep = now
	idx, u := t.s.bestLaneInfo()
	p := Progress{Downloaded: t.done, Total: t.total, SpeedBps: t.speed,
		SourceIdx: idx, SourceURL: u, Lanes: len(t.s.lanes)}
	if t.total > 0 {
		p.Percent = float64(t.done) / float64(t.total) * 100
		if p.Percent > 100 {
			p.Percent = 100
		}
	}
	t.cb(p)
}
