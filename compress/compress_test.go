package compress

import "testing"

func TestCRF(t *testing.T) {
	if CRFFor(Settings{Preset: 0}) != 32 || CRFFor(Settings{Preset: 1}) != 26 || CRFFor(Settings{Preset: 2}) != 20 {
		t.Error("预设 CRF 不对")
	}
	if CRFFor(Settings{Preset: 3, Quality: 0}) != 36 || CRFFor(Settings{Preset: 3, Quality: 100}) != 16 {
		t.Error("自定义质量映射不对")
	}
}

func TestFilter(t *testing.T) {
	got := VideoFilter(Settings{Width: 1280, KeepRatio: true, Rotate: 1, Flip: 1, FPS: 30})
	want := "scale=1280:-2,transpose=1,hflip,fps=30"
	if got != want {
		t.Errorf("got %s want %s", got, want)
	}
	if VideoFilter(Settings{}) != "" {
		t.Error("空设置应无滤镜")
	}
}

func TestEncoderArgsMuteWebm(t *testing.T) {
	args := EncoderArgs(Settings{Preset: 1, Mute: true}, "libvpx-vp9")
	joined := ""
	for _, a := range args {
		joined += a + " "
	}
	if !contains(joined, "-an") || contains(joined, "libopus") {
		t.Errorf("静音 webm 参数不对: %s", joined)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestHWEncoder(t *testing.T) {
	if HWEncoderForGPU([]string{"NVIDIA GeForce RTX 4070"}) != "h264_nvenc" {
		t.Error("nvenc")
	}
	if HWEncoderForGPU([]string{"Intel(R) UHD Graphics"}) != "h264_qsv" {
		t.Error("qsv")
	}
	if HWEncoderForGPU([]string{"AMD Radeon RX 7800"}) != "h264_amf" {
		t.Error("amf")
	}
	if HWEncoderForGPU(nil) != "" {
		t.Error("none")
	}
}
