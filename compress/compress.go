// Package compress 视频压缩的纯逻辑：预设映射、FFmpeg 参数构建、文件类型。
package compress

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

var VideoExts = map[string]bool{
	".mp4": true, ".mkv": true, ".webm": true, ".mov": true, ".avi": true,
	".m4v": true, ".wmv": true, ".flv": true, ".ts": true, ".mpg": true, ".mpeg": true,
}

func IsVideo(path string) bool {
	return VideoExts[strings.ToLower(filepath.Ext(path))]
}

// Settings 输出设置（开关关掉即不生效，由调用方决定是否传入）。
type Settings struct {
	Preset    int  // 0 极致压缩 1 均衡 2 高质量（固定 CRF）；3 质量滑杆直达
	Quality   int  // 滑杆质量 0..100（低..高），Preset=3 时连续映射 CRF
	Mute      bool // 去除音轨
	Width     int  // 0 不改
	Height    int
	KeepRatio bool
	Rotate    int // 0 无 1 90° 2 180° 3 270°
	Flip      int // 0 无 1 水平 2 垂直 3 双向
	FPS       int // 0 原帧率
	Format    string
}

// CRFFor 预设/质量映射到 CRF（越小画质越好体积越大）。
func CRFFor(s Settings) int {
	switch s.Preset {
	case 0:
		return 32
	case 1:
		return 26
	case 2:
		return 20
	default:
		q := s.Quality
		if q < 0 {
			q = 0
		}
		if q > 100 {
			q = 100
		}
		return 36 - q*20/100 // 36..16
	}
}

func presetSpeed(s Settings) string {
	switch s.Preset {
	case 0, 2:
		return "slow"
	case 3:
		// 滑杆直达：两端档位（极致/高质量锚点外侧）与旧预设一致用 slow
		if s.Quality <= 20 || s.Quality >= 80 {
			return "slow"
		}
		return "medium"
	default:
		return "medium"
	}
}

// VideoFilter 构建 -vf 滤镜链（尺寸/旋转/翻转/FPS），无则空串。
func VideoFilter(s Settings) string {
	var parts []string
	if s.Width > 0 || s.Height > 0 {
		w, h := s.Width, s.Height
		if s.KeepRatio {
			if w > 0 && h <= 0 {
				parts = append(parts, fmt.Sprintf("scale=%d:-2", w))
			} else if h > 0 && w <= 0 {
				parts = append(parts, fmt.Sprintf("scale=-2:%d", h))
			} else {
				parts = append(parts, fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease", w, h))
			}
		} else {
			if w <= 0 {
				w = -2
			}
			if h <= 0 {
				h = -2
			}
			parts = append(parts, fmt.Sprintf("scale=%d:%d", w, h))
		}
	}
	switch s.Rotate {
	case 1:
		parts = append(parts, "transpose=1")
	case 2:
		parts = append(parts, "transpose=1,transpose=1")
	case 3:
		parts = append(parts, "transpose=2")
	}
	switch s.Flip {
	case 1:
		parts = append(parts, "hflip")
	case 2:
		parts = append(parts, "vflip")
	case 3:
		parts = append(parts, "hflip,vflip")
	}
	if s.FPS > 0 {
		parts = append(parts, fmt.Sprintf("fps=%d", s.FPS))
	}
	return strings.Join(parts, ",")
}

// EncoderArgs 按编码器构建参数。encoder: libx264/h264_nvenc/h264_qsv/h264_amf/libvpx-vp9。
func EncoderArgs(s Settings, encoder string) []string {
	crf := CRFFor(s)
	args := []string{"-c:v", encoder}
	switch encoder {
	case "libx264":
		args = append(args, "-crf", strconv.Itoa(crf), "-preset", presetSpeed(s),
			"-pix_fmt", "yuv420p")
	case "h264_nvenc":
		// -cq 必须配合 -rc vbr + -b:v 0 才按恒定质量走，否则会被默认码率模式盖掉。
		args = append(args, "-rc", "vbr", "-cq", strconv.Itoa(crf), "-b:v", "0",
			"-preset", "p5", "-pix_fmt", "yuv420p")
	case "h264_qsv":
		args = append(args, "-global_quality", strconv.Itoa(crf), "-preset", "medium",
			"-pix_fmt", "nv12")
	case "h264_amf":
		args = append(args, "-quality", "balanced", "-rc", "cqp",
			"-qp_i", strconv.Itoa(crf), "-qp_p", strconv.Itoa(crf), "-pix_fmt", "nv12")
	case "libvpx-vp9":
		args = append(args, "-crf", strconv.Itoa(crf), "-b:v", "0",
			"-deadline", "good", "-cpu-used", "2", "-row-mt", "1", "-pix_fmt", "yuv420p")
	}
	if s.Mute {
		args = append(args, "-an")
	} else if encoder == "libvpx-vp9" {
		args = append(args, "-c:a", "libopus", "-b:a", "128k")
	} else {
		args = append(args, "-c:a", "aac", "-b:a", "128k")
	}
	return args
}

// HWEncoderForGPU 按显卡名称选硬件编码器，无匹配返回空。
// 多显卡时优先独显（NVENC > AMF > QSV），不按枚举顺序：
// 带 Intel 核显 + NVIDIA 独显的机器若先枚举到核显，旧逻辑会误选 QSV。
func HWEncoderForGPU(gpuNames []string) string {
	found := map[string]bool{}
	for _, n := range gpuNames {
		ln := strings.ToLower(n)
		switch {
		case strings.Contains(ln, "nvidia") || strings.Contains(ln, "geforce") ||
			strings.Contains(ln, "quadro") || strings.Contains(ln, "rtx") ||
			strings.Contains(ln, "gtx"):
			found["h264_nvenc"] = true
		case strings.Contains(ln, "amd") || strings.Contains(ln, "radeon"):
			found["h264_amf"] = true
		case strings.Contains(ln, "intel"):
			found["h264_qsv"] = true
		}
	}
	for _, enc := range []string{"h264_nvenc", "h264_amf", "h264_qsv"} {
		if found[enc] {
			return enc
		}
	}
	return ""
}

// EncoderCandidates 按输出格式、计算设备设置与显卡名排出编码器候选顺序：
// WebM 固定 libvpx-vp9；deviceMode 2（CPU）固定 libx264；
// 其余（0 自动 / 1 强制 GPU）有硬件编码器时硬件优先、libx264 兜底。
// 强制 GPU 时硬件失败仍回退 libx264（宁可慢也要出片），回退由 Run 明说日志。
func EncoderCandidates(s Settings, gpuNames []string, deviceMode int) []string {
	if strings.EqualFold(s.Format, "webm") {
		return []string{"libvpx-vp9"}
	}
	if deviceMode == 2 {
		return []string{"libx264"}
	}
	if hw := HWEncoderForGPU(gpuNames); hw != "" {
		return []string{hw, "libx264"}
	}
	return []string{"libx264"}
}

// IsHWEncoder 是否硬件编码器。
func IsHWEncoder(encoder string) bool {
	switch encoder {
	case "h264_nvenc", "h264_qsv", "h264_amf":
		return true
	}
	return false
}

// OutputName 压缩输出文件名：原名_压缩.格式。
func OutputName(srcPath, format string) string {
	base := strings.TrimSuffix(filepath.Base(srcPath), filepath.Ext(srcPath))
	return base + "_压缩." + strings.ToLower(format)
}
