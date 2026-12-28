package main

// 人声分离页：本体只做调度，AI 引擎与模型在 exe 同目录的
// engines/（Python 运行时 + ONNX Runtime DirectML + FFmpeg + separator.py）
// 与 models/vocal-separation/（UVR-MDX-NET-Voc_FT.onnx）里，
// 按 exe 所在目录相对定位，缺失时弹窗明说缺哪个文件、应放哪。

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lxn/walk"

	"ncmconverter/compress"
	"ncmconverter/vocal"
)

// VocalItem 分离列表行。
type VocalItem struct {
	path     string
	title    string
	sub      string
	cover    *walk.Bitmap
	state    int
	progress float64 // 0..1，未知 -1
	errMsg   string
	outPath  string // 人声文件路径（双击打开目录用）
	elapsed  time.Duration
}

func (a *App) vocalLogf(format string, args ...interface{}) {
	line := time.Now().Format("15:04:05") + "  " + fmt.Sprintf(format, args...)
	appendRunLog("人声分离", line)
	a.vocalLogLines = append(a.vocalLogLines, line)
	if len(a.vocalLogLines) > 200 {
		a.vocalLogLines = a.vocalLogLines[len(a.vocalLogLines)-200:]
	}
}

// ---------- 引擎定位 ----------

func exeDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	return filepath.Dir(exe)
}

type enginePaths struct {
	python  string
	script  string
	ffmpeg  string
	ffprobe string
	model   string
}

// locateEngines 按 exe 目录定位引擎与模型；缺失返回清单（相对路径描述）。
func locateEngines() (enginePaths, []string) {
	base := exeDir()
	ep := enginePaths{
		python:  filepath.Join(base, "engines", "python", "python.exe"),
		script:  filepath.Join(base, "engines", "separator.py"),
		ffmpeg:  filepath.Join(base, "engines", "ffmpeg.exe"),
		ffprobe: filepath.Join(base, "engines", "ffprobe.exe"),
	}
	if models := scanVocalModels(); len(models) > 0 {
		ep.model = models[0].path
	} else {
		ep.model = filepath.Join(base, "models", "vocal-separation", "*.onnx")
	}
	var missing []string
	for _, f := range []struct{ path, desc string }{
		{ep.python, `engines\python\python.exe（引擎运行时）`},
		{ep.script, `engines\separator.py（分离脚本）`},
		{ep.ffmpeg, `engines\ffmpeg.exe（音视频编解码）`},
		{ep.ffprobe, `engines\ffprobe.exe（媒体信息读取）`},
		{ep.model, `models\vocal-separation\ 文件夹里至少一个 .onnx 模型（如 Kim_Vocal_2.onnx）`},
	} {
		if _, err := os.Stat(f.path); err != nil {
			missing = append(missing, "· "+f.desc)
		}
	}
	return ep, missing
}

// ---------- 布局与绘制 ----------

// ---------- 模型扫描（条目12） ----------

type vocalModel struct {
	name string // 文件名（不含扩展名）
	path string
	tag  string // 标注：人声推荐/均衡推荐/伴奏推荐
	desc string
}

// knownModelInfo 已知模型标注与能力描述、默认优先级（越小越优先）。
// 优先用 vocal.KnownModels 元数据，未知文件按名字模式兜底标注。
func knownModelInfo(name string) (tag, desc string, prio int) {
	if m, ok := vocal.ModelByFile(name + ".onnx"); ok {
		for i, km := range vocal.KnownModels {
			if km.File == m.File {
				return m.Tag, m.Name + "：" + m.Desc, i
			}
		}
		return m.Tag, m.Name + "：" + m.Desc, 4
	}
	ln := strings.ToLower(name)
	switch {
	case strings.Contains(ln, "kim_vocal"):
		return "人声推荐", "Kim_Vocal_2：人声提取干净、齿音保留好，人声与伴奏均衡，推荐默认。", 0
	case strings.Contains(ln, "roformer"):
		return "人声推荐", "RoFormer 系：人声分离质量高、伴奏残留少，速度较慢、更吃显存。", 1
	case strings.Contains(ln, "kara"):
		return "均衡推荐", "Karaoke 系：卡拉 OK 向，人声/伴奏均衡，适合做伴奏带。", 2
	case strings.Contains(ln, "voc_ft"):
		return "伴奏推荐", "UVR-MDX-NET-Voc_FT：伴奏更干净完整，人声轨略带伴奏残留。", 3
	default:
		return "", name + "：自定义模型，效果以实际分离结果为准。", 4
	}
}

// scanVocalModels 扫描 models/vocal-separation/ 下全部 .onnx 自动列出。
func scanVocalModels() []vocalModel {
	dir := filepath.Join(exeDir(), "models", "vocal-separation")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var models []vocalModel
	for _, e := range entries {
		if e.IsDir() || !strings.EqualFold(filepath.Ext(e.Name()), ".onnx") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
		tag, desc, _ := knownModelInfo(name)
		models = append(models, vocalModel{name: name,
			path: filepath.Join(dir, e.Name()), tag: tag, desc: desc})
	}
	sort.Slice(models, func(i, j int) bool {
		_, _, pi := knownModelInfo(models[i].name)
		_, _, pj := knownModelInfo(models[j].name)
		if pi != pj {
			return pi < pj
		}
		return models[i].name < models[j].name
	})
	return models
}

// refreshVocalModels 刷新模型列表；当前选择失效时默认选人声均衡较好的
// （Kim_Vocal_2 若存在，其次 RoFormer/Karaoke/Voc_FT）。
func (a *App) refreshVocalModels() {
	a.vocalModels = scanVocalModels()
	for _, m := range a.vocalModels {
		if m.path == a.vocalModelPath ||
			strings.EqualFold(filepath.Base(m.path), filepath.Base(a.vocalModelPath)) && a.vocalModelPath != "" {
			a.vocalModelPath = m.path
			return
		}
	}
	if len(a.vocalModels) > 0 {
		a.vocalModelPath = a.vocalModels[0].path
	} else {
		a.vocalModelPath = ""
	}
}

func (a *App) currentVocalModel() *vocalModel {
	for i := range a.vocalModels {
		if a.vocalModels[i].path == a.vocalModelPath {
			return &a.vocalModels[i]
		}
	}
	return nil
}

// ---------- 预设（条目11） ----------

func (a *App) applyVocalPreset(pr vocalPreset) {
	a.vocalPresetName = pr.Name
	if pr.Format >= 0 && pr.Format <= 2 {
		a.vocalFormat = pr.Format
	}
	if pr.Segment == 128 || pr.Segment == 256 || pr.Segment == 512 {
		a.vocalSegment = pr.Segment
	}
	if pr.Overlap == -1 || pr.Overlap == 0.25 || pr.Overlap == 0.5 || pr.Overlap == 0.75 {
		a.vocalOverlap = pr.Overlap
	}
	a.vocalUseGPU = pr.UseGPU
	if pr.UseGPU {
		if a.deviceMode == 2 {
			a.deviceMode = 0
		}
	} else {
		a.deviceMode = 2
	}
	switch pr.Only {
	case "both", "vocals", "instrumental":
		a.vocalOnly = pr.Only
	}
	a.vocalSample30 = pr.Sample30
	switch pr.BitDepth {
	case "pcm16", "pcm24", "pcm32", "float":
		a.vocalBitDepth = pr.BitDepth
	}
	a.vocalNormalize = pr.Normalize
	a.refreshVocalModels()
	for _, m := range a.vocalModels {
		if strings.EqualFold(filepath.Base(m.path), pr.Model) {
			a.vocalModelPath = m.path
		}
	}
	if a.vocalPresetNameEdit != nil {
		a.vocalPresetNameEdit.SetText(pr.Name)
	}
	a.vocalLogf("已调用预设：%s", pr.Name)
	a.showToast("已调用预设：" + pr.Name)
}

func (a *App) saveVocalPreset() {
	name := ""
	if a.vocalPresetNameEdit != nil {
		name = strings.TrimSpace(a.vocalPresetNameEdit.Text())
	}
	if name == "" {
		a.showToast("先在输入框里给预设起个名字")
		return
	}
	pr := vocalPreset{Name: name, Model: filepath.Base(a.vocalModelPath),
		Format: a.vocalFormat, Segment: a.vocalSegment, Overlap: a.vocalOverlap,
		UseGPU: a.vocalUseGPU, Only: a.vocalOnly, Sample30: a.vocalSample30,
		BitDepth: a.vocalBitDepth, Normalize: a.vocalNormalize}
	for i := range a.vocalPresets {
		if a.vocalPresets[i].Name == name {
			a.vocalPresets[i] = pr
			a.vocalPresetName = name
			a.saveSettings()
			a.showToast("预设已更新：" + name)
			return
		}
	}
	a.vocalPresets = append(a.vocalPresets, pr)
	a.vocalPresetName = name
	a.saveSettings()
	a.showToast("预设已保存：" + name)
}

func (a *App) deleteVocalPreset() {
	for i, pr := range a.vocalPresets {
		if pr.Name == a.vocalPresetName {
			a.vocalPresets = append(a.vocalPresets[:i], a.vocalPresets[i+1:]...)
			a.vocalPresetName = ""
			a.saveSettings()
			a.showToast("预设已删除：" + pr.Name)
			return
		}
	}
	a.showToast("先从下拉里选一个已保存的预设再删除")
}

// ---------- 参数栏行规格（布局与绘制共用，避免位置对不齐） ----------

type vocalRow struct {
	kind    string // section/hint/button/toggle/divider/outdir/desc/presetname
	id      string
	label   string
	h       int // 含行后间距
	enabled bool
	checked bool
}

func (a *App) vocalRows() []vocalRow {
	busy := a.separating
	hint := "未添加文件，可直接把音频/视频拖进窗口"
	if len(a.vocalItems) > 0 {
		hint = fmt.Sprintf("已添加 %d 个，分离出人声+伴奏两轨", len(a.vocalItems))
	}
	modelLabel, modelDesc := "未找到 .onnx 模型", "把模型放进程序目录 models\\vocal-separation 文件夹后重新打开本页。"
	if m := a.currentVocalModel(); m != nil {
		modelLabel = m.name
		if m.tag != "" {
			modelLabel += "（" + m.tag + "）"
		}
		modelDesc = m.desc
	}
	formatNames := []string{"WAV（无损）", "FLAC（无损）", "MP3（320k）"}
	bitNames := map[string]string{"pcm16": "PCM_16", "pcm24": "PCM_24", "pcm32": "PCM_32", "float": "Float"}
	overlapLabel := "Default"
	if a.vocalOverlap >= 0 {
		overlapLabel = strconv.FormatFloat(a.vocalOverlap, 'f', -1, 64)
	}
	presetLabel := "选择已保存的预设"
	if a.vocalPresetName != "" {
		presetLabel = "预设：" + a.vocalPresetName
	}
	return []vocalRow{
		{kind: "section", label: "输入", h: 22},
		{kind: "button", id: "addAudio", label: "添加音频/视频文件…", h: 40, enabled: !busy},
		{kind: "hint", label: hint, h: 22},
		{kind: "divider", h: 15},
		{kind: "section", label: "模型", h: 22},
		{kind: "button", id: "vocalModel", label: modelLabel, h: 40, enabled: !busy},
		{kind: "desc", label: modelDesc, h: 38},
		{kind: "section", label: "输出", h: 22},
		{kind: "outdir", h: 58},
		{kind: "button", id: "vocalFormat", label: "输出格式：" + formatNames[a.vocalFormat], h: 40, enabled: !busy},
		{kind: "button", id: "vocalBitDepth", label: "WAV 位深：" + bitNames[a.vocalBitDepth], h: 40, enabled: !busy && a.vocalFormat == 0},
		{kind: "toggle", id: "vocalNormalize", label: "输出标准化（防爆音）", h: 28, enabled: !busy, checked: a.vocalNormalize},
		{kind: "toggle", id: "vocalGPU", label: "GPU 加速（DirectML）", h: 28, enabled: !busy, checked: a.vocalUseGPU},
		{kind: "toggle", id: "vocalOnlyInst", label: "Instrumental Only（只要伴奏）", h: 28, enabled: !busy, checked: a.vocalOnly == "instrumental"},
		{kind: "toggle", id: "vocalOnlyVoc", label: "Vocals Only（只要人声）", h: 28, enabled: !busy, checked: a.vocalOnly == "vocals"},
		{kind: "toggle", id: "vocalSample30", label: "Sample Mode（只分离前 30 秒）", h: 34, enabled: !busy, checked: a.vocalSample30},
		{kind: "divider", h: 15},
		{kind: "section", label: "高级", h: 22},
		{kind: "button", id: "vocalSegment", label: fmt.Sprintf("分段大小：%d", a.vocalSegment), h: 40, enabled: !busy},
		{kind: "button", id: "vocalOverlap", label: "重叠 Overlap：" + overlapLabel, h: 40, enabled: !busy},
		{kind: "divider", h: 15},
		{kind: "section", label: "设置预设", h: 22},
		{kind: "button", id: "vocalPreset", label: presetLabel, h: 40, enabled: !busy},
		{kind: "presetname", h: 38},
		{kind: "button", id: "vocalPresetDelete", label: "删除当前预设", h: 36, enabled: !busy && a.vocalPresetName != ""},
		{kind: "toggle", id: "toggleRemember", label: "记住上次参数", h: 28, enabled: !busy, checked: a.remember},
	}
}

func vocalRowsHeight(rows []vocalRow) int {
	h := 0
	for _, r := range rows {
		h += r.h
	}
	return h
}

// layoutVocal 参数栏可滚动（选项多），开始按钮/状态/日志固定在底部；
// 进度条在右侧列表下方。
func (a *App) layoutVocal(l layout, px, pw, cx, cw, contentH int) layout {
	busy := a.separating
	hasItems := len(a.vocalItems) > 0
	hasSel := len(a.vocalSelected) > 0
	hasDone := false
	for _, it := range a.vocalItems {
		if it.state == stDone {
			hasDone = true
		}
	}
	logH := contentH * 18 / 100
	if logH < 70 {
		logH = 70
	}
	if logH > 120 {
		logH = 120
	}
	bottomH := 48 + 8 + 28 + 8 + logH + 12
	viewTop := 12
	viewH := contentH - bottomH - viewTop
	if viewH < 120 {
		viewH = 120
	}
	l.paramViewH = viewH
	rows := a.vocalRows()
	maxScroll := vocalRowsHeight(rows) - viewH
	if maxScroll < 0 {
		maxScroll = 0
	}
	if a.vocalParamScroll > maxScroll {
		a.vocalParamScroll = maxScroll
	}
	if a.vocalParamScroll < 0 {
		a.vocalParamScroll = 0
	}
	y := viewTop - a.vocalParamScroll
	for _, row := range rows {
		ry := y
		y += row.h
		if ry+row.h <= viewTop || ry >= viewTop+viewH {
			continue // 完全滚出才不生成；部分在边缘的行照常生成，
			// 绘制裁剪到视口 + 64px 渐变遮住，不凭空消失
		}
		switch row.kind {
		case "button":
			l.buttons = append(l.buttons, button{row.id, rect(px, ry, pw, row.h-6), row.label, btnNormal, row.enabled, false})
		case "toggle":
			l.buttons = append(l.buttons, button{row.id, rect(px, ry, pw, 24), row.label, btnToggle, row.enabled, row.checked})
		case "outdir":
			l.outDirRect = rect(px, ry+20, pw-72, 32)
			l.buttons = append(l.buttons, button{"browseVocal", rect(px+pw-64, ry+20, 64, 32), "浏览…", btnNormal, !busy, false})
		case "presetname":
			l.presetNameRect = rect(px, ry, pw-92, 32)
			l.buttons = append(l.buttons, button{"vocalPresetSave", rect(px+pw-84, ry, 84, 32), "保存预设", btnNormal, !busy, false})
		}
	}
	by := contentH - bottomH + 12
	if busy {
		l.buttons = append(l.buttons, button{"cancelVocal", rect(px, by, pw, 48), "取消分离", btnAccent, true, false})
	} else {
		l.buttons = append(l.buttons, button{"runVocal", rect(px, by, pw, 48), "开始分离", btnAccent, hasItems, false})
	}
	by += 48 + 8
	l.statusRect = rect(px, by, pw, 28)
	by += 28 + 8
	l.logRect = rect(px, by, pw, contentH-12-by)

	tools := []struct {
		id, label string
		width     int
		enabled   bool
	}{
		{"tbVocalAdd", "添加文件", 76, !busy},
		{"tbVocalRemove", "删除选中", 76, hasSel && !busy},
		{"tbVocalClear", "清空", 52, hasItems && !busy},
		{"tbVocalClearDone", "清除已完成", 88, hasDone && !busy},
	}
	total := 0
	for _, t := range tools {
		total += t.width + 8
	}
	tx := cx + cw - total + 8
	for _, t := range tools {
		l.buttons = append(l.buttons, button{t.id, rect(tx, 12, t.width, 28), t.label, btnCompact, t.enabled, false})
		tx += t.width + 8
	}
	l.listRect = rect(cx, 52, cw, contentH-52-12-progAreaH)
	l.progRect = rect(cx, contentH-12-progAreaH+8, cw, progAreaH-8)
	return l
}

// paintVocalParam 与 layoutVocal 共用行规格绘制标签。
func (a *App) paintVocalParam(c *walk.Canvas, l layout, ix, iw int) {
	rows := a.vocalRows()
	viewTop, viewH := 12, l.paramViewH
	// 标签裁剪到参数视口：部分滚出的行被渐变遮住再消失，
	// 不画到下方固定开始按钮区（与共享/设置同款长纸条渐变）
	restore := clipTo(c, rect(navW, viewTop, paramW, viewH))
	y := viewTop - a.vocalParamScroll
	for _, row := range rows {
		ry := y
		y += row.h
		if ry+row.h <= viewTop || ry >= viewTop+viewH {
			continue
		}
		switch row.kind {
		case "section":
			drawText(c, row.label, fontSection, colSub, rect(ix, ry, iw, 16), fmtLeft)
		case "hint":
			a.drawTextMarquee(c, "vocalHint", row.label, fontHint, colHint, colPanel,
				rect(ix, ry, iw, 16), false)
		case "desc":
			drawText(c, row.label, fontHint, colHint, rect(ix, ry, iw, 34), fmtWrap)
		case "divider":
			fillRect(c, colDivider, rect(ix, ry+6, iw, 1))
		case "outdir":
			drawText(c, "输出目录（可粘贴或打字输入）", fontHint, colHint, rect(ix, ry, iw, 16), fmtLeft)
		}
	}
	restore()
	// 参数栏滚动条
	total := vocalRowsHeight(rows)
	if total > viewH && viewH > 0 {
		thumbH := viewH * viewH / total
		if thumbH < 30 {
			thumbH = 30
		}
		maxScroll := total - viewH
		thumbY := viewTop + (viewH-thumbH)*a.vocalParamScroll/maxScroll
		roundRect(c, colBorder, colBorder, rect(ix+iw+5, thumbY, 4, thumbH), 2)
	}
}

func (a *App) clampVocalScroll() {
	max := len(a.vocalItems)*(rowH+rowGap) - a.listRect.Height
	if max < 0 {
		max = 0
	}
	if a.vocalScroll > max {
		a.vocalScroll = max
	}
	if a.vocalScroll < 0 {
		a.vocalScroll = 0
	}
}

func (a *App) paintVocalList(c *walk.Canvas, l layout) {
	lr := l.listRect
	if len(a.vocalItems) == 0 {
		cx, cy := lr.X+lr.Width/2, lr.Y+lr.Height/2
		aaEllipse(c, colAccentTint, colAccentTint, rect(cx-34, cy-70, 68, 68))
		drawText(c, "♪", fontEmpty, colAccent, rect(cx-34, cy-70, 68, 68), fmtCenter)
		drawText(c, "拖入音频 / 视频文件", fontEmpty, colText, rect(lr.X, cy+10, lr.Width, 24), fmtCenter)
		drawText(c, "MP3 / FLAC / WAV / M4A / OGG / MP4 等，本地 AI 分离人声与伴奏", fontDesc, colHint, rect(lr.X, cy+38, lr.Width, 36), fmtWrapC)
		return
	}
	for i, it := range a.vocalItems {
		ry := lr.Y + i*(rowH+rowGap) - a.vocalScroll
		if ry+rowH < lr.Y || ry > lr.Y+lr.Height {
			continue
		}
		r := rect(lr.X, ry, lr.Width, rowH)
		rowBg := colBg
		if a.vocalSelected[i] {
			rowBg = colAccentTint
			roundRect(c, colAccentTint, colAccent, r, 6)
		} else if a.hoverRow == i {
			rowBg = colHover
			roundRect(c, colHover, colHover, r, 6)
		}
		thumb := rect(r.X+9, r.Y+9, 40, 40)
		if it.cover != nil {
			c.DrawImageStretched(it.cover, thumb)
		} else {
			roundRect(c, colAccentTint, colAccentTint, thumb, 4)
			drawText(c, "♪", fontBody, colAccent, thumb, fmtCenter)
		}
		tx := r.X + 61
		tw := r.Width - 61 - 92
		a.drawTextMarquee(c, fmt.Sprintf("row:%d:%d:t", pageVocal, i), it.title,
			fontBody, colText, rowBg, rect(tx, r.Y+8, tw, 20), false)
		a.drawTextMarquee(c, fmt.Sprintf("row:%d:%d:s", pageVocal, i), it.sub,
			fontRowSub, colHint, rowBg, rect(tx, r.Y+31, tw, 16), false)
		var st string
		var stCol walk.Color
		switch it.state {
		case stPending:
			st, stCol = "待分离", colHint
		case stConverting:
			if it.progress >= 0 {
				st = fmt.Sprintf("分离中 %d%%", int(it.progress*100))
			} else {
				st = "分离中…"
			}
			stCol = colWarn
		case stDone:
			st, stCol = "已完成", colSuccess
		case stFailed:
			st, stCol = "失败", colDanger
		case stCancelled:
			st, stCol = "已取消", colHint
		}
		drawText(c, st, fontHint, stCol, rect(r.X+r.Width-84, r.Y, 72, rowH),
			walk.TextSingleLine|walk.TextVCenter|walk.TextRight)
		// 队列每项不再画小进度条，全软件只留下方统一大进度条
	}
	contentH := len(a.vocalItems)*(rowH+rowGap) - rowGap
	if contentH > lr.Height {
		thumbH := lr.Height * lr.Height / contentH
		if thumbH < 30 {
			thumbH = 30
		}
		maxScroll := contentH - lr.Height
		thumbY := lr.Y + (lr.Height-thumbH)*a.vocalScroll/maxScroll
		roundRect(c, colBorder, colBorder, rect(lr.X+lr.Width-4, thumbY, 4, thumbH), 2)
	}
}

// ---------- 列表操作 ----------

func (a *App) addVocalPaths(paths []string) {
	var files []string
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		if info.IsDir() {
			filepath.Walk(p, func(q string, fi os.FileInfo, err error) error {
				if err == nil && !fi.IsDir() && (vocal.IsAudio(q) || compress.IsVideo(q)) {
					files = append(files, q)
				}
				return nil
			})
		} else if vocal.IsAudio(p) || compress.IsVideo(p) {
			files = append(files, p)
		}
	}
	added := 0
	for _, p := range files {
		dup := false
		for _, it := range a.vocalItems {
			if strings.EqualFold(filepath.Clean(it.path), filepath.Clean(p)) {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		it := &VocalItem{path: p, state: stPending, progress: -1}
		it.title = strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
		ext := strings.ToUpper(strings.TrimPrefix(filepath.Ext(p), "."))
		if info, err := os.Stat(p); err == nil {
			it.sub = fmt.Sprintf("%s · %.1f MB", ext, float64(info.Size())/1048576)
		} else {
			it.sub = ext
		}
		a.vocalItems = append(a.vocalItems, it)
		added++
		go a.extractVocalCover(it)
	}
	if added > 0 {
		a.vocalLogf("已添加 %d 个（共 %d 个）", added, len(a.vocalItems))
		a.statusBar = fmt.Sprintf("已添加 %d 个文件", added)
	} else if len(paths) > 0 {
		a.statusBar = "没有可添加的文件（支持 MP3/FLAC/WAV/M4A/OGG/MP4 等）"
		a.showToast(a.statusBar)
	}
	a.invalidate()
}

// extractVocalCover 用打包 FFmpeg 抽内嵌专辑封面（mp3/flac/m4a 的 attached
// pic）或视频首帧做列表缩略图；没有封面则保持音符兜底。后台执行不阻塞 UI。
func (a *App) extractVocalCover(it *VocalItem) {
	ffmpeg := filepath.Join(exeDir(), "engines", "ffmpeg.exe")
	if _, err := os.Stat(ffmpeg); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	tmp := filepath.Join(os.TempDir(), fmt.Sprintf("ncm-cover-%d.jpg", time.Now().UnixNano()))
	defer os.Remove(tmp)
	// -map 0:v:0 选封面图/视频流；音频无封面时 ffmpeg 报错，静默兜底。
	cmd := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-y", "-i", it.path,
		"-map", "0:v:0", "-frames:v", "1", "-vf", "scale=160:-2", tmp)
	hideWindowCmd(cmd) // 封面抽取不弹黑色控制台
	if err := cmd.Run(); err != nil {
		return
	}
	data, err := os.ReadFile(tmp)
	if err != nil {
		return
	}
	cover := makeThumb(data)
	if cover == nil {
		return
	}
	a.mw.Synchronize(func() {
		it.cover = cover
		a.invalidate()
	})
}

func (a *App) removeVocalItems(pred func(i int, it *VocalItem) bool) {
	kept := a.vocalItems[:0]
	for i, it := range a.vocalItems {
		if pred(i, it) {
			if it.cover != nil {
				it.cover.Dispose()
			}
		} else {
			kept = append(kept, it)
		}
	}
	a.vocalItems = kept
	a.vocalSelected = map[int]bool{}
	a.clampVocalScroll()
	a.invalidate()
}

func (a *App) doVocalAction(id string) bool {
	switch id {
	case "addAudio", "tbVocalAdd":
		dlg := new(walk.FileDialog)
		dlg.Title = "选择音频/视频文件"
		dlg.Filter = "音频/视频 (*.mp3;*.flac;*.wav;*.m4a;*.ogg;*.mp4;*.mkv;*.mov;*.webm)|*.mp3;*.flac;*.wav;*.m4a;*.ogg;*.mp4;*.mkv;*.mov;*.webm|全部文件 (*.*)|*.*"
		if ok, _ := dlg.ShowOpenMultiple(a.mw); ok {
			a.addVocalPaths(dlg.FilePaths)
		}
	case "browseVocal":
		dlg := new(walk.FileDialog)
		dlg.Title = "选择输出目录"
		if ok, _ := dlg.ShowBrowseFolder(a.mw); ok {
			a.vocalOutDir = dlg.FilePath
			if a.vocalOutDirEdit != nil {
				a.vocalOutDirEdit.SetText(a.vocalOutDir)
			}
			a.saveSettings()
			a.vocalLogf("输出目录：%s", a.vocalOutDir)
		}
	case "vocalFormat", "vocalModel", "vocalSegment", "vocalOverlap",
		"vocalBitDepth", "vocalPreset":
		return true // 选择型走下拉（doAction 拦截），不轮换
	case "vocalNormalize":
		a.vocalNormalize = !a.vocalNormalize
		a.saveSettings()
	case "vocalGPU":
		a.vocalUseGPU = !a.vocalUseGPU
		if a.vocalUseGPU {
			if a.deviceMode == 2 {
				a.deviceMode = 0
			}
		} else {
			a.deviceMode = 2
		}
		a.saveSettings()
	case "vocalOnlyInst":
		if a.vocalOnly == "instrumental" {
			a.vocalOnly = "both"
		} else {
			a.vocalOnly = "instrumental"
		}
		a.saveSettings()
	case "vocalOnlyVoc":
		if a.vocalOnly == "vocals" {
			a.vocalOnly = "both"
		} else {
			a.vocalOnly = "vocals"
		}
		a.saveSettings()
	case "vocalSample30":
		a.vocalSample30 = !a.vocalSample30
		a.saveSettings()
	case "vocalPresetSave":
		a.saveVocalPreset()
	case "vocalPresetDelete":
		a.deleteVocalPreset()
	case "tbVocalRemove":
		a.removeVocalItems(func(i int, _ *VocalItem) bool { return a.vocalSelected[i] })
		if len(a.vocalItems) == 0 {
			a.resetProgress(pageVocal)
		}
		a.statusBar = "已从列表移除选中项（不删除原文件）"
	case "tbVocalClear":
		a.removeVocalItems(func(int, *VocalItem) bool { return true })
		a.resetProgress(pageVocal)
		a.statusBar = "列表已清空（不删除原文件）"
	case "tbVocalClearDone":
		a.removeVocalItems(func(_ int, it *VocalItem) bool { return it.state == stDone })
		a.resetProgress(pageVocal)
		a.statusBar = "已清除完成项"
	case "runVocal":
		a.startSeparate()
	case "cancelVocal":
		if a.vocalCancel != nil {
			a.vocalCancel()
			a.vocalStatus = "正在取消…"
			a.statusBar = a.vocalStatus
		}
	default:
		return false
	}
	return true
}

// ---------- 分离执行 ----------

// engineCmd 构造引擎子进程：隐藏窗口；流畅优先时降低进程优先级。
func (a *App) engineCmd(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	hideWindowCmd(cmd) // python 引擎不弹黑色控制台
	if a.smoothPriority {
		cmd.SysProcAttr.CreationFlags |= 0x00004000 // BELOW_NORMAL_PRIORITY_CLASS
	}
	return cmd
}

func defaultCacheDir() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "NCMConverter", "cache")
}

func (a *App) startSeparate() {
	if a.separating {
		return
	}
	var todo []*VocalItem
	for _, it := range a.vocalItems {
		if it.state == stPending || it.state == stFailed || it.state == stCancelled {
			todo = append(todo, it)
		}
	}
	if len(todo) == 0 {
		a.vocalStatus = "全部已分离完成"
		a.statusBar = a.vocalStatus
		a.showToast("全部已分离完成")
		a.invalidate()
		return
	}
	a.refreshVocalModels()
	ep, missing := locateEngines()
	if a.vocalModelPath != "" {
		ep.model = a.vocalModelPath
	}
	if len(missing) > 0 {
		showDarkMsgBox(a.mw, "人声分离引擎不完整",
			"缺少以下文件，无法开始分离：\n\n"+strings.Join(missing, "\n")+
				"\n\n引擎与模型应放在程序（exe）同目录的 engines 与 models 文件夹里，"+
				"请确认解压完整、不要只把 exe 单独拷走，也不要改文件夹名。",
			walk.MsgBoxIconWarning)
		a.vocalStatus = "引擎/模型缺失，已取消"
		a.statusBar = a.vocalStatus
		a.invalidate()
		return
	}
	if _, ok := a.resolveOutDir(pageVocal); !ok {
		a.vocalStatus = "已取消：请先确认输出目录"
		a.statusBar = a.vocalStatus
		a.invalidate()
		return
	}
	if err := os.MkdirAll(a.cacheDir, 0755); err != nil {
		showDarkMsgBox(a.mw, "临时缓存目录不可用",
			"无法创建缓存目录：\n"+a.cacheDir+"\n\n"+err.Error()+"\n\n可在左下角「设置」里修改缓存目录。",
			walk.MsgBoxIconError)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.vocalCancel = cancel
	a.separating = true
	a.vocalProgState = progRunning
	a.vocalProgress = 0
	a.beginProgress(pageVocal)
	a.vocalStatus = fmt.Sprintf("正在分离 0 / %d…", len(todo))
	a.vocalLogf("开始分离 %d 首 → %s（设备：%s）", len(todo), a.vocalOutDir, vocal.DeviceLabel(a.deviceMode))
	a.invalidate()

	outDir := a.vocalOutDir
	opts := a.vocalOptions()
	go func() {
		okCount, failCount, cancelled := 0, 0, false
		for i, it := range todo {
			if ctx.Err() != nil {
				cancelled = true
				a.mw.Synchronize(func() { it.state = stCancelled })
				continue
			}
			// 长时间处理自动休息降温（设置开启时）
			if err := a.cooldownWait(ctx); err != nil {
				cancelled = true
				a.mw.Synchronize(func() { it.state = stCancelled })
				continue
			}
			a.mw.Synchronize(func() {
				it.state = stConverting
				it.progress = -1
				a.vocalStatus = fmt.Sprintf("正在分离 %d / %d：%s", i+1, len(todo), it.title)
				a.invalidate()
			})
			start := time.Now()
			err := a.separateOne(ctx, ep, it, outDir, opts, i, len(todo))
			elapsed := time.Since(start)
			a.mw.Synchronize(func() {
				it.elapsed = elapsed
				switch {
				case ctx.Err() != nil:
					it.state = stCancelled
					cancelled = true
					a.vocalLogf("已取消：%s", it.title)
				case err != nil:
					it.state = stFailed
					it.errMsg = err.Error()
					it.sub = err.Error()
					failCount++
					a.vocalLogf("失败：%s（%s）", it.title, err.Error())
				default:
					it.state = stDone
					okCount++
					a.noteSuccess()
					a.vocalLogf("完成：%s（耗时 %s）", it.title, elapsed.Round(time.Second))
				}
				a.vocalProgress = float64(i+1) / float64(len(todo))
				a.invalidate()
			})
		}
		a.mw.Synchronize(func() {
			a.separating = false
			a.vocalCancel = nil
			a.processSince = time.Time{}
			switch {
			case cancelled && okCount == 0:
				a.vocalProgState = progCancelled
			case failCount > 0 && okCount == 0:
				a.vocalProgState = progFailed
				a.vocalProgress = 0
			case cancelled:
				a.vocalProgState = progCancelled
			default:
				a.vocalProgState = progDone
			}
			if a.removeDone {
				a.removeVocalItems(func(_ int, it *VocalItem) bool { return it.state == stDone })
			}
			if cancelled {
				a.vocalStatus = fmt.Sprintf("已取消：成功 %d 首，失败 %d 首", okCount, failCount)
			} else {
				a.vocalStatus = fmt.Sprintf("全部完成：成功 %d 首，失败 %d 首", okCount, failCount)
			}
			a.statusBar = a.vocalStatus
			a.vocalLogf("%s", a.vocalStatus)
			a.invalidate()
			a.maybeShowDonate()
		})
	}()
}

// cooldownWait 连续处理达到设定分钟数时休息降温（可取消，状态栏倒计时）。
func (a *App) cooldownWait(ctx context.Context) error {
	if a.cooldownWorkMin <= 0 {
		return nil
	}
	now := time.Now()
	if a.processSince.IsZero() {
		a.processSince = now
		return nil
	}
	if now.Sub(a.processSince) < time.Duration(a.cooldownWorkMin)*time.Minute {
		return nil
	}
	rest := time.Duration(a.cooldownRestMin) * time.Minute
	if rest <= 0 {
		rest = time.Minute
	}
	a.mw.Synchronize(func() {
		a.vocalLogf("连续处理已满 %d 分钟，休息降温 %d 分钟…", a.cooldownWorkMin, a.cooldownRestMin)
		a.invalidate()
	})
	deadline := now.Add(rest)
	for {
		remain := time.Until(deadline)
		if remain <= 0 {
			break
		}
		a.mw.Synchronize(func() {
			a.vocalStatus = fmt.Sprintf("休息降温中，还剩 %s（点「取消分离」可中止）", remain.Round(time.Second))
			a.invalidate()
		})
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	a.processSince = time.Now()
	return nil
}

// vocalOptions 组装接口契约 vocal.Options（Overlap 内部 -1=Default → 契约 0）。
func (a *App) vocalOptions() vocal.Options {
	format := []string{"wav", "flac", "mp3"}[a.vocalFormat]
	overlap := a.vocalOverlap
	if overlap < 0 {
		overlap = 0
	}
	return vocal.Options{
		ModelPath: a.vocalModelPath, Segment: a.vocalSegment,
		Overlap: overlap, UseGPU: a.vocalUseGPU, Only: a.vocalOnly,
		Sample30: a.vocalSample30, Format: format,
		WavBitDepth: a.vocalBitDepth, Normalize: a.vocalNormalize,
	}
}

// separateOne 单首分离：按契约 vocal.SeparatorArgs 调引擎脚本，
// 脚本负责抽音频（支持 mp4 等视频）、推理、编码与标准化；
// 本页只管输出命名、进度/日志行转发与结果记账。
func (a *App) separateOne(ctx context.Context, ep enginePaths, it *VocalItem, outDir string, opts vocal.Options, idx, total int) error {
	if err := opts.Validate(); err != nil {
		return err
	}
	vocName, instName := vocal.StemNames(it.path, opts.Format)
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
	vocPath := vocal.UniquePath(filepath.Join(outDir, vocName), exists)
	instPath := vocal.UniquePath(filepath.Join(outDir, instName), exists)
	args := vocal.SeparatorArgs(opts, ep.script, it.path, vocPath, instPath, ep.ffmpeg)
	cmd := a.engineCmd(ctx, ep.python, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("引擎启动失败：%w", err)
	}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "PROGRESS "):
			f := strings.Fields(line)
			if len(f) == 3 {
				done, _ := strconv.Atoi(f[1])
				all, _ := strconv.Atoi(f[2])
				if all > 0 {
					frac := float64(done) / float64(all)
					a.mw.Synchronize(func() {
						it.progress = frac
						a.vocalProgress = (float64(idx) + frac) / float64(total)
						a.invalidate()
					})
				}
			}
		case strings.HasPrefix(line, "DEVICE "), strings.HasPrefix(line, "FALLBACK "),
			strings.HasPrefix(line, "PEAK "), strings.HasPrefix(line, "ERROR "):
			msg := line
			a.mw.Synchronize(func() {
				a.vocalLogf("%s", msg)
				a.invalidate()
			})
		}
	}
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		msg := lastLine(stderr.String())
		if msg == "未知错误" {
			msg = err.Error()
		}
		return fmt.Errorf("分离引擎失败：%s", msg)
	}
	// 校验期望的输出轨确实生成
	var outs []string
	if opts.WantsVocals() {
		outs = append(outs, vocPath)
	}
	if opts.WantsInstrumental() {
		outs = append(outs, instPath)
	}
	for _, out := range outs {
		if info, err := os.Stat(out); err != nil || info.Size() == 0 {
			return fmt.Errorf("分离未生成输出文件：%s", filepath.Base(out))
		}
	}
	a.mw.Synchronize(func() {
		it.outPath = outs[0]
		it.progress = 1
		what := "人声+伴奏已生成"
		if opts.Only == "vocals" {
			what = "人声已生成"
		} else if opts.Only == "instrumental" {
			what = "伴奏已生成"
		}
		it.sub = it.sub + " · " + what
	})
	return nil
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if t := strings.TrimSpace(lines[i]); t != "" {
			if len([]rune(t)) > 120 {
				return string([]rune(t)[:120]) + "…"
			}
			return t
		}
	}
	return "未知错误"
}
