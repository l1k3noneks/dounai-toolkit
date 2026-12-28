// Package interp 视频补帧与去重复帧的纯逻辑与管线执行。
// 补帧引擎为 rife-ncnn-vulkan（MIT，TNTwise fork 20250112），
// 按需下载到 engines/rife/（见 download.go）；去重复帧为自研
// 帧差 + SSIM 判定（dedup.go），不使用 ALH/FlowFrames 的代码。
package interp

import (
	"fmt"
	"math"
	"path/filepath"
	"strings"
)

// Model 一个可选补帧模型（engines/rife/<Dir>）。
type Model struct {
	ID    string // 设置持久化用
	Label string // 下拉显示名（不带推荐标注）
	Dir   string // engines/rife 下的模型目录名
	Desc  string // 能力描述（下拉下方小字）
}

// Models 可选模型：v4.13 推荐（通用画质），v4.6 经典稳定。
var Models = []Model{
	{ID: "rife-v4.13", Label: "RIFE v4.13", Dir: "rife-v4.13",
		Desc: "通用画质 · 约 11 MB · 支持指定帧率（首次使用自动下载）"},
	{ID: "rife-v4.6", Label: "RIFE v4.6", Dir: "rife-v4.6",
		Desc: "经典稳定版 · 约 10 MB · 动画/实拍都稳（首次使用自动下载）"},
}

// ModelByID 按 ID 找模型，找不到回退推荐款。
func ModelByID(id string) Model {
	for _, m := range Models {
		if m.ID == id {
			return m
		}
	}
	return Models[0]
}

// DedupMode 去重复帧模式。
type DedupMode int

const (
	DedupSmart DedupMode = iota // 智能检测（推荐）：严格阈值，只删几乎完全相同的保持帧
	DedupAnime                  // 动漫模式：稍宽阈值，吃一拍二/一拍三的压缩噪点
)

// Settings 单文件补帧设置。
type Settings struct {
	Model       Model
	TargetFPS   float64 // 目标帧率（30/60/120/指定）
	SceneDetect bool    // 转场识别：镜头切换处分段补帧，不跨镜插帧防鬼影
	Dedup       bool    // 先去重再补帧
	DedupOnly   bool    // 单独去重导出（内容帧率、时长不变，不补帧）
	DedupMode   DedupMode
}

// TargetFrameCount 目标总帧数 = 时长 × 目标帧率（四舍五入，至少 2）。
func TargetFrameCount(duration, targetFPS float64) int {
	n := int(math.Round(duration * targetFPS))
	if n < 2 {
		n = 2
	}
	return n
}

// EstimateSeconds 粗估耗时（秒）：按 1080p 输出约 55fps 的参考速度
// （RTX 3060 量级估算，真机为准），分辨率按像素数缩放，
// 抽帧/编码再加约 15%。只用于界面预估行，不承诺。
func EstimateSeconds(duration, srcFPS, targetFPS float64, width, height int) float64 {
	if duration <= 0 || targetFPS <= 0 {
		return 0
	}
	outFrames := duration * targetFPS
	px := float64(width*height) / (1920 * 1080)
	if px < 0.1 {
		px = 0.1
	}
	speed := 55 / px // 输出帧/秒
	if speed > 240 {
		speed = 240
	}
	return outFrames / speed * 1.15
}

// FormatEstimate 预估行文案：24 → 60 fps · 约 2.5 倍 · 预计耗时约 1 分 20 秒。
func FormatEstimate(srcFPS, targetFPS, seconds float64) string {
	if srcFPS <= 0 || targetFPS <= 0 {
		return "添加视频后显示帧率换算与预计耗时"
	}
	s := fmt.Sprintf("%s → %s fps · 约 %.1f 倍", trimFPS(srcFPS), trimFPS(targetFPS),
		targetFPS/srcFPS)
	if seconds > 0 {
		s += " · 预计耗时约 " + formatSeconds(seconds)
	}
	return s
}

func trimFPS(f float64) string {
	if f == math.Trunc(f) {
		return fmt.Sprintf("%d", int(f))
	}
	return strings.TrimRight(fmt.Sprintf("%.2f", f), "0.")
}

func formatSeconds(sec float64) string {
	if sec < 60 {
		return fmt.Sprintf("%d 秒", int(sec+0.5))
	}
	m := int(sec) / 60
	s := int(sec+0.5) % 60
	if s == 0 {
		return fmt.Sprintf("%d 分钟", m)
	}
	return fmt.Sprintf("%d 分 %d 秒", m, s)
}

// OutputName 补帧输出文件名：原名_60fps.mp4；单独去重：原名_去重复帧.mp4。
func OutputName(srcPath string, s Settings) string {
	base := strings.TrimSuffix(filepath.Base(srcPath), filepath.Ext(srcPath))
	if s.DedupOnly {
		return base + "_去重复帧.mp4"
	}
	return base + "_" + trimFPS(s.TargetFPS) + "fps.mp4"
}

// SegmentFrames 把总目标帧数按各段源帧数占比分配（最大余数法，
// 保证总和精确）；每段至少保留其源帧数（不删帧），单帧段原样保留。
func SegmentFrames(segSrc []int, total int) []int {
	out := make([]int, len(segSrc))
	srcTotal := 0
	for _, n := range segSrc {
		srcTotal += n
	}
	if srcTotal == 0 || total <= 0 {
		copy(out, segSrc)
		return out
	}
	type rem struct {
		i int
		r float64
	}
	var rems []rem
	assigned := 0
	for i, n := range segSrc {
		exact := float64(total) * float64(n) / float64(srcTotal)
		v := int(exact)
		if v < n {
			v = n
		}
		if n <= 1 {
			v = n
		}
		out[i] = v
		assigned += v
		rems = append(rems, rem{i, exact - float64(int(exact))})
	}
	// 余数从大到小补齐到 total（只给多帧段）
	for assigned < total {
		best := -1
		for _, r := range rems {
			if segSrc[r.i] > 1 && (best < 0 || r.r > rems[best].r) {
				best = r.i
			}
		}
		if best < 0 {
			break
		}
		out[best]++
		assigned++
		rems[best].r = -1
	}
	return out
}
