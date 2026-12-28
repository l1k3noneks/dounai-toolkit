package compress

// 编码器可用性探测：列表里有 ≠ 真能用（v2.2.0 的教训：LGPL 构建
// --disable-libx264，且 h264_nvenc 虽在列表中、实际初始化失败）。
// 探测 = 先查 -encoders 列表，再用 lavfi 生成 1 帧真试编码。

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// probeTimeout 单个编码器试编码超时（NVENC/QSV 首次初始化可能较慢）。
const probeTimeout = 20 * time.Second

var (
	probeMu    sync.Mutex
	probeCache = map[string]error{} // key: ffmpegPath + "\x00" + encoder
	listCache  = map[string]map[string]bool{}
)

// ResetProbeCache 清空探测缓存（如更换引擎文件后调用）。
func ResetProbeCache() {
	probeMu.Lock()
	defer probeMu.Unlock()
	probeCache = map[string]error{}
	listCache = map[string]map[string]bool{}
}

// ParseEncoders 解析 `ffmpeg -encoders` 输出，返回编码器名集合。
func ParseEncoders(output string) map[string]bool {
	encoders := map[string]bool{}
	inList := false
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "---") {
			inList = true
			continue
		}
		if !inList {
			continue
		}
		fields := strings.Fields(line)
		// 行格式： " V....D libx264   libx264 H.264 ..."
		if len(fields) >= 2 && len(fields[0]) == 6 {
			encoders[fields[1]] = true
		}
	}
	return encoders
}

// ListedEncoders 运行 ffmpeg -encoders 并解析（结果缓存）。
func ListedEncoders(ctx context.Context, ffmpegPath string) (map[string]bool, error) {
	probeMu.Lock()
	if cached, ok := listCache[ffmpegPath]; ok {
		probeMu.Unlock()
		return cached, nil
	}
	probeMu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpegPath, "-hide_banner", "-encoders")
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("运行 ffmpeg -encoders 失败：%w", err)
	}
	encoders := ParseEncoders(string(out))
	probeMu.Lock()
	listCache[ffmpegPath] = encoders
	probeMu.Unlock()
	return encoders, nil
}

// EncoderGlobalArgs 编码器需要的全局参数（放在 -i 之前）。
// QSV 显式初始化 oneVPL 设备，否则部分驱动下编码器建不出 MFX 会话。
func EncoderGlobalArgs(encoder string) []string {
	if encoder == "h264_qsv" {
		return []string{"-init_hw_device", "qsv=hw"}
	}
	return nil
}

// ProbeArgs 试编码参数：lavfi 黑帧 320x240 编 1 帧到 null。
// 像素格式与正式压缩一致，保证探测结论能代表正式路径。
func ProbeArgs(encoder string) []string {
	args := []string{"-v", "error"}
	args = append(args, EncoderGlobalArgs(encoder)...)
	args = append(args,
		"-f", "lavfi", "-i", "color=c=black:size=320x240:rate=1",
		"-frames:v", "1", "-an", "-c:v", encoder)
	switch encoder {
	case "libx264":
		args = append(args, "-preset", "ultrafast", "-pix_fmt", "yuv420p")
	case "h264_nvenc":
		args = append(args, "-rc", "vbr", "-cq", "28", "-b:v", "0", "-pix_fmt", "yuv420p")
	case "h264_qsv", "h264_amf":
		args = append(args, "-pix_fmt", "nv12")
	case "libvpx-vp9":
		args = append(args, "-crf", "32", "-b:v", "0",
			"-deadline", "realtime", "-cpu-used", "8", "-pix_fmt", "yuv420p")
	}
	return append(args, "-f", "null", "-")
}

// ProbeEncoder 验证编码器在当前机器上真能编码 1 帧。
// 结果按 ffmpeg 路径+编码器缓存，批量压缩只探一次；
// 正式压缩失败后 Run 会把该编码器标记为不可用，后续文件直接回退。
func ProbeEncoder(ctx context.Context, ffmpegPath, encoder string) error {
	key := ffmpegPath + "\x00" + encoder
	probeMu.Lock()
	if err, ok := probeCache[key]; ok {
		probeMu.Unlock()
		return err
	}
	probeMu.Unlock()

	err := probeEncoder(ctx, ffmpegPath, encoder)
	// 用户取消导致的失败不缓存，下次重试。
	if ctx.Err() == nil {
		probeMu.Lock()
		probeCache[key] = err
		probeMu.Unlock()
	}
	return err
}

func probeEncoder(ctx context.Context, ffmpegPath, encoder string) error {
	listed, err := ListedEncoders(ctx, ffmpegPath)
	if err != nil {
		return err
	}
	if !listed[encoder] {
		return fmt.Errorf("编码器 %s 不在当前 FFmpeg 构建中（Encoder not found）", encoder)
	}
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(pctx, ffmpegPath, ProbeArgs(encoder)...)
	hideWindow(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("试编码 1 帧失败：%s", lastLine(string(out), err))
	}
	return nil
}

// markEncoderUnusable 正式压缩失败后标记，批量后续文件不再重试该编码器。
func markEncoderUnusable(ffmpegPath, encoder string, cause error) {
	probeMu.Lock()
	defer probeMu.Unlock()
	probeCache[ffmpegPath+"\x00"+encoder] =
		fmt.Errorf("正式压缩失败，已标记不可用：%w", cause)
}

// lastLine 从 ffmpeg 输出里挑最能说明原因的一行：优先首个含
// Cannot/Error/failed 等关键词的行（根因通常在最前面，末行多是
// "Nothing was written" 之类的连带报错），无则取最后一行。
func lastLine(output string, err error) string {
	var lines []string
	for _, l := range strings.Split(output, "\n") {
		if s := strings.TrimSpace(l); s != "" {
			lines = append(lines, s)
		}
	}
	pick := ""
	for _, l := range lines {
		ll := strings.ToLower(l)
		if strings.Contains(ll, "nothing was written") {
			continue
		}
		for _, kw := range []string{"cannot", "error", "failed", "unsupported",
			"not found", "no such", "invalid", "unable", "denied"} {
			if strings.Contains(ll, kw) {
				pick = l
				break
			}
		}
		if pick != "" {
			break
		}
	}
	if pick == "" && len(lines) > 0 {
		pick = lines[len(lines)-1]
	}
	if pick == "" {
		if err != nil {
			return err.Error()
		}
		return "未知错误"
	}
	// 去掉 "[h264_nvenc @ 0x...] " 前缀，只留原因本身。
	if strings.HasPrefix(pick, "[") {
		if i := strings.Index(pick, "] "); i >= 0 {
			pick = pick[i+2:]
		}
	}
	if r := []rune(pick); len(r) > 200 {
		pick = string(r[:200]) + "…"
	}
	return pick
}
