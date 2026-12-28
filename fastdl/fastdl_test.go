package fastdl

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func payload(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*31 + i>>8)
	}
	return b
}

func shaHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// 多源分片并行：两个源都应收到 Range 请求，内容拼对，进度带速度。
func TestChunkedMultiSource(t *testing.T) {
	data := payload(8 << 20)
	var ranges1, ranges2 atomic.Int32
	mk := func(counter *atomic.Int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Range") != "" {
				counter.Add(1)
			}
			http.ServeContent(w, r, "f.bin", time.Time{}, bytes.NewReader(data))
		}))
	}
	s1, s2 := mk(&ranges1), mk(&ranges2)
	defer s1.Close()
	defer s2.Close()

	sess, err := NewSession(context.Background(), []string{s1.URL, s2.URL},
		Options{ExpectedSize: int64(len(data))})
	if err != nil {
		t.Fatal(err)
	}
	if sess.Lanes() != 2 {
		t.Fatalf("lanes=%d want 2", sess.Lanes())
	}
	dest := filepath.Join(t.TempDir(), "f.bin")
	var last Progress
	err = sess.DownloadFile(context.Background(), dest, int64(len(data)), shaHex(data),
		func(p Progress) { last = p })
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(dest)
	if !bytes.Equal(got, data) {
		t.Fatal("内容不一致")
	}
	if ranges1.Load() == 0 || ranges2.Load() == 0 {
		t.Errorf("两源都应参与分片：%d/%d", ranges1.Load(), ranges2.Load())
	}
	if last.Percent != 100 || last.Lanes != 2 {
		t.Errorf("进度不对：%+v", last)
	}
	if _, err := os.Stat(dest + ".part"); !os.IsNotExist(err) {
		t.Error(".part 应已落盘改名")
	}
	if _, err := os.Stat(dest + ".part.state"); !os.IsNotExist(err) {
		t.Error(".part.state 应已删除")
	}
}

// 服务端不支持 Range：FetchRange 绝不读整包正文并报错；
// DownloadFile 退回单流成功。
func TestRangeUnsupported(t *testing.T) {
	data := payload(4 << 20)
	var served atomic.Int64
	var slowMode atomic.Bool
	slowMode.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", fmt.Sprint(len(data)))
			return
		}
		if slowMode.Load() {
			// 忽略 Range 整包慢速返回：客户端若真读正文会被拖住
			w.Header().Set("Content-Length", fmt.Sprint(len(data)))
			w.WriteHeader(http.StatusOK)
			for off := 0; off < len(data); off += 65536 {
				n, err := w.Write(data[off : off+65536])
				served.Add(int64(n))
				if err != nil {
					return
				}
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				select {
				case <-time.After(50 * time.Millisecond):
				case <-r.Context().Done():
					return
				}
			}
			return
		}
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	sess, err := NewSession(context.Background(), []string{srv.URL},
		Options{ExpectedSize: int64(len(data))})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := sess.FetchRange(context.Background(), 0, 1023, nil); !errors.Is(err, ErrRangeUnsupported) {
		t.Fatalf("FetchRange 应报 ErrRangeUnsupported，got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("Range 抽取不应读整包正文，耗时 %v served=%d", elapsed, served.Load())
	}
	slowMode.Store(false)
	dest := filepath.Join(t.TempDir(), "f.bin")
	if err := sess.DownloadFile(context.Background(), dest, int64(len(data)), shaHex(data), nil); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(dest)
	if !bytes.Equal(got, data) {
		t.Fatal("单流退回内容不一致")
	}
}

// 慢源竞速：一个源 HEAD 挂 5 秒，另一个秒回，NewSession 不应等它。
func TestProbeRaceFastFail(t *testing.T) {
	data := payload(1 << 20)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(5 * time.Second):
		case <-r.Context().Done():
			return
		}
		http.ServeContent(w, r, "f.bin", time.Time{}, bytes.NewReader(data))
	}))
	defer slow.Close()
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "f.bin", time.Time{}, bytes.NewReader(data))
	}))
	defer fast.Close()

	start := time.Now()
	sess, err := NewSession(context.Background(), []string{slow.URL, fast.URL},
		Options{ExpectedSize: int64(len(data))})
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Errorf("竞速探测等太久：%v", elapsed)
	}
	dest := filepath.Join(t.TempDir(), "f.bin")
	if err := sess.DownloadFile(context.Background(), dest, int64(len(data)), shaHex(data), nil); err != nil {
		t.Fatal(err)
	}
}

// 停滞换源：一个源分片请求挂住不发数据，看门狗掐断后由另一源补齐。
func TestStallRequeue(t *testing.T) {
	data := payload(4 << 20)
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", fmt.Sprint(len(data)))
			w.Header().Set("Accept-Ranges", "bytes")
			return
		}
		// 宣称分片却不发数据，挂到客户端断开
		rng := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %s/%d", rng, len(data)))
		w.WriteHeader(http.StatusPartialContent)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	defer hang.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "f.bin", time.Time{}, bytes.NewReader(data))
	}))
	defer good.Close()

	sess, err := NewSession(context.Background(), []string{hang.URL, good.URL},
		Options{ExpectedSize: int64(len(data)), StallTimeout: 400 * time.Millisecond,
			HedgeAfter: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	dest := filepath.Join(t.TempDir(), "f.bin")
	if err := sess.DownloadFile(context.Background(), dest, int64(len(data)), shaHex(data), nil); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("停滞换源太慢：%v", elapsed)
	}
	got, _ := os.ReadFile(dest)
	if !bytes.Equal(got, data) {
		t.Fatal("内容不一致")
	}
}

// 断点续传：预置 .part + state（半数分片完成），只下剩余分片。
func TestChunkedResume(t *testing.T) {
	data := payload(4 << 20)
	var served atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.Header.Get("Range") != "" {
			// 粗算服务字节：ServeContent 前无法预知，改数请求数
			served.Add(1)
		}
		http.ServeContent(w, r, "f.bin", time.Time{}, bytes.NewReader(data))
	}))
	defer srv.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "f.bin")
	part := dest + ".part"
	chunkSize := int64(512 * 1024)
	nChunks := int(int64(len(data)) / chunkSize)
	done := make([]bool, nChunks)
	partData := make([]byte, len(data))
	for i := 0; i < nChunks/2; i++ {
		done[i] = true
		copy(partData[i*int(chunkSize):], data[i*int(chunkSize):(i+1)*int(chunkSize)])
	}
	if err := os.WriteFile(part, partData, 0o644); err != nil {
		t.Fatal(err)
	}
	st, _ := json.Marshal(partState{Size: int64(len(data)), SHA256: shaHex(data),
		ChunkSize: chunkSize, Done: done})
	if err := os.WriteFile(part+".state", st, 0o644); err != nil {
		t.Fatal(err)
	}

	sess, err := NewSession(context.Background(), []string{srv.URL},
		Options{ExpectedSize: int64(len(data)), ChunkSize: chunkSize})
	if err != nil {
		t.Fatal(err)
	}
	var first Progress
	seenFirst := false
	err = sess.DownloadFile(context.Background(), dest, int64(len(data)), shaHex(data),
		func(p Progress) {
			if !seenFirst {
				first, seenFirst = p, true
			}
		})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(dest)
	if !bytes.Equal(got, data) {
		t.Fatal("续传内容不一致")
	}
	if served.Load() > int64(nChunks/2+1) {
		t.Errorf("续传不应重下已完成分片，Range 请求数=%d", served.Load())
	}
	if first.Downloaded < int64(len(data))/2 {
		t.Errorf("续传进度起点应含已完成部分：%+v", first)
	}
}

// SHA 不符：报错且不落盘。
func TestSHAMismatch(t *testing.T) {
	data := payload(3 << 20)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "f.bin", time.Time{}, bytes.NewReader(data))
	}))
	defer srv.Close()
	sess, err := NewSession(context.Background(), []string{srv.URL},
		Options{ExpectedSize: int64(len(data))})
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "f.bin")
	err = sess.DownloadFile(context.Background(), dest, int64(len(data)),
		strings.Repeat("0", 64), nil)
	if err == nil {
		t.Fatal("SHA 不符应报错")
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Error("SHA 不符不应落盘")
	}
}

// 小文件单流续传：预置 .part 前缀，Range 从断点续。
func TestSingleStreamResume(t *testing.T) {
	data := payload(170000)
	var rangeSeen atomic.Value
	rangeSeen.Store("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			rangeSeen.Store(r.Header.Get("Range"))
		}
		http.ServeContent(w, r, "f.bin", time.Time{}, bytes.NewReader(data))
	}))
	defer srv.Close()
	dir := t.TempDir()
	dest := filepath.Join(dir, "f.bin")
	if err := os.WriteFile(dest+".part", data[:50000], 0o644); err != nil {
		t.Fatal(err)
	}
	sess, err := NewSession(context.Background(), []string{"http://127.0.0.1:1/dead", srv.URL},
		Options{ExpectedSize: int64(len(data))})
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.DownloadFile(context.Background(), dest, int64(len(data)), shaHex(data), nil); err != nil {
		t.Fatal(err)
	}
	if got := rangeSeen.Load().(string); got != "bytes=50000-" {
		t.Errorf("未断点续传，Range=%q", got)
	}
	got, _ := os.ReadFile(dest)
	if !bytes.Equal(got, data) {
		t.Fatal("内容不一致")
	}
}

// 大小与清单不符的源被淘汰。
func TestSizeMismatchSourceDropped(t *testing.T) {
	data := payload(1 << 20)
	other := payload(2 << 20)
	mk := func(b []byte) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.ServeContent(w, r, "f.bin", time.Time{}, bytes.NewReader(b))
		}))
	}
	s1, s2 := mk(data), mk(other)
	defer s1.Close()
	defer s2.Close()
	sess, err := NewSession(context.Background(), []string{s1.URL, s2.URL},
		Options{ExpectedSize: int64(len(data))})
	if err != nil {
		t.Fatal(err)
	}
	if sess.Lanes() != 1 {
		t.Fatalf("大小不符源应淘汰，lanes=%d", sess.Lanes())
	}
}

// TestFastDefaults 提速参数锁定：16 连接、禁用 HTTP/2（多分片
// 独立 TCP，防单连接限速）、分片下限 256KB、尾部对冲 2s。
func TestFastDefaults(t *testing.T) {
	o := Options{}.withDefaults()
	if o.Workers != 16 {
		t.Fatalf("Workers=%d want 16", o.Workers)
	}
	if o.HedgeAfter != 2*time.Second {
		t.Fatalf("HedgeAfter=%v want 2s", o.HedgeAfter)
	}
	tr := newTransport("")
	if tr.TLSNextProto == nil || len(tr.TLSNextProto) != 0 {
		t.Fatal("HTTP/2 未禁用：多分片会挤一条连接被限速")
	}
	s := &Session{opts: o}
	if cs := s.chunkSizeFor(7 << 20); cs != 256*1024 {
		t.Fatalf("7MB 分片=%d want 256KB", cs)
	}
	if cs := s.chunkSizeFor(56 << 20); cs >= 1024*1024 {
		t.Fatalf("56MB 分片=%d 应 <1MB 便于负载均衡", cs)
	}
}
