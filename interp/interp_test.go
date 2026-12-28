package interp

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func grayFrame(v byte, noise int) []byte {
	f := make([]byte, analysisW*analysisH)
	for i := range f {
		f[i] = v
		if noise > 0 && i%7 == 0 {
			f[i] = v + byte(noise)
		}
	}
	return f
}

func TestDedupOneOnTwo(t *testing.T) {
	// 一拍二：每张画面保持 2 帧，共 10 张画面 20 帧
	var frames [][]byte
	for i := 0; i < 10; i++ {
		f := grayFrame(byte(20+i*20), 0)
		frames = append(frames, f, f)
	}
	an := AnalyzeFrames(frames, true, DedupSmart, true)
	if len(an.Keep) != 10 || an.Removed != 10 {
		t.Fatalf("keep=%d removed=%d, want 10/10", len(an.Keep), an.Removed)
	}
	if an.Pattern != "约一拍二" {
		t.Fatalf("pattern=%q", an.Pattern)
	}
}

func TestDedupKeepsMotion(t *testing.T) {
	var frames [][]byte
	for i := 0; i < 20; i++ {
		frames = append(frames, grayFrame(byte(10+i*10), 0))
	}
	an := AnalyzeFrames(frames, true, DedupSmart, true)
	if an.Removed != 0 {
		t.Fatalf("motion removed=%d, want 0", an.Removed)
	}
}

func TestSceneCutSegment(t *testing.T) {
	var frames [][]byte
	for i := 0; i < 5; i++ {
		frames = append(frames, grayFrame(30, 0))
	}
	for i := 0; i < 5; i++ {
		frames = append(frames, grayFrame(220, 0))
	}
	an := AnalyzeFrames(frames, true, DedupSmart, true)
	if len(an.Cuts) != 1 {
		t.Fatalf("cuts=%v, want 1 cut", an.Cuts)
	}
	segs := an.Segments()
	if len(segs) != 2 {
		t.Fatalf("segs=%v", segs)
	}
}

func TestSegmentFramesSum(t *testing.T) {
	out := SegmentFrames([]int{10, 1, 30}, 100)
	sum := 0
	for _, v := range out {
		sum += v
	}
	if sum != 100 {
		t.Fatalf("sum=%d out=%v", sum, out)
	}
	if out[1] != 1 {
		t.Fatalf("single-frame segment changed: %v", out)
	}
}

func TestOutputName(t *testing.T) {
	if got := OutputName("a/b.mp4", Settings{TargetFPS: 60}); got != "b_60fps.mp4" {
		t.Fatal(got)
	}
	if got := OutputName("b.mkv", Settings{DedupOnly: true}); got != "b_去重复帧.mp4" {
		t.Fatal(got)
	}
}

// makeZip 造一个最小 zip（单条目 deflate）供 Range 抽取测试。
func makeZip(name string, data []byte) []byte {
	var comp bytes.Buffer
	w, _ := flate.NewWriter(&comp, flate.DefaultCompression)
	w.Write(data)
	w.Close()
	var buf bytes.Buffer
	localOff := 0
	binary.Write(&buf, binary.LittleEndian, uint32(0x04034b50))
	binary.Write(&buf, binary.LittleEndian, uint16(20))
	binary.Write(&buf, binary.LittleEndian, uint16(0))
	binary.Write(&buf, binary.LittleEndian, uint16(8))
	binary.Write(&buf, binary.LittleEndian, uint16(0))
	binary.Write(&buf, binary.LittleEndian, uint16(0))
	binary.Write(&buf, binary.LittleEndian, uint32(0))
	binary.Write(&buf, binary.LittleEndian, uint32(comp.Len()))
	binary.Write(&buf, binary.LittleEndian, uint32(len(data)))
	binary.Write(&buf, binary.LittleEndian, uint16(len(name)))
	binary.Write(&buf, binary.LittleEndian, uint16(0))
	buf.WriteString(name)
	buf.Write(comp.Bytes())
	cdOff := buf.Len()
	binary.Write(&buf, binary.LittleEndian, uint32(0x02014b50))
	binary.Write(&buf, binary.LittleEndian, uint16(20))
	binary.Write(&buf, binary.LittleEndian, uint16(20))
	binary.Write(&buf, binary.LittleEndian, uint16(0))
	binary.Write(&buf, binary.LittleEndian, uint16(8))
	binary.Write(&buf, binary.LittleEndian, uint16(0))
	binary.Write(&buf, binary.LittleEndian, uint16(0))
	binary.Write(&buf, binary.LittleEndian, uint32(0))
	binary.Write(&buf, binary.LittleEndian, uint32(comp.Len()))
	binary.Write(&buf, binary.LittleEndian, uint32(len(data)))
	binary.Write(&buf, binary.LittleEndian, uint16(len(name)))
	binary.Write(&buf, binary.LittleEndian, uint16(0))
	binary.Write(&buf, binary.LittleEndian, uint16(0))
	binary.Write(&buf, binary.LittleEndian, uint16(0))
	binary.Write(&buf, binary.LittleEndian, uint16(0))
	binary.Write(&buf, binary.LittleEndian, uint32(0))
	binary.Write(&buf, binary.LittleEndian, uint32(localOff))
	buf.WriteString(name)
	cdSize := buf.Len() - cdOff
	binary.Write(&buf, binary.LittleEndian, uint32(0x06054b50))
	binary.Write(&buf, binary.LittleEndian, uint16(0))
	binary.Write(&buf, binary.LittleEndian, uint16(0))
	binary.Write(&buf, binary.LittleEndian, uint16(1))
	binary.Write(&buf, binary.LittleEndian, uint16(1))
	binary.Write(&buf, binary.LittleEndian, uint32(cdSize))
	binary.Write(&buf, binary.LittleEndian, uint32(cdOff))
	binary.Write(&buf, binary.LittleEndian, uint16(0))
	return buf.Bytes()
}

func TestFetchZipEntryRange(t *testing.T) {
	data := bytes.Repeat([]byte("rife-model-data-"), 5000)
	zipBytes := makeZip("dir/flownet.bin", data)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "windows.zip", time.Time{}, bytes.NewReader(zipBytes))
	}))
	defer srv.Close()
	got, err := fetchZipEntry(context.Background(), srv.URL, "dir/flownet.bin",
		int64(len(data)), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("extracted data mismatch")
	}
}

// 管线实测：生成一拍二小样片，假 RIFE（复制帧凑数）跑通全管线；
// 单独去重用真 FFmpeg 验证内容帧率与时长；引擎缺失明确报错。
func TestPipelineFakeRifeAndDedupOnly(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	ffprobe, _ := exec.LookPath("ffprobe")
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mp4")
	// 12fps 内容（testsrc2 移动画面）用 fps 滤镜升到 24fps 形成一拍二，2 秒带音轨
	cmd := exec.Command(ffmpeg, "-v", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=12:duration=2",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2",
		"-vf", "fps=24", "-c:v", "libx264", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-shortest", src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("make sample: %v %s", err, out)
	}
	// 假 RIFE：把输入帧循环复制到 -n 张
	fake := filepath.Join(dir, "fake-rife.sh")
	script := `#!/bin/sh
in=""; out=""; n=0
while [ $# -gt 0 ]; do
  case "$1" in
    -i) in="$2"; shift 2;;
    -o) out="$2"; shift 2;;
    -n) n="$2"; shift 2;;
    -m|-f) shift 2;;
    *) shift;;
  esac
done
mkdir -p "$out"
i=1
for f in "$in"/*.jpg; do
  [ $i -gt $n ] && break
  cp "$f" "$(printf '%s/%08d.jpg' "$out" $i)"
  i=$((i+1))
done
last=$(ls "$in"/*.jpg | tail -1)
while [ $i -le $n ]; do
  cp "$last" "$(printf '%s/%08d.jpg' "$out" $i)"
  i=$((i+1))
done
`
	if err := os.WriteFile(fake, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	modelDir := filepath.Join(dir, "model")
	os.MkdirAll(modelDir, 0755)
	os.WriteFile(filepath.Join(modelDir, "flownet.bin"), []byte("x"), 0644)

	var logs []string
	out := filepath.Join(dir, "out60.mp4")
	res, err := Run(context.Background(), RunOptions{
		FFmpegPath: ffmpeg, FFprobePath: ffprobe, RifePath: fake, ModelDir: modelDir,
		Input: src, Output: out, TempRoot: dir,
		Settings: Settings{Model: Models[0], TargetFPS: 60, SceneDetect: true,
			Dedup: true, DedupMode: DedupSmart},
		Logf: func(f string, a ...interface{}) { logs = append(logs, fmt.Sprintf(f, a...)) },
	})
	if err != nil {
		t.Fatalf("pipeline: %v\nlogs:\n%s", err, strings.Join(logs, "\n"))
	}
	if res.Removed == 0 {
		t.Fatalf("expected dedup removed>0, res=%+v logs=%s", res, strings.Join(logs, "\n"))
	}
	if res.OutFrames < 110 || res.OutFrames > 130 {
		t.Fatalf("outFrames=%d want ~120", res.OutFrames)
	}
	if info, err := os.Stat(out); err != nil || info.Size() == 0 {
		t.Fatalf("output missing: %v", err)
	}

	// 单独去重：内容帧率约 12fps，时长约 2 秒
	out2 := filepath.Join(dir, "dedup.mp4")
	res2, err := Run(context.Background(), RunOptions{
		FFmpegPath: ffmpeg, FFprobePath: ffprobe,
		Input: src, Output: out2, TempRoot: dir,
		Settings: Settings{DedupOnly: true, DedupMode: DedupSmart},
	})
	if err != nil {
		t.Fatalf("dedup only: %v", err)
	}
	if res2.OutFPS < 10 || res2.OutFPS > 14 {
		t.Fatalf("dedup outFPS=%.2f want ~12", res2.OutFPS)
	}

	// 引擎缺失：明确报错，不假成功
	_, err = Run(context.Background(), RunOptions{
		FFmpegPath: ffmpeg, FFprobePath: ffprobe,
		RifePath: filepath.Join(dir, "nope.exe"), ModelDir: modelDir,
		Input: src, Output: filepath.Join(dir, "x.mp4"), TempRoot: dir,
		Settings: Settings{Model: Models[0], TargetFPS: 60},
	})
	if err == nil || !strings.Contains(err.Error(), "引擎不存在") {
		t.Fatalf("missing engine err=%v", err)
	}
}
