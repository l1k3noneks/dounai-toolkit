package vocal

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

// Options 人声分离选项（UI 与引擎脚本 separator.py 的契约）。
//
// 零值即合理默认：Segment 0 = 256，Overlap 0 = 模型默认重叠，
// Only "" = both，Format "" = wav，WavBitDepth "" = pcm16。
// UseGPU=true 时引擎优先 DirectML GPU，失败自动回退 CPU 并打印
// DEVICE/FALLBACK 日志行；false 时直接 CPU。
// Normalize=true 时两轨按共同峰值标准化到 0.99（防爆音且不改变
// 人声/伴奏相对音量）；false 时不做增益调整，峰值超过 1.0 的整数
// 格式输出会被编码器截幅，建议 UI 默认开启。
type Options struct {
	ModelPath   string  // 模型 .onnx 完整路径
	Segment     int     // 128/256/512；0 = 256（MDX 映射 dim_t，RoFormer 映射分块长度）
	Overlap     float64 // 0 = 模型默认；否则 0.25/0.5/0.75
	UseGPU      bool
	Only        string // both|vocals|instrumental；"" = both
	Sample30    bool   // 只处理前 30 秒
	Format      string // wav|flac|mp3；"" = wav
	WavBitDepth string // pcm16|pcm24|pcm32|float；"" = pcm16（flac 时 pcm24/pcm32 映射 24-bit）
	Normalize   bool
}

// Normalized 返回补齐默认值并规范化大小写后的副本。
func (o Options) Normalized() Options {
	if o.Segment == 0 {
		o.Segment = 256
	}
	o.Only = strings.ToLower(strings.TrimSpace(o.Only))
	if o.Only == "" {
		o.Only = "both"
	}
	o.Format = strings.ToLower(strings.TrimSpace(o.Format))
	if o.Format == "" {
		o.Format = "wav"
	}
	o.WavBitDepth = strings.ToLower(strings.TrimSpace(o.WavBitDepth))
	if o.WavBitDepth == "" {
		o.WavBitDepth = "pcm16"
	}
	return o
}

// Validate 校验选项取值，错误信息可直接展示给用户。
func (o Options) Validate() error {
	o = o.Normalized()
	if o.ModelPath == "" {
		return fmt.Errorf("未选择分离模型")
	}
	switch o.Segment {
	case 128, 256, 512:
	default:
		return fmt.Errorf("Segment 只能是 128/256/512，当前 %d", o.Segment)
	}
	if o.Overlap != 0 && o.Overlap != 0.25 && o.Overlap != 0.5 && o.Overlap != 0.75 {
		return fmt.Errorf("Overlap 只能是 0（默认）/0.25/0.5/0.75，当前 %v", o.Overlap)
	}
	switch o.Only {
	case "both", "vocals", "instrumental":
	default:
		return fmt.Errorf("Only 只能是 both/vocals/instrumental，当前 %q", o.Only)
	}
	switch o.Format {
	case "wav", "flac", "mp3":
	default:
		return fmt.Errorf("Format 只能是 wav/flac/mp3，当前 %q", o.Format)
	}
	switch o.WavBitDepth {
	case "pcm16", "pcm24", "pcm32", "float":
	default:
		return fmt.Errorf("WavBitDepth 只能是 pcm16/pcm24/pcm32/float，当前 %q", o.WavBitDepth)
	}
	return nil
}

// WantsVocals / WantsInstrumental 按 Only 判断要输出哪轨。
func (o Options) WantsVocals() bool {
	only := o.Normalized().Only
	return only == "both" || only == "vocals"
}

func (o Options) WantsInstrumental() bool {
	only := o.Normalized().Only
	return only == "both" || only == "instrumental"
}

// SeparatorArgs 生成引擎脚本 separator.py 的参数（不含 python 解释器本身）。
//
// inputPath 是源媒体文件（音频或 mp4 等视频，引擎用 ffmpegPath 抽音频）；
// vocalsPath/instPath 是按 Format 编码后的输出文件路径，Only 不需要的
// 一轨可传空字符串。ffmpegPath 传空时引擎按脚本同目录 ffmpeg.exe 查找。
// 引擎 stdout 日志行：PROGRESS done total / DEVICE ... / FALLBACK ... /
// PEAK name value / DONE 秒数，失败时退出码非 0 且打印 ERROR 行。
func SeparatorArgs(o Options, scriptPath, inputPath, vocalsPath, instPath, ffmpegPath string) []string {
	o = o.Normalized()
	args := []string{scriptPath,
		"--model", o.ModelPath,
		"--input", inputPath,
		"--format", o.Format,
		"--wav-bitdepth", o.WavBitDepth,
		"--segment", strconv.Itoa(o.Segment),
		"--only", o.Only,
	}
	if o.Overlap == 0 {
		args = append(args, "--overlap", "default")
	} else {
		args = append(args, "--overlap", strconv.FormatFloat(o.Overlap, 'g', -1, 64))
	}
	if o.UseGPU {
		args = append(args, "--device", "gpu")
	} else {
		args = append(args, "--device", "cpu")
	}
	if o.Sample30 {
		args = append(args, "--sample30")
	}
	if o.Normalize {
		args = append(args, "--normalize")
	} else {
		args = append(args, "--no-normalize")
	}
	if o.WantsVocals() && vocalsPath != "" {
		args = append(args, "--vocals", vocalsPath)
	}
	if o.WantsInstrumental() && instPath != "" {
		args = append(args, "--inst", instPath)
	}
	if ffmpegPath != "" {
		args = append(args, "--ffmpeg", ffmpegPath)
	}
	return args
}

// Model 已知分离模型元数据，供 UI 列表展示。
type Model struct {
	File string // models/vocal-separation/ 下的文件名
	Name string // 显示名
	Tag  string // 标注：人声推荐/伴奏推荐/卡拉OK 等，可为空
	Desc string // 一句话能力描述
	Arch string // mdx|roformer
}

// KnownModels 内置模型表（顺序即 UI 推荐顺序）。
var KnownModels = []Model{
	{
		File: "Kim_Vocal_2.onnx",
		Name: "Kim Vocal 2",
		Tag:  "人声推荐",
		Desc: "MDX-Net 人声模型，人声干净、齿音与鼓点串扰少，速度快，日常提取人声首选。",
		Arch: "mdx",
	},
	{
		File: "melband_roformer_kim_fp32.onnx",
		Name: "MelBand RoFormer",
		Tag:  "人声推荐",
		Desc: "RoFormer 人声天花板级模型，分离最干净、细节保留最好，但体积大、速度慢，适合精修。",
		Arch: "roformer",
	},
	{
		File: "UVR_MDXNET_KARA_2.onnx",
		Name: "UVR-MDX-NET Karaoke 2",
		Tag:  "卡拉OK",
		Desc: "只提取主唱人声，和声留在伴奏里，做卡拉OK伴奏或只留主唱时用。",
		Arch: "mdx",
	},
	{
		File: "UVR-MDX-NET-Voc_FT.onnx",
		Name: "UVR-MDX-NET Voc FT",
		Tag:  "伴奏推荐",
		Desc: "伴奏提取强、乐器保留完整，人声略糊；想要干净伴奏选它。",
		Arch: "mdx",
	},
}

// ModelByFile 按文件名（或完整路径）查已知模型。
func ModelByFile(path string) (Model, bool) {
	base := filepath.Base(strings.ReplaceAll(path, "\\", "/"))
	for _, m := range KnownModels {
		if strings.EqualFold(m.File, base) {
			return m, true
		}
	}
	return Model{}, false
}
