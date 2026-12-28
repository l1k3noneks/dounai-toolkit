package interp

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"ncmconverter/fastdl"
)

// 多条目并行抽取：中央目录只取一次，两个条目并发 Range 抽取。
func TestParallelExtractEntries(t *testing.T) {
	dataA := bytes.Repeat([]byte("engine-exe-"), 200000)    // ~2.2MB
	dataB := bytes.Repeat([]byte("model-weights-"), 300000) // ~4.2MB
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range map[string][]byte{
		"pkg/rife-ncnn-vulkan.exe": dataA,
		"pkg/flownet.bin":          dataB,
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zipBytes := buf.Bytes()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "windows.zip", time.Time{}, bytes.NewReader(zipBytes))
	}))
	defer srv.Close()

	sess, err := fastdl.NewSession(context.Background(), []string{srv.URL, srv.URL},
		fastdl.Options{})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := openZipDir(context.Background(), sess)
	if err != nil {
		t.Fatal(err)
	}
	if len(dir.entries) != 2 {
		t.Fatalf("entries=%d want 2", len(dir.entries))
	}
	var wg sync.WaitGroup
	results := make([][]byte, 2)
	errs := make([]error, 2)
	for i, tc := range []struct {
		name string
		size int64
	}{
		{"pkg/rife-ncnn-vulkan.exe", int64(len(dataA))},
		{"pkg/flownet.bin", int64(len(dataB))},
	} {
		wg.Add(1)
		go func(i int, name string, size int64) {
			defer wg.Done()
			results[i], errs[i] = dir.extract(context.Background(), sess,
				dir.entries[name], size, false, nil)
		}(i, tc.name, tc.size)
	}
	wg.Wait()
	for i, want := range [][]byte{dataA, dataB} {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if !bytes.Equal(results[i], want) {
			t.Errorf("条目 %d 内容不一致", i)
		}
	}
}

// 源不支持 Range 时抽取必须报错（防整包下载 827MB）。
func TestExtractRangeUnsupported(t *testing.T) {
	zipBytes := makeZip("dir/flownet.bin", bytes.Repeat([]byte("x"), 10000))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", "999999")
			return
		}
		_, _ = w.Write(zipBytes) // 忽略 Range
	}))
	defer srv.Close()
	_, err := fetchZipEntry(context.Background(), srv.URL, "dir/flownet.bin", 10000, nil)
	if !errors.Is(err, fastdl.ErrRangeUnsupported) {
		t.Fatalf("应报 ErrRangeUnsupported，got %v", err)
	}
}
