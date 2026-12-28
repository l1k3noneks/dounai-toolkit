// Package vocal 人声分离的纯逻辑：文件类型、输出命名、设备模式。
package vocal

import (
	"fmt"
	"path/filepath"
	"strings"
)

// AudioExts 支持分离的输入格式。
var AudioExts = map[string]bool{
	".mp3": true, ".flac": true, ".wav": true, ".m4a": true, ".ogg": true,
	".aac": true, ".wma": true, ".opus": true,
}

func IsAudio(path string) bool {
	return AudioExts[strings.ToLower(filepath.Ext(path))]
}

// VideoExts 支持分离的视频输入格式（引擎用 FFmpeg 抽取音轨）。
var VideoExts = map[string]bool{
	".mp4": true, ".mkv": true, ".mov": true, ".webm": true, ".avi": true,
	".flv": true, ".wmv": true, ".m4v": true, ".ts": true, ".mpg": true,
	".mpeg": true, ".3gp": true,
}

func IsVideo(path string) bool {
	return VideoExts[strings.ToLower(filepath.Ext(path))]
}

// IsMediaInput 是否可作为分离输入（音频或视频）。
func IsMediaInput(path string) bool {
	return IsAudio(path) || IsVideo(path)
}

// StemNames 给定源文件与输出格式（wav/flac/mp3），返回人声/伴奏文件名。
func StemNames(srcPath, format string) (vocals, inst string) {
	base := strings.TrimSuffix(filepath.Base(srcPath), filepath.Ext(srcPath))
	ext := ".wav"
	switch {
	case strings.EqualFold(format, "mp3"):
		ext = ".mp3"
	case strings.EqualFold(format, "flac"):
		ext = ".flac"
	}
	return base + "_人声" + ext, base + "_伴奏" + ext
}

// UniquePath 目标已存在时加 (1)(2)… 后缀（exists 由调用方注入便于测试）。
func UniquePath(path string, exists func(string) bool) string {
	if !exists(path) {
		return path
	}
	ext := filepath.Ext(path)
	base := strings.TrimSuffix(path, ext)
	for i := 1; ; i++ {
		p := fmt.Sprintf("%s (%d)%s", base, i, ext)
		if !exists(p) {
			return p
		}
	}
}

// DeviceMode 计算设备：0 自动优先 GPU，1 强制 GPU，2 CPU。
func DeviceArg(mode int) string {
	switch mode {
	case 1:
		return "gpu"
	case 2:
		return "cpu"
	default:
		return "auto"
	}
}

func DeviceLabel(mode int) string {
	switch mode {
	case 1:
		return "强制 GPU (DirectML)"
	case 2:
		return "CPU"
	default:
		return "自动优先 GPU"
	}
}

// ChunkCount MDX 分块数：GEN=253440 样点/块（与引擎脚本一致）。
const GenSamples = 253440

func ChunkCount(samples int64) int64 {
	if samples <= 0 {
		return 0
	}
	return (samples + GenSamples - 1) / GenSamples
}
