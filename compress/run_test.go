package compress

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestEncoderCandidates(t *testing.T) {
	rtx := []string{"NVIDIA GeForce RTX 3060"}
	cases := []struct {
		s    Settings
		gpus []string
		mode int
		want string
	}{
		{Settings{Format: "mp4"}, rtx, 0, "h264_nvenc,libx264"},
		{Settings{Format: "mp4"}, rtx, 1, "h264_nvenc,libx264"}, // 强制 GPU 仍保留回退
		{Settings{Format: "mp4"}, rtx, 2, "libx264"},            // CPU 模式
		{Settings{Format: "mkv"}, nil, 0, "libx264"},
		{Settings{Format: "webm"}, rtx, 0, "libvpx-vp9"},
		{Settings{Format: "WEBM"}, rtx, 2, "libvpx-vp9"},
		{Settings{Format: "mp4"}, []string{"Intel(R) UHD Graphics 770"}, 0, "h264_qsv,libx264"},
		{Settings{Format: "mp4"}, []string{"AMD Radeon RX 7800 XT"}, 0, "h264_amf,libx264"},
	}
	for _, c := range cases {
		got := strings.Join(EncoderCandidates(c.s, c.gpus, c.mode), ",")
		if got != c.want {
			t.Errorf("candidates(%+v,%v,%d)=%s want %s", c.s, c.gpus, c.mode, got, c.want)
		}
	}
}

func TestHWEncoderPrefersDiscrete(t *testing.T) {
	// 核显先枚举到也不能盖过独显（RTX 3060 + Intel 核显的典型组合）。
	gpus := []string{"Intel(R) UHD Graphics 770", "NVIDIA GeForce RTX 3060"}
	if got := HWEncoderForGPU(gpus); got != "h264_nvenc" {
		t.Errorf("got %s want h264_nvenc", got)
	}
	gpus = []string{"Intel(R) Iris Xe Graphics", "AMD Radeon RX 6600"}
	if got := HWEncoderForGPU(gpus); got != "h264_amf" {
		t.Errorf("got %s want h264_amf", got)
	}
}

func TestParseEncoders(t *testing.T) {
	out := "Encoders:\n V..... = Video\n ------\n" +
		" V....D libx264              libx264 H.264 (codec h264)\n" +
		" V....D h264_nvenc           NVIDIA NVENC H.264 (codec h264)\n" +
		" A....D aac                  AAC (codec aac)\n"
	enc := ParseEncoders(out)
	for _, name := range []string{"libx264", "h264_nvenc", "aac"} {
		if !enc[name] {
			t.Errorf("应解析出 %s", name)
		}
	}
	if enc["libvpx-vp9"] {
		t.Error("不应解析出不存在的编码器")
	}
}

func TestProbeArgs(t *testing.T) {
	joined := strings.Join(ProbeArgs("h264_nvenc"), " ")
	for _, want := range []string{"lavfi", "color=c=black", "-frames:v 1", "-c:v h264_nvenc", "-f null -"} {
		if !strings.Contains(joined, want) {
			t.Errorf("probe args 缺 %q: %s", want, joined)
		}
	}
	if got := EncoderGlobalArgs("h264_qsv"); len(got) == 0 {
		t.Error("qsv 应带 init_hw_device")
	}
	if got := EncoderGlobalArgs("libx264"); got != nil {
		t.Errorf("libx264 不应带全局参数: %v", got)
	}
}

func TestNVENCArgsUseCQ(t *testing.T) {
	joined := strings.Join(EncoderArgs(Settings{Preset: 1}, "h264_nvenc"), " ")
	for _, want := range []string{"-rc vbr", "-cq 26", "-b:v 0", "-c:a aac"} {
		if !strings.Contains(joined, want) {
			t.Errorf("nvenc args 缺 %q: %s", want, joined)
		}
	}
}

// fakeFFmpeg 写一个假 ffmpeg 脚本：
// mode=probe-fail  nvenc 试编码失败（模拟列表有、驱动不可用）
// mode=run-fail    nvenc 探测通过但正式压缩失败并留残文件
// mode=all-fail    全部编码器试编码失败
func fakeFFmpeg(t *testing.T, mode string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("假 ffmpeg 脚本仅用于 Unix 测试")
	}
	script := `#!/bin/sh
enc=""
prev=""
last=""
for a in "$@"; do
  if [ "$prev" = "-c:v" ]; then enc="$a"; fi
  prev="$a"; last="$a"
done
case " $* " in
  *" -encoders "*)
    printf 'Encoders:\n ------\n V....D libx264 x\n V....D h264_nvenc x\n V....D libvpx-vp9 x\n A....D aac x\n A....D libopus x\n'
    exit 0;;
esac
case " $* " in
  *" lavfi "*)
    if [ "` + mode + `" = "all-fail" ]; then echo "no encoder works" >&2; exit 1; fi
    if [ "` + mode + `" = "probe-fail" ] && [ "$enc" = "h264_nvenc" ]; then
      echo "Cannot load libcuda.so.1" >&2; exit 1
    fi
    exit 0;;
esac
# 正式压缩：最后一个参数是输出路径
if [ "` + mode + `" = "run-fail" ] && [ "$enc" = "h264_nvenc" ]; then
  printf 'partial-junk' > "$last"
  echo "nvenc session failed" >&2; exit 1
fi
printf 'ok-%s' "$enc" > "$last"
echo "out_time_us=1000000"
exit 0
`
	path := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	return path
}

func runFake(t *testing.T, mode string) (string, string, []string, error) {
	t.Helper()
	ResetProbeCache()
	out := filepath.Join(t.TempDir(), "out.mp4")
	var logs []string
	used, err := Run(context.Background(), RunOptions{
		FFmpegPath: fakeFFmpeg(t, mode),
		Input:      "in.mp4",
		Output:     out,
		Settings:   Settings{Preset: 1, Format: "mp4"},
		GPUNames:   []string{"NVIDIA GeForce RTX 3060"},
		DeviceMode: 0,
		Duration:   2,
		Logf:       func(f string, a ...interface{}) { logs = append(logs, fmt.Sprintf(f, a...)) },
	})
	return used, out, logs, err
}

func TestRunProbeFailFallsBack(t *testing.T) {
	used, out, logs, err := runFake(t, "probe-fail")
	if err != nil || used != "libx264" {
		t.Fatalf("used=%s err=%v logs=%v", used, err, logs)
	}
	data, _ := os.ReadFile(out)
	if string(data) != "ok-libx264" {
		t.Errorf("输出内容不对: %s", data)
	}
	joined := strings.Join(logs, "\n")
	for _, want := range []string{"h264_nvenc 探测不可用", "自动回退 libx264", "最终编码器：libx264"} {
		if !strings.Contains(joined, want) {
			t.Errorf("日志缺 %q:\n%s", want, joined)
		}
	}
}

func TestRunEncodeFailFallsBackAndDeletesPartial(t *testing.T) {
	used, out, logs, err := runFake(t, "run-fail")
	if err != nil || used != "libx264" {
		t.Fatalf("used=%s err=%v logs=%v", used, err, logs)
	}
	data, _ := os.ReadFile(out)
	if string(data) != "ok-libx264" {
		t.Errorf("残文件未被回退结果覆盖: %s", data)
	}
	if !strings.Contains(strings.Join(logs, "\n"), "已删残文件，自动回退 libx264") {
		t.Errorf("日志应明说删残文件回退:\n%s", strings.Join(logs, "\n"))
	}
}

func TestRunAllFail(t *testing.T) {
	used, out, _, err := runFake(t, "all-fail")
	if err == nil || used != "" {
		t.Fatalf("used=%s err=%v", used, err)
	}
	if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
		t.Error("全部失败时不应留下输出文件")
	}
}

// TestRealFFmpegIntegration 真 ffmpeg 集成：NCM_TEST_FFMPEG 指向 ffmpeg 时才跑。
// 生成测试视频 → Run 压缩（无 GPU 机器上 nvenc 探测失败自动回退 libx264）→
// 断言输出变小且日志明说最终编码器；再跑一遍 WebM/VP9。
func TestRealFFmpegIntegration(t *testing.T) {
	ffmpeg := os.Getenv("NCM_TEST_FFMPEG")
	if ffmpeg == "" {
		t.Skip("未设置 NCM_TEST_FFMPEG，跳过真 ffmpeg 集成测试")
	}
	ResetProbeCache()
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mp4")
	gen := exec.Command(ffmpeg, "-v", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=640x360:rate=30:duration=3",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=3",
		"-c:v", "libx264", "-crf", "14", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-shortest", src)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("生成测试视频失败: %v %s", err, out)
	}
	srcInfo, _ := os.Stat(src)

	var logs []string
	out := filepath.Join(dir, "out.mp4")
	used, err := Run(context.Background(), RunOptions{
		FFmpegPath: ffmpeg, Input: src, Output: out,
		Settings:   Settings{Preset: 0, Format: "mp4"},
		GPUNames:   []string{"NVIDIA GeForce RTX 3060"},
		DeviceMode: 0, Duration: 3,
		Logf: func(f string, a ...interface{}) {
			line := fmt.Sprintf(f, a...)
			logs = append(logs, line)
			t.Log(line)
		},
	})
	if err != nil {
		t.Fatalf("Run 失败: %v", err)
	}
	outInfo, err := os.Stat(out)
	if err != nil || outInfo.Size() == 0 {
		t.Fatalf("输出不存在或为空: %v", err)
	}
	t.Logf("最终编码器 %s，体积 %d -> %d 字节（%.0f%%）",
		used, srcInfo.Size(), outInfo.Size(),
		float64(outInfo.Size())*100/float64(srcInfo.Size()))
	if outInfo.Size() >= srcInfo.Size() {
		t.Errorf("压缩后应变小: %d -> %d", srcInfo.Size(), outInfo.Size())
	}
	if !strings.Contains(strings.Join(logs, "\n"), "最终编码器："+used) {
		t.Error("日志未明说最终编码器")
	}

	webm := filepath.Join(dir, "out.webm")
	used, err = Run(context.Background(), RunOptions{
		FFmpegPath: ffmpeg, Input: src, Output: webm,
		Settings: Settings{Preset: 1, Format: "webm"}, Duration: 3,
		Logf: func(f string, a ...interface{}) { t.Logf(f, a...) },
	})
	if err != nil || used != "libvpx-vp9" {
		t.Fatalf("webm used=%s err=%v", used, err)
	}
	if info, err := os.Stat(webm); err != nil || info.Size() == 0 {
		t.Fatalf("webm 输出异常: %v", err)
	}
}
