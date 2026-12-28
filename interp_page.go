package main

// 视频补帧页：RIFE 引擎按需下载（engines/rife/），参数栏含
// 「一键去除重复帧」卡；右侧预览+队列复用视频压缩布局。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/lxn/walk"

	"ncmconverter/compress"
	"ncmconverter/interp"
	"ncmconverter/vocal"
)

func (a *App) interpLogf(format string, args ...interface{}) {
	line := time.Now().Format("15:04:05") + "  " + fmt.Sprintf(format, args...)
	appendRunLog("视频补帧", line)
	a.interpLogLines = append(a.interpLogLines, line)
	if len(a.interpLogLines) > 200 {
		a.interpLogLines = a.interpLogLines[len(a.interpLogLines)-200:]
	}
}

var interpTargetFPS = []float64{30, 60, 120, 0} // 0=指定
var interpTargetLabels = []string{"30", "60", "120", "指定"}
var interpDedupModes = []string{"智能检测", "动漫模式"}

const interpParamContentH = 780

// interpCardRect 去重卡矩形（布局与绘制共用，含滚动偏移）。
func (a *App) interpCardRect(px, pw int) walk.Rectangle {
	// 与 layoutInterp 的 y 累加保持一致
	y := 14 - a.interpParamScroll
	y += 16 + 4 + 14 + 4 + 30 + 4 + 16 + 10 // 标题/模型标签/下拉/描述
	y += 14 + 4 + 32 + 6 + 18 + 10          // 帧率标签/分段/预估行
	y += 24 + 12                            // 转场开关
	return rect(px, y, pw, 132)
}

func (a *App) layoutInterp(l layout, px, pw, cx, cw, contentH int) layout {
	busy := a.interping
	a.interpParamScroll = clampScrollVal(a.interpParamScroll,
		max(0, interpParamContentH-contentH))
	hasItems := len(a.interpItems) > 0
	hasSel := len(a.interpSelected) > 0
	hasDone := false
	for _, it := range a.interpItems {
		if it.state == stDone {
			hasDone = true
		}
	}
	y := 14 - a.interpParamScroll
	y += 16 + 4 // 「视频补帧」标题
	y += 14 + 4 // 「补帧模型」标签
	l.buttons = append(l.buttons, button{"interpModel", rect(px, y, pw, 30),
		interp.ModelByID(a.interpModelID).Label, btnNormal, !busy, false})
	y += 30 + 4 + descTextH(interp.ModelByID(a.interpModelID).Desc, pw) + 10 // 下拉 + 描述（换行绑定）
	y += 14 + 4                                                              // 「目标帧率」标签
	segW := (pw - 24) / 4
	for i, label := range interpTargetLabels {
		l.buttons = append(l.buttons, button{
			fmt.Sprintf("interpFPS%d", i),
			rect(px+i*(segW+8), y, segW, 32), label, btnNormal,
			!busy, a.interpTarget == i})
	}
	y += 32 + 6
	// 预估行 / 指定帧率输入框（同高切换，布局不跳）
	if a.interpTarget == 3 {
		l.interpFPSRect = rect(px, y, 110, 24)
	}
	y += 18 + 10
	l.buttons = append(l.buttons, button{"interpScene", rect(px, y, pw, 24),
		"转场识别（镜头切换处不插帧，防鬼影）", btnToggle, !busy, a.interpScene})
	y += 24 + 12
	// 去重卡：一键去除重复帧
	card := a.interpCardRect(px, pw)
	innerX, innerW := card.X+12, card.Width-24
	btnY := card.Y + 132 - 12 - 32
	half := (innerW - 8) / 2
	l.buttons = append(l.buttons, button{"interpDedupMode", rect(innerX, btnY, half, 32),
		interpDedupModes[a.interpDedupMode], btnNormal, !busy, false})
	toggleLabel := "先去重再补帧"
	if a.interpDedup {
		toggleLabel += " ✓"
	}
	l.buttons = append(l.buttons, button{"interpDedupToggle",
		rect(innerX+half+8, btnY, innerW-half-8, 32), toggleLabel,
		btnNormal, !busy, a.interpDedup})
	y += 132 + 10
	l.buttons = append(l.buttons, button{"interpDedupOnly", rect(px, y, pw, 34),
		"单独去重导出（内容帧率，时长不变）", btnNormal, hasItems && !busy, false})
	y += 34 + 10
	y += 14 + 4 // 输出目录标签
	l.outDirRect = rect(px, y, pw-72, 32)
	l.buttons = append(l.buttons, button{"browseInterp", rect(px+pw-64, y, 64, 32),
		"浏览…", btnNormal, !busy, false})
	y += 32 + 10
	if busy {
		l.buttons = append(l.buttons, button{"cancelInterp", rect(px, y, pw, 44),
			"取消补帧", btnAccent, true, false})
	} else {
		l.buttons = append(l.buttons, button{"runInterp", rect(px, y, pw, 44),
			"开始补帧", btnAccent, hasItems, false})
	}
	y += 44 + 8
	l.statusRect = rect(px, y, pw, 28)
	y += 28 + 8
	logH := interpParamContentH - 12 - (y + a.interpParamScroll)
	if logH < 36 {
		logH = 36
	}
	l.logRect = rect(px, y, pw, logH)
	// 完全滚出的按钮/输入框不生成；部分在边缘的保留，绘制裁剪
	// 到视口 + 64px 渐变遮住再消失，不凭空闪现/消失
	kept := l.buttons[:0]
	for _, btn := range l.buttons {
		if btn.rect.X >= px && btn.rect.X < px+pw &&
			(btn.rect.Y+btn.rect.Height <= 0 || btn.rect.Y >= contentH) {
			continue
		}
		kept = append(kept, btn)
	}
	l.buttons = kept
	if l.outDirRect.Y+32 <= 0 || l.outDirRect.Y >= contentH {
		l.outDirRect = walk.Rectangle{}
	}
	if l.interpFPSRect.Y+24 <= 0 || l.interpFPSRect.Y >= contentH {
		l.interpFPSRect = walk.Rectangle{}
	}
	if l.logRect.Y < 0 || l.logRect.Y >= contentH {
		l.logRect.Height = 0
	} else if l.logRect.Y+l.logRect.Height > contentH {
		l.logRect.Height = contentH - l.logRect.Y
	}
	if l.statusRect.Y < 0 || l.statusRect.Y >= contentH {
		l.statusRect.Height = 0
	}

	tools := []struct {
		id, label string
		width     int
		enabled   bool
	}{
		{"tbInterpAdd", "添加文件", 76, !busy},
		{"tbInterpRemove", "删除选中", 76, hasSel && !busy},
		{"tbInterpClear", "清空", 52, hasItems && !busy},
		{"tbInterpClearDone", "清除已完成", 88, hasDone && !busy},
	}
	total := 0
	for _, t := range tools {
		total += t.width + 8
	}
	tx := cx + cw - total + 8
	for _, t := range tools {
		l.buttons = append(l.buttons, button{t.id, rect(tx, 12, t.width, 28),
			t.label, btnCompact, t.enabled, false})
		tx += t.width + 8
	}
	l.previewRect = rect(cx, 52, cw, 196)
	l.metaRect = rect(cx, 52+196+8, cw, 24)
	l.listRect = rect(cx, 52+196+8+24+8, cw, contentH-(52+196+8+24+8)-12-progAreaH)
	l.progRect = rect(cx, contentH-12-progAreaH+8, cw, progAreaH-8)
	return l
}

// interpTargetFPSValue 当前目标帧率（指定时读输入框）。
func (a *App) interpTargetFPSValue() float64 {
	if a.interpTarget >= 0 && a.interpTarget < 3 {
		return interpTargetFPS[a.interpTarget]
	}
	if a.interpFPSEdit != nil {
		if v, err := strconv.ParseFloat(strings.TrimSpace(a.interpFPSEdit.Text()), 64); err == nil && v > 0 {
			return v
		}
	}
	return float64(a.interpCustomFPS)
}

func (a *App) currentInterpItem() *CompressItem {
	for i, it := range a.interpItems {
		if a.interpSelected[i] {
			return it
		}
	}
	if len(a.interpItems) > 0 {
		return a.interpItems[0]
	}
	return nil
}

func (a *App) paintInterpParam(c *walk.Canvas, l layout, ix, iw int) {
	y := 14 - a.interpParamScroll
	drawText(c, "视频补帧", fontSection, colText, rect(ix, y, iw, 16), fmtLeft)
	y += 16 + 4
	drawText(c, "补帧模型", fontHint, colAccent, rect(ix, y, iw, 14), fmtLeft)
	y += 14 + 4 + 30 + 4
	drawDesc(c, interp.ModelByID(a.interpModelID).Desc, fontDesc, colHint,
		rect(ix, y, iw, descTextH(interp.ModelByID(a.interpModelID).Desc, iw)))
	y += descTextH(interp.ModelByID(a.interpModelID).Desc, iw) + 10
	drawText(c, "目标帧率", fontHint, colAccent, rect(ix, y, iw, 14), fmtLeft)
	y += 14 + 4 + 32 + 6
	if a.interpTarget == 3 {
		drawText(c, "fps（指定目标帧率）", fontDesc, colHint,
			rect(ix+118, y+2, iw-118, 18), fmtLeft)
	} else {
		it := a.currentInterpItem()
		est := interp.FormatEstimate(0, 0, 0)
		if it != nil && it.fps > 0 {
			target := a.interpTargetFPSValue()
			est = interp.FormatEstimate(it.fps, target,
				interp.EstimateSeconds(it.duration, it.fps, target, it.width, it.height))
		}
		drawDesc(c, est, fontDesc, colHint, rect(ix, y, iw, 32))
	}
	// 去重卡
	card := a.interpCardRect(ix, iw)
	roundRect(c, colPanel2, colBorder, card, 8)
	drawText(c, "一键去除重复帧", fontBody, colText,
		rect(card.X+12, card.Y+10, card.Width-24, 20), fmtLeft)
	drawText(c, "动画一拍二 / 一拍三的重复画面先删掉，再补帧不糊不抖；也可单独去重导出。",
		fontDesc, colHint, rect(card.X+12, card.Y+34, card.Width-24, 36), fmtWrap)
	// 输出目录标签
	for _, btn := range l.buttons {
		if btn.id == "browseInterp" {
			drawText(c, "输出目录（可粘贴或打字输入）", fontHint, colHint,
				rect(ix, btn.rect.Y-18, iw, 14), fmtLeft)
		}
	}
}

func (a *App) paintInterpCanvas(c *walk.Canvas, l layout) {
	pr, mr := l.previewRect, l.metaRect
	roundRect(c, colPanel, colDivider, pr, 6)
	it := a.currentInterpItem()
	if it == nil {
		cx, cy := pr.X+pr.Width/2, pr.Y+pr.Height/2
		drawText(c, "🎞", fontEmpty, colAccent, rect(cx-34, cy-40, 68, 40), fmtCenter)
		drawText(c, "拖入视频文件", fontEmpty, colText, rect(pr.X, cy+6, pr.Width, 24), fmtCenter)
		drawText(c, "MP4 / MKV / WebM / MOV 等，批量队列顺序补帧", fontDesc, colHint,
			rect(pr.X, cy+34, pr.Width, 36), fmtWrapC)
	} else {
		inner := rect(pr.X+8, pr.Y+8, pr.Width-16, pr.Height-36)
		fillRect(c, walk.RGB(0, 0, 0), inner)
		if it.cover != nil {
			sz := it.cover.Size()
			c.DrawImageStretched(it.cover, fitRect(inner, sz.Width, sz.Height))
		} else {
			drawText(c, "🎞", fontEmpty, colAccent, fitRect(inner, it.width, it.height), fmtCenter)
		}
		a.drawTextMarquee(c, "interpPreviewTitle", it.title, fontBody, colText, colPanel,
			rect(pr.X+12, pr.Y+pr.Height-24, pr.Width-24, 18), true)
	}
	meta := "Size —    Extension —    Duration —    Dimensions —    FPS —"
	if it != nil {
		meta = fmt.Sprintf("Size %.1f MB    Extension %s    Duration %s    Dimensions %d×%d    FPS %s → %s",
			float64(it.size)/1048576, strings.ToUpper(it.ext),
			formatDuration(it.duration), it.width, it.height, formatFPS(it.fps),
			formatFPS(a.interpTargetFPSValue()))
	}
	a.drawTextMarquee(c, "interpMeta", meta, fontHint, colSub, colBg, mr, false)
	restore := clipTo(c, l.listRect)
	a.withScrollFrac(c, "list", a.interpScroll, func() { a.paintInterpList(c, l) })
	restore()
}

func (a *App) clampInterpScroll() {
	maxv := len(a.interpItems)*(rowH+rowGap) - a.listRect.Height
	if maxv < 0 {
		maxv = 0
	}
	if a.interpScroll > maxv {
		a.interpScroll = maxv
	}
	if a.interpScroll < 0 {
		a.interpScroll = 0
	}
}

func (a *App) paintInterpList(c *walk.Canvas, l layout) {
	lr := l.listRect
	for i, it := range a.interpItems {
		ry := lr.Y + i*(rowH+rowGap) - a.interpScroll
		if ry+rowH < lr.Y || ry > lr.Y+lr.Height {
			continue
		}
		r := rect(lr.X, ry, lr.Width, rowH)
		rowBg := colBg
		if a.interpSelected[i] {
			rowBg = colAccentTint
			roundRect(c, colAccentTint, colAccent, r, 6)
		} else if a.hoverRow == i {
			rowBg = colHover
			roundRect(c, colHover, colHover, r, 6)
		}
		thumb := rect(r.X+9, r.Y+9, 40, 40)
		if it.cover != nil {
			fillRect(c, walk.RGB(0, 0, 0), thumb)
			sz := it.cover.Size()
			c.DrawImageStretched(it.cover, fitRect(thumb, sz.Width, sz.Height))
		} else {
			roundRect(c, colAccentTint, colAccentTint, thumb, 4)
			drawText(c, "🎞", fontBody, colAccent, thumb, fmtCenter)
		}
		tx := r.X + 61
		tw := r.Width - 61 - 92
		a.drawTextMarquee(c, fmt.Sprintf("row:%d:%d:t", pageInterp, i), it.title,
			fontBody, colText, rowBg, rect(tx, r.Y+8, tw, 20), false)
		a.drawTextMarquee(c, fmt.Sprintf("row:%d:%d:s", pageInterp, i), it.sub,
			fontRowSub, colHint, rowBg, rect(tx, r.Y+31, tw, 16), false)
		var st string
		var stCol walk.Color
		switch it.state {
		case stPending:
			st, stCol = "待补帧", colHint
		case stConverting:
			if it.progress >= 0 {
				st = fmt.Sprintf("补帧中 %d%%", int(it.progress*100))
			} else {
				st = "补帧中…"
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
	}
	contentH := len(a.interpItems)*(rowH+rowGap) - rowGap
	if contentH > lr.Height {
		thumbH := lr.Height * lr.Height / contentH
		if thumbH < 30 {
			thumbH = 30
		}
		maxScroll := contentH - lr.Height
		thumbY := lr.Y + (lr.Height-thumbH)*a.interpScroll/maxScroll
		roundRect(c, colBorder, colBorder, rect(lr.X+lr.Width-4, thumbY, 4, thumbH), 2)
	}
}

func (a *App) addInterpPaths(paths []string) {
	var files []string
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		if info.IsDir() {
			filepath.Walk(p, func(q string, fi os.FileInfo, err error) error {
				if err == nil && !fi.IsDir() && compress.IsVideo(q) {
					files = append(files, q)
				}
				return nil
			})
		} else if compress.IsVideo(p) {
			files = append(files, p)
		}
	}
	added := 0
	for _, p := range files {
		dup := false
		for _, it := range a.interpItems {
			if strings.EqualFold(filepath.Clean(it.path), filepath.Clean(p)) {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		it := &CompressItem{path: p, state: stPending, progress: -1,
			ext: strings.TrimPrefix(strings.ToLower(filepath.Ext(p)), ".")}
		it.title = filepath.Base(p)
		if info, err := os.Stat(p); err == nil {
			it.size = info.Size()
		}
		it.sub = fmt.Sprintf("%.1f MB", float64(it.size)/1048576)
		a.interpItems = append(a.interpItems, it)
		added++
		go a.probeInterpItem(it)
	}
	if added > 0 {
		a.interpLogf("已添加 %d 个视频（共 %d 个）", added, len(a.interpItems))
		a.statusBar = fmt.Sprintf("已添加 %d 个视频", added)
	} else if len(paths) > 0 {
		a.statusBar = "没有可添加的视频文件"
	}
	a.invalidate()
}

func (a *App) probeInterpItem(it *CompressItem) {
	ep, missing := locateEngines()
	if len(missing) > 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	probeCmd := exec.CommandContext(ctx, ep.ffprobe, "-v", "error",
		"-show_entries", "stream=codec_type,width,height,avg_frame_rate",
		"-show_entries", "format=duration", "-of", "json", it.path)
	hideWindowCmd(probeCmd)
	out, err := probeCmd.Output()
	if err == nil {
		var probe struct {
			Streams []struct {
				CodecType string `json:"codec_type"`
				Width     int    `json:"width"`
				Height    int    `json:"height"`
				AvgRate   string `json:"avg_frame_rate"`
			} `json:"streams"`
			Format struct {
				Duration string `json:"duration"`
			} `json:"format"`
		}
		if json.Unmarshal(out, &probe) == nil {
			for _, st := range probe.Streams {
				if st.CodecType == "video" {
					it.width, it.height = st.Width, st.Height
					if parts := strings.Split(st.AvgRate, "/"); len(parts) == 2 {
						num, _ := strconv.ParseFloat(parts[0], 64)
						den, _ := strconv.ParseFloat(parts[1], 64)
						if den > 0 {
							it.fps = num / den
						}
					}
					break
				}
			}
			it.duration, _ = strconv.ParseFloat(probe.Format.Duration, 64)
		}
	}
	tmp := filepath.Join(a.cacheDir, fmt.Sprintf("cover-%d.jpg", time.Now().UnixNano()))
	os.MkdirAll(a.cacheDir, 0755)
	seek := "1"
	if it.duration > 0 && it.duration < 2 {
		seek = "0"
	}
	var cover *walk.Bitmap
	coverCmd := exec.CommandContext(ctx, ep.ffmpeg, "-v", "error", "-y",
		"-ss", seek, "-i", it.path, "-frames:v", "1", "-vf", "scale=480:-2", tmp)
	hideWindowCmd(coverCmd)
	if err := coverCmd.Run(); err == nil {
		if data, err := os.ReadFile(tmp); err == nil {
			cover = makeAspectThumb(data)
		}
		os.Remove(tmp)
	}
	a.mw.Synchronize(func() {
		if cover != nil {
			it.cover = cover
		}
		if it.width > 0 && it.height > 0 {
			it.sub = fmt.Sprintf("%.1f MB · %d×%d · %s · %s FPS",
				float64(it.size)/1048576, it.width, it.height,
				formatDuration(it.duration), formatFPS(it.fps))
		}
		a.invalidate()
	})
}

func (a *App) removeInterpItems(pred func(i int, it *CompressItem) bool) {
	kept := a.interpItems[:0]
	for i, it := range a.interpItems {
		if pred(i, it) {
			if it.cover != nil {
				it.cover.Dispose()
			}
		} else {
			kept = append(kept, it)
		}
	}
	a.interpItems = kept
	a.interpSelected = map[int]bool{}
	a.clampInterpScroll()
	a.invalidate()
}

func (a *App) doInterpAction(id string) bool {
	switch id {
	case "interpModel", "interpDedupMode":
		return true // 选择型走下拉
	case "interpFPS0", "interpFPS1", "interpFPS2", "interpFPS3":
		a.interpTarget = int(id[len(id)-1] - '0')
	case "interpScene":
		a.interpScene = !a.interpScene
	case "interpDedupToggle":
		a.interpDedup = !a.interpDedup
	case "tbInterpAdd":
		dlg := new(walk.FileDialog)
		dlg.Title = "选择视频文件"
		dlg.Filter = "视频文件 (*.mp4;*.mkv;*.webm;*.mov;*.avi)|*.mp4;*.mkv;*.webm;*.mov;*.avi|全部文件 (*.*)|*.*"
		if ok, _ := dlg.ShowOpenMultiple(a.mw); ok {
			a.addInterpPaths(dlg.FilePaths)
		}
		return true
	case "browseInterp":
		dlg := new(walk.FileDialog)
		dlg.Title = "选择输出目录"
		if ok, _ := dlg.ShowBrowseFolder(a.mw); ok {
			a.interpOutDir = dlg.FilePath
			if a.interpOutDirEdit != nil {
				a.interpOutDirEdit.SetText(a.interpOutDir)
			}
			a.saveSettings()
			a.interpLogf("输出目录：%s", a.interpOutDir)
		}
		return true
	case "tbInterpRemove":
		a.removeInterpItems(func(i int, _ *CompressItem) bool { return a.interpSelected[i] })
		if len(a.interpItems) == 0 {
			a.resetProgress(pageInterp)
		}
		a.statusBar = "已从列表移除选中项（不删除原文件）"
		return true
	case "tbInterpClear":
		a.removeInterpItems(func(int, *CompressItem) bool { return true })
		a.resetProgress(pageInterp)
		a.statusBar = "列表已清空（不删除原文件）"
		return true
	case "tbInterpClearDone":
		a.removeInterpItems(func(_ int, it *CompressItem) bool { return it.state == stDone })
		a.resetProgress(pageInterp)
		a.statusBar = "已清除完成项"
		return true
	case "runInterp":
		a.startInterp(false)
		return true
	case "interpDedupOnly":
		a.startInterp(true)
		return true
	case "cancelInterp":
		if a.interpCancel != nil {
			a.interpCancel()
			a.interpStatus = "正在取消…"
			a.statusBar = a.interpStatus
		}
		return true
	default:
		return false
	}
	a.saveSettings()
	return true
}

// startInterp 开始补帧（dedupOnly=true 为单独去重导出，不下引擎）。
func (a *App) startInterp(dedupOnly bool) {
	if a.interping {
		return
	}
	var todo []*CompressItem
	for _, it := range a.interpItems {
		if it.state == stPending || it.state == stFailed || it.state == stCancelled {
			todo = append(todo, it)
		}
	}
	if len(todo) == 0 {
		a.interpStatus = "全部已处理完成"
		a.statusBar = a.interpStatus
		a.showToast(a.interpStatus)
		a.invalidate()
		return
	}
	ep, missing := locateEngines()
	// 补帧只需要 ffmpeg/ffprobe，缺 python/模型不拦
	var ffMissing []string
	for _, m := range missing {
		if strings.Contains(m, "ffmpeg") || strings.Contains(m, "ffprobe") {
			ffMissing = append(ffMissing, m)
		}
	}
	if len(ffMissing) > 0 {
		showDarkMsgBox(a.mw, "视频补帧引擎不完整",
			"缺少以下文件，无法开始：\n\n"+strings.Join(ffMissing, "\n")+
				"\n\n引擎应放在程序（exe）同目录的 engines 文件夹里，请确认解压完整。",
			walk.MsgBoxIconWarning)
		a.interpStatus = "引擎缺失，已取消"
		a.statusBar = a.interpStatus
		a.invalidate()
		return
	}
	if _, ok := a.resolveOutDir(pageInterp); !ok {
		a.interpStatus = "已取消：请先确认输出目录"
		a.statusBar = a.interpStatus
		a.invalidate()
		return
	}
	target := a.interpTargetFPSValue()
	if !dedupOnly && (target < 1 || target > 240) {
		a.interpStatus = "目标帧率不合法（1–240）"
		a.statusBar = a.interpStatus
		a.showToast(a.interpStatus)
		a.invalidate()
		return
	}
	if a.gpuNames == nil {
		a.gpuNames = detectGPUs()
	}
	model := interp.ModelByID(a.interpModelID)
	settings := interp.Settings{
		Model:       model,
		TargetFPS:   target,
		SceneDetect: a.interpScene,
		Dedup:       a.interpDedup,
		DedupOnly:   dedupOnly,
		DedupMode:   interp.DedupMode(a.interpDedupMode),
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.interpCancel = cancel
	a.interping = true
	a.interpProgState = progRunning
	a.interpProgress = 0
	a.beginProgress(pageInterp)
	verb := "补帧"
	if dedupOnly {
		verb = "去重导出"
	}
	a.interpStatus = fmt.Sprintf("正在%s 0 / %d…", verb, len(todo))
	a.interpLogf("开始%s %d 个视频 → %s（%s，目标 %s fps，先去重=%v，转场识别=%v）",
		verb, len(todo), a.interpOutDir, model.Label, formatFPS(target),
		a.interpDedup, a.interpScene)
	a.invalidate()

	outDir := a.interpOutDir
	go func() {
		// 引擎按需下载（单独去重不需要）
		if !dedupOnly {
			err := interp.EnsureEngine(ctx, exeDir(), model,
				func(f string, args ...interface{}) {
					a.mw.Synchronize(func() {
						a.interpLogf(f, args...)
						a.invalidate()
					})
				},
				func(p interp.DownloadProgress) {
					a.mw.Synchronize(func() {
						a.interpProgress = p.Percent / 100 * 0.05
						if p.SpeedBps > 0 {
							a.interpStatus = fmt.Sprintf("下载补帧引擎：%s %.0f%% · %.1f MB/s",
								p.Desc, p.Percent, p.SpeedBps/1024/1024)
						} else {
							a.interpStatus = fmt.Sprintf("下载补帧引擎：%s %.0f%%（测速中…）",
								p.Desc, p.Percent)
						}
						a.statusBar = a.interpStatus
						a.invalidate()
					})
				})
			if err != nil {
				a.mw.Synchronize(func() {
					a.interping = false
					a.interpCancel = nil
					if ctx.Err() != nil {
						a.interpProgState = progCancelled
						a.interpStatus = "已取消（引擎下载中断）"
					} else {
						a.interpProgState = progFailed
						a.interpProgress = 0
						a.interpStatus = "引擎下载失败"
						a.interpLogf("%v", err)
						showDarkMsgBox(a.mw, "补帧引擎下载失败", err.Error(),
							walk.MsgBoxIconWarning)
					}
					a.statusBar = a.interpStatus
					a.invalidate()
				})
				return
			}
		}
		okCount, failCount, cancelled := 0, 0, false
		for i, it := range todo {
			if ctx.Err() != nil {
				cancelled = true
				a.mw.Synchronize(func() { it.state = stCancelled })
				continue
			}
			if err := a.cooldownWait(ctx); err != nil {
				cancelled = true
				a.mw.Synchronize(func() { it.state = stCancelled })
				continue
			}
			a.mw.Synchronize(func() {
				it.state = stConverting
				it.progress = -1
				a.interpStatus = fmt.Sprintf("正在%s %d / %d：%s", verb, i+1, len(todo), it.title)
				a.invalidate()
			})
			err := a.interpOne(ctx, ep, it, settings, outDir, i, len(todo))
			a.mw.Synchronize(func() {
				switch {
				case ctx.Err() != nil:
					it.state = stCancelled
					cancelled = true
					a.interpLogf("已取消：%s", it.title)
				case err != nil:
					it.state = stFailed
					it.errMsg = err.Error()
					it.sub = err.Error()
					failCount++
					a.interpLogf("失败：%s（%s）", it.title, err.Error())
				default:
					it.state = stDone
					okCount++
					a.noteSuccess()
					a.interpLogf("完成：%s", it.title)
				}
				a.interpProgress = float64(i+1) / float64(len(todo))
				a.invalidate()
			})
		}
		a.mw.Synchronize(func() {
			a.interping = false
			a.interpCancel = nil
			switch {
			case cancelled && okCount == 0:
				a.interpProgState = progCancelled
			case failCount > 0 && okCount == 0:
				a.interpProgState = progFailed
				a.interpProgress = 0
			case cancelled:
				a.interpProgState = progCancelled
			default:
				a.interpProgState = progDone
			}
			a.processSince = time.Time{}
			if a.removeDone {
				a.removeInterpItems(func(_ int, it *CompressItem) bool { return it.state == stDone })
			}
			if cancelled {
				a.interpStatus = fmt.Sprintf("已取消：成功 %d 个，失败 %d 个", okCount, failCount)
			} else {
				a.interpStatus = fmt.Sprintf("全部完成：成功 %d 个，失败 %d 个", okCount, failCount)
			}
			a.statusBar = a.interpStatus
			a.interpLogf("%s", a.interpStatus)
			a.invalidate()
			a.maybeShowDonate()
		})
	}()
}

func (a *App) interpOne(ctx context.Context, ep enginePaths, it *CompressItem,
	settings interp.Settings, outDir string, idx, total int) error {
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
	outPath := vocal.UniquePath(filepath.Join(outDir,
		interp.OutputName(it.path, settings)), exists)
	res, err := interp.Run(ctx, interp.RunOptions{
		FFmpegPath:  ep.ffmpeg,
		FFprobePath: ep.ffprobe,
		RifePath:    interp.ExePath(exeDir()),
		ModelDir:    interp.ModelDir(exeDir(), settings.Model),
		Input:       it.path,
		Output:      outPath,
		Settings:    settings,
		TempRoot:    a.cacheDir,
		GPUNames:    a.gpuNames,
		DeviceMode:  a.deviceMode,
		Logf: func(format string, args ...interface{}) {
			a.mw.Synchronize(func() {
				a.interpLogf(format, args...)
				a.invalidate()
			})
		},
		OnProgress: func(frac float64) {
			a.mw.Synchronize(func() {
				it.progress = frac
				a.interpProgress = (float64(idx) + frac) / float64(total)
				a.invalidate()
			})
		},
		ConfigureCmd: func(cmd *exec.Cmd) {
			if a.smoothPriority && cmd.SysProcAttr != nil {
				cmd.SysProcAttr.CreationFlags |= 0x00004000
			}
		},
	})
	if err != nil {
		return err
	}
	a.mw.Synchronize(func() {
		it.outPath = outPath
		it.progress = 1
		if info, e := os.Stat(outPath); e == nil {
			it.outSize = info.Size()
		}
		if settings.DedupOnly {
			it.sub = fmt.Sprintf("去重完成 · %d 帧 · %s fps · %.1f MB",
				res.OutFrames, formatFPS(res.OutFPS), float64(it.outSize)/1048576)
		} else {
			it.sub = fmt.Sprintf("%s → %s fps · %d 帧 · %.1f MB",
				formatFPS(res.SrcFPS), formatFPS(res.OutFPS), res.OutFrames,
				float64(it.outSize)/1048576)
		}
	})
	return nil
}
