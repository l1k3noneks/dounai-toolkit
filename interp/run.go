package interp

// 管线：ffprobe 探测 → 小图逐帧分析（去重/转场）→ FFmpeg 抽帧
// → 按转场分段跑 RIFE → FFmpeg 硬件编码导出（音频保留）。
// 任一步失败明确报错并清理临时帧，绝不静默假成功；
// 无 GPU 时 RIFE 报错原文透传到日志与失败原因。

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"ncmconverter/compress"
)

// RunOptions 单文件补帧参数。
type RunOptions struct {
	FFmpegPath  string
	FFprobePath string
	RifePath    string // engines/rife/rife-ncnn-vulkan.exe
	ModelDir    string // engines/rife/rife-v4.13
	Input       string
	Output      string
	Settings    Settings
	TempRoot    string // 临时帧目录根（缓存目录），空则系统临时
	GPUNames    []string
	DeviceMode  int // 0 自动 1 强制GPU 2 CPU（编码器选择，与设置页一致）

	// 已知元数据（页面探测过可传入，0 则管线内 ffprobe）
	Duration float64
	SrcFPS   float64
	Width    int
	Height   int

	Logf         func(format string, args ...interface{})
	OnProgress   func(frac float64)
	ConfigureCmd func(cmd *exec.Cmd)
}

// Result 管线结果摘要（日志/列表副标题用）。
type Result struct {
	SrcFPS     float64
	OutFPS     float64
	Duration   float64
	SrcFrames  int
	KeptFrames int
	Removed    int
	Pattern    string
	OutFrames  int
	Encoder    string
}

func (o RunOptions) logf(format string, args ...interface{}) {
	if o.Logf != nil {
		o.Logf(format, args...)
	}
}

func (o RunOptions) progress(frac float64) {
	if o.OnProgress != nil {
		if frac < 0 {
			frac = 0
		}
		if frac > 1 {
			frac = 1
		}
		o.OnProgress(frac)
	}
}

type probeInfo struct {
	duration float64
	fps      float64
	width    int
	height   int
	hasAudio bool
}

func probe(ctx context.Context, ffprobe, input string) (probeInfo, error) {
	cmd := exec.CommandContext(ctx, ffprobe, "-v", "error",
		"-show_entries", "stream=codec_type,width,height,avg_frame_rate,r_frame_rate",
		"-show_entries", "format=duration", "-of", "json", input)
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return probeInfo{}, fmt.Errorf("ffprobe 探测失败：%w", err)
	}
	var p struct {
		Streams []struct {
			CodecType string `json:"codec_type"`
			Width     int    `json:"width"`
			Height    int    `json:"height"`
			AvgRate   string `json:"avg_frame_rate"`
			RFrame    string `json:"r_frame_rate"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &p); err != nil {
		return probeInfo{}, fmt.Errorf("ffprobe 输出解析失败：%w", err)
	}
	var info probeInfo
	info.duration, _ = strconv.ParseFloat(p.Format.Duration, 64)
	for _, st := range p.Streams {
		if st.CodecType == "audio" {
			info.hasAudio = true
		}
		if st.CodecType == "video" && info.width == 0 {
			info.width, info.height = st.Width, st.Height
			info.fps = parseRate(st.AvgRate)
			if info.fps <= 0 {
				info.fps = parseRate(st.RFrame)
			}
		}
	}
	if info.width == 0 || info.fps <= 0 || info.duration <= 0 {
		return info, fmt.Errorf("无法识别视频信息（尺寸 %dx%d，帧率 %.3f，时长 %.2fs）",
			info.width, info.height, info.fps, info.duration)
	}
	return info, nil
}

func parseRate(s string) float64 {
	parts := strings.Split(s, "/")
	if len(parts) != 2 {
		v, _ := strconv.ParseFloat(s, 64)
		return v
	}
	num, _ := strconv.ParseFloat(parts[0], 64)
	den, _ := strconv.ParseFloat(parts[1], 64)
	if den == 0 {
		return 0
	}
	return num / den
}

// analysisSize 分析小图尺寸（灰度）：够判定重复/转场，又快。
const analysisW, analysisH = 96, 54

// analyzeSmallFrames 用 FFmpeg 把视频缩成 96x54 灰度逐帧读入分析。
func (o RunOptions) analyzeSmallFrames(ctx context.Context) ([][]byte, error) {
	cmd := exec.CommandContext(ctx, o.FFmpegPath, "-v", "error", "-i", o.Input,
		"-map", "0:v:0", "-vf", fmt.Sprintf("scale=%d:%d,format=gray", analysisW, analysisH),
		"-f", "rawvideo", "-")
	hideWindow(cmd)
	if o.ConfigureCmd != nil {
		o.ConfigureCmd(cmd)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr := &tailBuffer{max: 4096}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("FFmpeg 启动失败：%w", err)
	}
	frameSize := analysisW * analysisH
	var frames [][]byte
	buf := make([]byte, frameSize)
	for {
		if _, err := io.ReadFull(stdout, buf); err != nil {
			break
		}
		cp := make([]byte, frameSize)
		copy(cp, buf)
		frames = append(frames, cp)
	}
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("逐帧分析失败：%s", lastErrLine(stderr.String(), err))
	}
	if len(frames) == 0 {
		return nil, fmt.Errorf("逐帧分析没有读到任何帧")
	}
	return frames, nil
}

// extractFrames 抽全部帧为 JPG（q2 高质量），返回帧文件列表（升序）。
func (o RunOptions) extractFrames(ctx context.Context, dir string, expect int) ([]string, error) {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, o.FFmpegPath, "-v", "error", "-y", "-i", o.Input,
		"-map", "0:v:0", "-q:v", "2", filepath.Join(dir, "%08d.jpg"))
	hideWindow(cmd)
	if o.ConfigureCmd != nil {
		o.ConfigureCmd(cmd)
	}
	stderr := &tailBuffer{max: 4096}
	cmd.Stderr = stderr
	// 抽帧进度：轮询已落盘帧数
	done := make(chan error, 1)
	go func() { done <- cmd.Run() }()
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, fmt.Errorf("抽帧失败：%s", lastErrLine(stderr.String(), err))
			}
			files, _ := filepath.Glob(filepath.Join(dir, "*.jpg"))
			sort.Strings(files)
			if len(files) == 0 {
				return nil, fmt.Errorf("抽帧没有产出任何帧")
			}
			return files, nil
		case <-ticker.C:
			if expect > 0 {
				files, _ := filepath.Glob(filepath.Join(dir, "*.jpg"))
				o.progress(0.05 + 0.10*float64(len(files))/float64(expect))
			}
		}
	}
}

// runRife 对一段帧目录跑 RIFE 到目标帧数，轮询产出帧数报进度。
func (o RunOptions) runRife(ctx context.Context, inDir, outDir string,
	target int, progBase, progSpan float64) error {
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return err
	}
	args := []string{"-i", inDir, "-o", outDir,
		"-n", strconv.Itoa(target), "-m", o.ModelDir, "-f", "%08d.jpg"}
	if o.Width > 1920 || o.Height > 1080 {
		args = append(args, "-u") // UHD 模式：大分辨率分块推理防爆显存
	}
	cmd := exec.CommandContext(ctx, o.RifePath, args...)
	hideWindow(cmd)
	if o.ConfigureCmd != nil {
		o.ConfigureCmd(cmd)
	}
	stderr := &tailBuffer{max: 8192}
	cmd.Stdout = stderr
	cmd.Stderr = stderr
	done := make(chan error, 1)
	go func() { done <- cmd.Run() }()
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return fmt.Errorf("RIFE 补帧失败（无可用 GPU/Vulkan 时会这样）：%s",
					lastErrLine(stderr.String(), err))
			}
			files, _ := filepath.Glob(filepath.Join(outDir, "*.jpg"))
			if len(files) < target {
				return fmt.Errorf("RIFE 产出帧数不足：%d/%d（%s）",
					len(files), target, lastErrLine(stderr.String(), nil))
			}
			o.progress(progBase + progSpan)
			return nil
		case <-ticker.C:
			files, _ := filepath.Glob(filepath.Join(outDir, "*.jpg"))
			frac := float64(len(files)) / float64(max(target, 1))
			o.progress(progBase + progSpan*frac)
		}
	}
}

// encodeFrames 帧序列 + 原音轨编码导出 MP4（硬件编码优先，失败回退）。
func (o RunOptions) encodeFrames(ctx context.Context, framesDir string,
	outFPS, duration float64, hasAudio bool) (string, error) {
	settings := compress.Settings{Preset: 2, Format: "mp4"} // 高质量 CRF20
	candidates := compress.EncoderCandidates(settings, o.GPUNames, o.DeviceMode)
	var lastErr error
	for i, encoder := range candidates {
		if err := compress.ProbeEncoder(ctx, o.FFmpegPath, encoder); err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			lastErr = err
			o.logf("编码器 %s 探测不可用（%v）%s", encoder, err,
				nextNote(candidates, i))
			continue
		}
		o.logf("使用编码器 %s 导出", encoder)
		err := o.encodeOnce(ctx, framesDir, outFPS, duration, hasAudio, settings, encoder)
		if err == nil {
			return encoder, nil
		}
		os.Remove(o.Output)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		lastErr = err
		o.logf("编码器 %s 导出失败（%v），已删残文件%s", encoder, err,
			nextNote(candidates, i))
	}
	return "", fmt.Errorf("导出编码全部失败：%w", lastErr)
}

func nextNote(candidates []string, i int) string {
	if i+1 < len(candidates) {
		return "，自动回退 " + candidates[i+1]
	}
	return ""
}

func (o RunOptions) encodeOnce(ctx context.Context, framesDir string,
	outFPS, duration float64, hasAudio bool, settings compress.Settings, encoder string) error {
	args := []string{"-v", "error", "-y"}
	args = append(args, compress.EncoderGlobalArgs(encoder)...)
	args = append(args, "-framerate", strconv.FormatFloat(outFPS, 'f', 6, 64),
		"-i", filepath.Join(framesDir, "%08d.jpg"), "-i", o.Input,
		"-map", "0:v:0")
	if hasAudio {
		args = append(args, "-map", "1:a:0?")
	}
	encArgs := compress.EncoderArgs(settings, encoder)
	args = append(args, encArgs...)
	args = append(args, "-shortest", "-movflags", "+faststart",
		"-progress", "pipe:1", "-nostats", o.Output)
	cmd := exec.CommandContext(ctx, o.FFmpegPath, args...)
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
		if strings.HasPrefix(line, "out_time_us=") && duration > 0 {
			us, _ := strconv.ParseFloat(strings.TrimPrefix(line, "out_time_us="), 64)
			o.progress(0.85 + 0.15*us/1e6/duration)
		}
	}
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%s", lastErrLine(stderr.String(), err))
	}
	if info, err := os.Stat(o.Output); err != nil || info.Size() == 0 {
		return fmt.Errorf("导出文件为空")
	}
	return nil
}

// Run 执行单文件管线。DedupOnly 时不跑 RIFE（不需要引擎），
// 保留帧按内容帧率编码，时长与原片一致。
func Run(ctx context.Context, o RunOptions) (Result, error) {
	var res Result
	s := o.Settings
	if !s.DedupOnly {
		if _, err := os.Stat(o.RifePath); err != nil {
			return res, fmt.Errorf("补帧引擎不存在：%s（请先完成按需下载）", o.RifePath)
		}
		if _, err := os.Stat(filepath.Join(o.ModelDir, "flownet.bin")); err != nil {
			return res, fmt.Errorf("补帧模型不存在：%s（请先完成按需下载）", o.ModelDir)
		}
		if s.TargetFPS <= 0 {
			return res, fmt.Errorf("目标帧率不合法：%.2f", s.TargetFPS)
		}
	}
	info, err := probe(ctx, o.FFprobePath, o.Input)
	if err != nil {
		return res, err
	}
	o.Duration, o.SrcFPS, o.Width, o.Height = info.duration, info.fps, info.width, info.height
	res.SrcFPS, res.Duration = info.fps, info.duration
	o.logf("源视频：%dx%d · %s fps · 时长 %s%s", info.width, info.height,
		trimFPS(info.fps), formatSeconds(info.duration),
		map[bool]string{true: " · 含音轨", false: " · 无音轨"}[info.hasAudio])
	if !s.DedupOnly && s.TargetFPS <= info.fps && !s.Dedup {
		o.logf("注意：目标帧率不高于源帧率，补帧效果有限（建议先去重或选更高帧率）")
	}

	// 临时工作目录（帧文件），结束清理
	root := o.TempRoot
	if root == "" {
		root = os.TempDir()
	}
	work, err := os.MkdirTemp(root, "interp-*")
	if err != nil {
		return res, fmt.Errorf("创建临时目录失败：%w", err)
	}
	defer os.RemoveAll(work)

	// 1) 逐帧分析（去重/转场）
	o.progress(0.01)
	small, err := o.analyzeSmallFrames(ctx)
	if err != nil {
		return res, err
	}
	dedup := s.Dedup || s.DedupOnly
	an := AnalyzeFrames(small, dedup, s.DedupMode, s.SceneDetect)
	res.SrcFrames, res.KeptFrames, res.Removed, res.Pattern =
		an.Total, len(an.Keep), an.Removed, an.Pattern
	if dedup {
		o.logf("去重复帧：%d → %d 帧（删 %d 张重复保持帧%s），内容帧率约 %s fps",
			an.Total, len(an.Keep), an.Removed,
			map[bool]string{true: "，" + an.Pattern, false: ""}[an.Pattern != ""],
			trimFPS(float64(len(an.Keep))/info.duration))
	}
	if s.SceneDetect && len(an.Cuts) > 0 {
		o.logf("转场识别：发现 %d 处镜头切换，分段补帧不跨镜插帧", len(an.Cuts))
	}
	o.progress(0.05)

	// 2) 抽帧
	frames, err := o.extractFrames(ctx, filepath.Join(work, "src"), an.Total)
	if err != nil {
		return res, err
	}
	if len(frames) != an.Total {
		// 抽帧数与分析帧数不一致（VFR 等）：以抽帧为准重对齐保留表
		o.logf("注意：抽帧 %d 张与分析 %d 帧不一致，按比例对齐（可能是可变帧率源）",
			len(frames), an.Total)
		an = realign(an, len(frames))
		res.KeptFrames = len(an.Keep)
	}

	// 3) 保留帧按段整理到段目录（硬链接优先，失败复制）
	segs := an.Segments()
	segDirs := make([]string, len(segs))
	segSrc := make([]int, len(segs))
	for si, seg := range segs {
		dir := filepath.Join(work, fmt.Sprintf("seg%03d", si))
		if err := os.MkdirAll(dir, 0755); err != nil {
			return res, err
		}
		for j := seg[0]; j < seg[1]; j++ {
			src := frames[an.Keep[j]]
			dst := filepath.Join(dir, fmt.Sprintf("%08d.jpg", j-seg[0]+1))
			if err := linkOrCopy(src, dst); err != nil {
				return res, err
			}
		}
		segDirs[si] = dir
		segSrc[si] = seg[1] - seg[0]
	}

	// 4) 补帧或单独去重
	outDir := filepath.Join(work, "out")
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return res, err
	}
	var outFPS float64
	var outCount int
	if s.DedupOnly {
		// 保留帧直接编号为输出序列，内容帧率编码、时长不变
		n := 0
		for _, dir := range segDirs {
			files, _ := filepath.Glob(filepath.Join(dir, "*.jpg"))
			sort.Strings(files)
			for _, f := range files {
				n++
				if err := linkOrCopy(f, filepath.Join(outDir, fmt.Sprintf("%08d.jpg", n))); err != nil {
					return res, err
				}
			}
		}
		outCount = n
		outFPS = float64(n) / info.duration
		o.progress(0.85)
		o.logf("单独去重导出：%d 帧 · 内容帧率 %s fps · 时长不变", n, trimFPS(outFPS))
	} else {
		total := TargetFrameCount(info.duration, s.TargetFPS)
		segTargets := SegmentFrames(segSrc, total)
		doneSrc := 0
		outN := 0
		for si, dir := range segDirs {
			target := segTargets[si]
			segOut := filepath.Join(work, fmt.Sprintf("segout%03d", si))
			span := 0.70 * float64(segSrc[si]) / float64(max(len(an.Keep), 1))
			base := 0.15 + 0.70*float64(doneSrc)/float64(max(len(an.Keep), 1))
			if segSrc[si] <= 1 {
				// 单帧段（转场孤帧）：原样保留，不插帧
				if err := os.MkdirAll(segOut, 0755); err != nil {
					return res, err
				}
				files, _ := filepath.Glob(filepath.Join(dir, "*.jpg"))
				for i, f := range files {
					if err := linkOrCopy(f, filepath.Join(segOut, fmt.Sprintf("%08d.jpg", i+1))); err != nil {
						return res, err
					}
				}
			} else {
				o.logf("补帧段 %d/%d：%d → %d 帧（%s）", si+1, len(segDirs),
					segSrc[si], target, s.Model.Label)
				if err := o.runRife(ctx, dir, segOut, target, base, span); err != nil {
					return res, err
				}
			}
			// 段产出汇入总输出序列
			files, _ := filepath.Glob(filepath.Join(segOut, "*.jpg"))
			sort.Strings(files)
			for _, f := range files {
				outN++
				if err := linkOrCopy(f, filepath.Join(outDir, fmt.Sprintf("%08d.jpg", outN))); err != nil {
					return res, err
				}
			}
			doneSrc += segSrc[si]
		}
		outCount = outN
		outFPS = s.TargetFPS
		o.logf("补帧完成：共 %d 帧 · %s fps", outCount, trimFPS(outFPS))
	}
	res.OutFrames, res.OutFPS = outCount, outFPS

	// 5) 编码导出（音频保留）
	encoder, err := o.encodeFrames(ctx, outDir, outFPS, info.duration, info.hasAudio)
	if err != nil {
		return res, err
	}
	res.Encoder = encoder
	o.progress(1)
	return res, nil
}

// realign 抽帧数与分析帧数不一致时把保留/转场下标按比例映射。
func realign(an Analysis, total int) Analysis {
	if an.Total == 0 || total == 0 {
		return an
	}
	mapIdx := func(i int) int {
		v := i * total / an.Total
		if v >= total {
			v = total - 1
		}
		return v
	}
	keep := an.Keep[:0]
	seen := map[int]bool{}
	for _, k := range an.Keep {
		v := mapIdx(k)
		if !seen[v] {
			seen[v] = true
			keep = append(keep, v)
		}
	}
	an.Keep = keep
	an.Total = total
	an.Removed = total - len(keep)
	// 转场位置是 Keep 下标，映射后可能越界，钳制去重
	var cuts []int
	for _, c := range an.Cuts {
		if c > 0 && c < len(keep) && (len(cuts) == 0 || cuts[len(cuts)-1] != c) {
			cuts = append(cuts, c)
		}
	}
	an.Cuts = cuts
	return an
}

func linkOrCopy(src, dst string) error {
	if err := os.Link(src, dst); err == nil {
		return nil
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0644)
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// tailBuffer 只保留尾部 max 字节。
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

// lastErrLine 挑最能说明原因的一行报错。
func lastErrLine(output string, err error) string {
	var lines []string
	for _, l := range strings.Split(output, "\n") {
		if s := strings.TrimSpace(l); s != "" {
			lines = append(lines, s)
		}
	}
	for _, l := range lines {
		ll := strings.ToLower(l)
		for _, kw := range []string{"error", "failed", "cannot", "no vulkan",
			"not found", "invalid", "unsupported", "denied"} {
			if strings.Contains(ll, kw) {
				return truncLine(l)
			}
		}
	}
	if len(lines) > 0 {
		return truncLine(lines[len(lines)-1])
	}
	if err != nil {
		return err.Error()
	}
	return "未知错误"
}

func truncLine(s string) string {
	if r := []rune(s); len(r) > 220 {
		return string(r[:220]) + "…"
	}
	return s
}
