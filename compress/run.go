package compress

// Run：带编码器探测与自动回退的单文件压缩执行。
// 页面层只需传入设置/显卡/设备模式与日志、进度回调，不再自己拼回退循环。

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// RunOptions 单文件压缩参数。
type RunOptions struct {
	FFmpegPath string
	Input      string
	Output     string
	Settings   Settings
	GPUNames   []string
	DeviceMode int // 0 自动 GPU 1 强制 GPU 2 CPU（与设置页一致）

	Duration   float64 // 秒，用于进度换算；0 表示未知（不回调进度）
	Logf       func(format string, args ...interface{})
	OnProgress func(frac float64)
	// ConfigureCmd 可选：在隐藏窗口属性设置后、启动前调整子进程
	//（如降低优先级）。注意不要覆盖 SysProcAttr 的隐藏窗口标志。
	ConfigureCmd func(cmd *exec.Cmd)
}

func (o RunOptions) logf(format string, args ...interface{}) {
	if o.Logf != nil {
		o.Logf(format, args...)
	}
}

// BuildArgs 构建正式压缩的完整 ffmpeg 参数（不含 ffmpeg 本身）。
func BuildArgs(o RunOptions, encoder string) []string {
	args := []string{"-v", "error", "-y"}
	args = append(args, EncoderGlobalArgs(encoder)...)
	args = append(args, "-i", o.Input)
	if vf := VideoFilter(o.Settings); vf != "" {
		args = append(args, "-vf", vf)
	}
	args = append(args, EncoderArgs(o.Settings, encoder)...)
	if f := strings.ToLower(o.Settings.Format); f == "mp4" || f == "mov" {
		args = append(args, "-movflags", "+faststart")
	}
	return append(args, "-progress", "pipe:1", "-nostats", o.Output)
}

// Run 按候选顺序逐个探测、试压：
//   - 探测（列表 + 试编码 1 帧）不过 → 跳过并明说原因；
//   - 正式压缩失败 → 删残文件、标记该编码器不可用、回退下一个候选；
//   - 成功 → 日志明说最终编码器并返回其名称。
//
// 全部候选失败返回聚合错误；ctx 取消时删残文件并返回 ctx.Err()。
func Run(ctx context.Context, o RunOptions) (string, error) {
	candidates := EncoderCandidates(o.Settings, o.GPUNames, o.DeviceMode)
	if len(o.GPUNames) > 0 && !strings.EqualFold(o.Settings.Format, "webm") {
		o.logf("检测到显卡：%s", strings.Join(o.GPUNames, " / "))
	}
	o.logf("编码器候选顺序：%s", strings.Join(candidates, " → "))

	var lastErr error
	for i, encoder := range candidates {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if err := ProbeEncoder(ctx, o.FFmpegPath, encoder); err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			lastErr = err
			if i+1 < len(candidates) {
				o.logf("编码器 %s 探测不可用（%v），自动回退 %s",
					encoder, err, candidates[i+1])
			} else {
				o.logf("编码器 %s 探测不可用（%v）", encoder, err)
			}
			continue
		}
		o.logf("使用编码器 %s 压缩%s", encoder, hwNote(encoder))
		err := o.runOnce(ctx, encoder)
		if err == nil {
			o.logf("压缩完成，最终编码器：%s%s", encoder, hwNote(encoder))
			return encoder, nil
		}
		os.Remove(o.Output) // 删残文件，避免半成品冒充结果
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		lastErr = err
		markEncoderUnusable(o.FFmpegPath, encoder, err)
		if i+1 < len(candidates) {
			o.logf("编码器 %s 压缩失败（%v），已删残文件，自动回退 %s",
				encoder, err, candidates[i+1])
		}
	}
	return "", fmt.Errorf("所有候选编码器均失败（%s）：%w",
		strings.Join(candidates, " → "), lastErr)
}

func hwNote(encoder string) string {
	if IsHWEncoder(encoder) {
		return "（硬件编码）"
	}
	if encoder == "libx264" {
		return "（CPU 编码）"
	}
	return ""
}

// runOnce 用指定编码器跑一次 ffmpeg，解析 -progress 回调进度。
func (o RunOptions) runOnce(ctx context.Context, encoder string) error {
	cmd := exec.CommandContext(ctx, o.FFmpegPath, BuildArgs(o, encoder)...)
	hideWindow(cmd)
	if o.ConfigureCmd != nil {
		o.ConfigureCmd(cmd)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr := &tailBuffer{max: 8192}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("FFmpeg 启动失败：%w", err)
	}
	sc := bufio.NewScanner(stdout)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if o.OnProgress == nil || o.Duration <= 0 {
			continue
		}
		if strings.HasPrefix(line, "out_time_us=") {
			us, _ := strconv.ParseFloat(strings.TrimPrefix(line, "out_time_us="), 64)
			frac := us / 1e6 / o.Duration
			if frac > 1 {
				frac = 1
			}
			if frac >= 0 {
				o.OnProgress(frac)
			}
		}
	}
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%s", lastLine(stderr.String(), err))
	}
	return nil
}

// tailBuffer 只保留尾部 max 字节，避免长任务 stderr 无限增长。
type tailBuffer struct {
	max int
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-t.max:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string { return string(t.buf) }
