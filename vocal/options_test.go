package vocal

import (
	"strings"
	"testing"
)

func TestIsMediaInput(t *testing.T) {
	for _, p := range []string{"a.mp3", "b.mp4", "c.MKV", "d.mov", "e.webm"} {
		if !IsMediaInput(p) {
			t.Errorf("%s 应为可分离输入", p)
		}
	}
	for _, p := range []string{"a.ncm", "b.txt", "c.jpg"} {
		if IsMediaInput(p) {
			t.Errorf("%s 不应为可分离输入", p)
		}
	}
	if IsAudio("b.mp4") || !IsVideo("b.mp4") {
		t.Error("mp4 应为视频而非音频")
	}
}

func TestStemNamesFlac(t *testing.T) {
	v, i := StemNames("song.mp4", "flac")
	if v != "song_人声.flac" || i != "song_伴奏.flac" {
		t.Errorf("flac 命名不对: %s %s", v, i)
	}
}

func TestOptionsNormalizedDefaults(t *testing.T) {
	o := Options{ModelPath: "m.onnx"}.Normalized()
	if o.Segment != 256 || o.Only != "both" || o.Format != "wav" || o.WavBitDepth != "pcm16" {
		t.Errorf("默认值不对: %+v", o)
	}
	if err := (Options{ModelPath: "m.onnx"}).Validate(); err != nil {
		t.Errorf("零值选项应合法: %v", err)
	}
}

func TestOptionsValidate(t *testing.T) {
	bad := []Options{
		{}, // 无模型
		{ModelPath: "m", Segment: 64},
		{ModelPath: "m", Overlap: 0.3},
		{ModelPath: "m", Only: "lead"},
		{ModelPath: "m", Format: "ogg"},
		{ModelPath: "m", WavBitDepth: "pcm8"},
	}
	for _, o := range bad {
		if err := o.Validate(); err == nil {
			t.Errorf("应报错: %+v", o)
		}
	}
	good := Options{ModelPath: "m", Segment: 512, Overlap: 0.75,
		Only: "vocals", Format: "flac", WavBitDepth: "float", Sample30: true}
	if err := good.Validate(); err != nil {
		t.Errorf("合法选项被拒: %v", err)
	}
}

func TestSeparatorArgs(t *testing.T) {
	o := Options{
		ModelPath:   `D:\models\Kim_Vocal_2.onnx`,
		Segment:     512,
		Overlap:     0.5,
		UseGPU:      true,
		Only:        "vocals",
		Sample30:    true,
		Format:      "flac",
		WavBitDepth: "pcm24",
		Normalize:   true,
	}
	args := SeparatorArgs(o, "separator.py", "in.mp4", "out_人声.flac", "", "ffmpeg.exe")
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"separator.py", "--model", `D:\models\Kim_Vocal_2.onnx`,
		"--input in.mp4", "--format flac", "--wav-bitdepth pcm24",
		"--segment 512", "--overlap 0.5", "--only vocals",
		"--device gpu", "--sample30", "--normalize",
		"--vocals out_人声.flac", "--ffmpeg ffmpeg.exe",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("参数缺少 %q: %s", want, joined)
		}
	}
	if strings.Contains(joined, "--inst") {
		t.Errorf("only=vocals 不应传 --inst: %s", joined)
	}
}

func TestSeparatorArgsDefaults(t *testing.T) {
	o := Options{ModelPath: "m.onnx"} // CPU、both、wav、默认重叠、不标准化
	args := SeparatorArgs(o, "separator.py", "in.mp3", "v.wav", "i.wav", "")
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--segment 256", "--overlap default", "--only both",
		"--format wav", "--wav-bitdepth pcm16", "--device cpu",
		"--no-normalize", "--vocals v.wav", "--inst i.wav",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("参数缺少 %q: %s", want, joined)
		}
	}
	if strings.Contains(joined, "--sample30") || strings.Contains(joined, "--ffmpeg") {
		t.Errorf("不应出现 --sample30/--ffmpeg: %s", joined)
	}
}

func TestKnownModels(t *testing.T) {
	if len(KnownModels) != 4 {
		t.Fatalf("已知模型应为 4 个，当前 %d", len(KnownModels))
	}
	seen := map[string]bool{}
	for _, m := range KnownModels {
		if m.File == "" || m.Name == "" || m.Desc == "" || m.Arch == "" {
			t.Errorf("模型元数据不完整: %+v", m)
		}
		if seen[m.File] {
			t.Errorf("模型文件重复: %s", m.File)
		}
		seen[m.File] = true
	}
	m, ok := ModelByFile(`D:\app\models\vocal-separation\Kim_Vocal_2.onnx`)
	if !ok || m.Tag != "人声推荐" || m.Arch != "mdx" {
		t.Errorf("Kim_Vocal_2 查询不对: %+v %v", m, ok)
	}
	m, ok = ModelByFile("melband_roformer_kim_fp32.onnx")
	if !ok || m.Arch != "roformer" || m.Tag != "人声推荐" {
		t.Errorf("RoFormer 查询不对: %+v %v", m, ok)
	}
	if _, ok := ModelByFile("unknown.onnx"); ok {
		t.Error("未知模型不应命中")
	}
}
