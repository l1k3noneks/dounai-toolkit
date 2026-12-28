package main

// 视频压缩页：界面借鉴 CompressO 的结构（左预览+元数据、右输出设置），
// 在本软件三栏骨架内适配为「参数栏=输出设置，画布=预览+队列+元数据条」，
// 不破坏红线与现有布局。编码用打包的 FFmpeg 自行实现（H.264 为主，
// webm 用 VP9；按设置计算设备优先硬件编码，失败回退 CPU 并明说）。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/lxn/walk"

	"ncmconverter/compress"
	"ncmconverter/vocal"
)

// CompressItem 压缩队列行 + 元数据。
type CompressItem struct {
	path     string
	title    string
	sub      string
	cover    *walk.Bitmap
	state    int
	progress float64
	errMsg   string
	outPath  string
	size     int64
	outSize  int64
	duration float64
	width    int
	height   int
	fps      float64
	ext      string
}

func (a *App) compressLogf(format string, args ...interface{}) {
	line := time.Now().Format("15:04:05") + "  " + fmt.Sprintf(format, args...)
	appendRunLog("视频压缩", line)
	a.compressLogLines = append(a.compressLogLines, line)
	if len(a.compressLogLines) > 200 {
		a.compressLogLines = a.compressLogLines[len(a.compressLogLines)-200:]
	}
}

var compressFormats = []string{"mp4", "mkv", "webm", "mov"}

// compressPresets 压缩预设只剩三档（低/中/高）：极致压缩=低、均衡=中、
// 高质量=高（推荐、默认）。旧「自定义」已删，滑杆本身即自由质量。
var compressPresets = []string{"极致压缩", "均衡", "高质量"}
var compressRotates = []string{"不旋转", "旋转 90°", "旋转 180°", "旋转 270°"}
var compressFlips = []string{"不翻转", "水平翻转", "垂直翻转", "双向翻转"}
var compressFPS = []int{0, 24, 30, 60}

// ---------- 布局与绘制 ----------

// compressParamContentH 压缩参数栏内容总高（到日志底），小窗时可滚。
const compressParamContentH = 650

func (a *App) layoutCompress(l layout, px, pw, cx, cw, contentH int) layout {
	busy := a.compressing
	a.compressParamScroll = clampScrollVal(a.compressParamScroll,
		max(0, compressParamContentH-contentH))
	hasItems := len(a.compressItems) > 0
	hasSel := len(a.compressSelected) > 0
	hasDone := false
	for _, it := range a.compressItems {
		if it.state == stDone {
			hasDone = true
		}
	}
	y := 14 - a.compressParamScroll
	y += 16 + 4 // 「输出设置」标题
	l.buttons = append(l.buttons, button{"cmpPreset", rect(px, y, pw, 30),
		"压缩预设：" + compressPresets[a.compressPreset], btnNormal, !busy, false})
	y += 30 + 6
	l.buttons = append(l.buttons, button{"cmpQuality", rect(px, y, pw, 56), "", btnNormal, !busy, false})
	y += 56 + 6
	l.buttons = append(l.buttons, button{"cmpMute", rect(px, y, pw, 22), "静音（去除音轨）", btnToggle, !busy, a.compressMute})
	y += 22 + 8
	y += 14 + 4 // 「尺寸」标签
	half := (pw - 28) / 2
	l.sizeWRect = rect(px, y, half, 30)
	l.sizeHRect = rect(px+half+28, y, half, 30)
	y += 30 + 4
	l.buttons = append(l.buttons, button{"cmpKeepRatio", rect(px, y, pw, 22), "比例锁定（改宽自动算高）", btnToggle, !busy, a.compressKeepRatio})
	y += 22 + 8
	l.buttons = append(l.buttons, button{"cmpRotate", rect(px, y, pw, 30),
		"变换：" + compressRotates[a.compressRotate], btnNormal, !busy, false})
	y += 30 + 6
	l.buttons = append(l.buttons, button{"cmpFlip", rect(px, y, pw, 30),
		compressFlips[a.compressFlip], btnNormal, !busy, false})
	y += 30 + 6
	fpsLabel := "FPS：原帧率"
	if a.compressFPS > 0 {
		fpsLabel = fmt.Sprintf("FPS：%d", a.compressFPS)
	}
	l.buttons = append(l.buttons, button{"cmpFPS", rect(px, y, pw/2-4, 30), fpsLabel, btnNormal, !busy, false})
	l.buttons = append(l.buttons, button{"cmpFormat", rect(px+pw/2+4, y, pw/2-4, 30),
		"格式：" + strings.ToUpper(compressFormats[a.compressFormat]), btnNormal, !busy, false})
	y += 30 + 10
	l.buttons = append(l.buttons, button{"cmpToSource", rect(px, y, pw, 22), "输出到原路径（源文件所在目录）", btnToggle, !busy, a.compressToSource})
	y += 22 + 6
	y += 14 + 4 // 输出目录标签
	l.outDirRect = rect(px, y, pw-72, 32)
	l.buttons = append(l.buttons, button{"browseCompress", rect(px+pw-64, y, 64, 32), "浏览…", btnNormal, !busy && !a.compressToSource, false})
	y += 32 + 10
	if busy {
		l.buttons = append(l.buttons, button{"cancelCompress", rect(px, y, pw, 44), "取消压缩", btnAccent, true, false})
	} else {
		l.buttons = append(l.buttons, button{"runCompress", rect(px, y, pw, 44), "开始压缩", btnAccent, hasItems, false})
	}
	y += 44 + 8
	l.statusRect = rect(px, y, pw, 28)
	y += 28 + 8
	logH := compressParamContentH - 12 - (y + a.compressParamScroll)
	if logH < 36 {
		logH = 36
	}
	l.logRect = rect(px, y, pw, logH)
	// 参数栏滚动：完全滚出的按钮/输入框不生成；部分在边缘的保留，
	// 绘制裁剪到视口 + 64px 渐变遮住再消失，不凭空闪现/消失
	kept := l.buttons[:0]
	for _, btn := range l.buttons {
		if btn.rect.X == px && (btn.rect.Y+btn.rect.Height <= 0 || btn.rect.Y >= contentH) {
			continue
		}
		kept = append(kept, btn)
	}
	l.buttons = kept
	if l.sizeWRect.Y+30 <= 0 || l.sizeWRect.Y >= contentH {
		l.sizeWRect, l.sizeHRect = walk.Rectangle{}, walk.Rectangle{}
	}
	if l.outDirRect.Y+32 <= 0 || l.outDirRect.Y >= contentH {
		l.outDirRect = walk.Rectangle{}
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
		{"tbCmpAdd", "添加文件", 76, !busy},
		{"tbCmpRemove", "删除选中", 76, hasSel && !busy},
		{"tbCmpClear", "清空", 52, hasItems && !busy},
		{"tbCmpClearDone", "清除已完成", 88, hasDone && !busy},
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
	// 画布：顶部预览区 + 元数据条 + 下方队列列表
	l.previewRect = rect(cx, 52, cw, 196)
	l.metaRect = rect(cx, 52+196+8, cw, 24)
	l.listRect = rect(cx, 52+196+8+24+8, cw, contentH-(52+196+8+24+8)-12-progAreaH)
	l.progRect = rect(cx, contentH-12-progAreaH+8, cw, progAreaH-8)
	return l
}

// presetQuality 预设锚点质量值（与 compress CRF 映射一致：
// 极致 20→CRF32、均衡 50→CRF26、高质量 80→CRF20；拉满 100→CRF16）。
func presetQuality(preset int) int {
	switch preset {
	case 0:
		return 20
	case 2:
		return 80
	default:
		return 50
	}
}

// qualityPreset 质量值所属档位：以锚点中点为界
// （<35 极致压缩、35..64 均衡、>=65 高质量，拉满 100 自然是高质量）。
func qualityPreset(q int) int {
	switch {
	case q < 35:
		return 0
	case q < 65:
		return 1
	default:
		return 2
	}
}

// warnQualityPreset 选到非高质量档时右下 Toast 警告清晰度损失。
// 只在档位变化时调用（选预设/拖动跨档），拖动同档内不刷屏。
func (a *App) warnQualityPreset(preset int) {
	if preset == 2 {
		return
	}
	if preset == 0 {
		a.showToast("⚠ 极致压缩档可能明显损失清晰度、画面变模糊")
	} else {
		a.showToast("⚠ 均衡档可能损失清晰度、画面变模糊")
	}
}

// applyCompressPreset 从下拉选预设：档位与目标质量立即生效，
// 滑杆由定时器平滑滑到锚点归位（qualityDisp 追赶 compressQuality）。
func (a *App) applyCompressPreset(preset int) {
	if preset < 0 || preset > 2 {
		return
	}
	changed := preset != a.compressPreset
	a.compressPreset = preset
	a.compressQuality = presetQuality(preset)
	if changed {
		a.warnQualityPreset(preset)
	}
	a.invalidate()
}

// qualityTrackRect 滑杆轨道矩形（绘制与点击/拖动共用）。
// 布局：标题行 y+4..22，轨道 y+28，低/中/高标签在轨道下方 y+38..54，
// 互不重叠，文字不再被滑杆/滑钮遮挡。
func qualityTrackRect(btnRect walk.Rectangle) walk.Rectangle {
	return rect(btnRect.X+30, btnRect.Y+28, btnRect.Width-60, 6)
}

// setQualityFromX 按指针 x 位置设质量（点击定位+拖动，滑杆常开）。
// 拖动跨档时预设自动变对应档，非高质量档 Toast 警告一次。
func (a *App) setQualityFromX(x int) {
	b := a.cw.Bounds()
	l := a.computeLayout(b.Width, b.Height)
	for _, btn := range l.buttons {
		if btn.id != "cmpQuality" {
			continue
		}
		track := qualityTrackRect(btn.rect)
		q := (x - track.X) * 100 / track.Width
		if q < 0 {
			q = 0
		}
		if q > 100 {
			q = 100
		}
		if q != a.compressQuality {
			a.compressQuality = q
			a.qualityDisp = float64(q) // 拖动时滑钮跟手，不滞后
			if p := qualityPreset(q); p != a.compressPreset {
				a.compressPreset = p
				a.warnQualityPreset(p)
				a.invalidate() // 预设按钮标签也要更新
			} else {
				a.invalidateRect(btn.rect)
			}
		}
		return
	}
}

func (a *App) paintCompressParam(c *walk.Canvas, l layout, ix, iw int) {
	y := 14 - a.compressParamScroll
	drawText(c, "输出设置", fontSection, colSub, rect(ix, y, iw, 16), fmtLeft)
	// 质量滑杆：常开可拖，显示当前质量与所属档位；选预设时滑钮
	// 平滑滑到锚点（qualityDisp），数字随滑钮一起滚动。
	for _, btn := range l.buttons {
		if btn.id != "cmpQuality" {
			continue
		}
		r := btn.rect
		a.lastQualityRect = r
		roundRect(c, colPanel2, colBorder, r, 5)
		label := fmt.Sprintf("质量  %d（%s）", int(a.qualityDisp+0.5),
			compressPresets[a.compressPreset])
		labelCol := colText
		if !btn.enabled {
			labelCol = colDisabled
		}
		drawText(c, label, fontBody, labelCol, rect(r.X+10, r.Y+4, r.Width-20, 18), fmtLeft)
		track := qualityTrackRect(r)
		roundRect(c, colField, colField, track, 3)
		fw := float64(track.Width) * a.qualityDisp / 100
		if fw > 0.5 {
			col := colAccent
			if !btn.enabled {
				col = colDisabled
			}
			aaRoundRectF(c, col, col, float64(track.X), float64(track.Y), fw, float64(track.Height), 3)
		}
		// 三档锚点刻度（20/50/80），画在填充之上始终可见
		for _, anchor := range []int{20, 50, 80} {
			ax := track.X + track.Width*anchor/100
			fillRect(c, colSub, rect(ax-1, track.Y-3, 2, track.Height+6))
		}
		aaSliderKnob(c,
			float32(track.X)+float32(track.Width)*float32(a.qualityDisp)/100,
			float32(track.Y)+float32(track.Height)/2, 7, !btn.enabled)
		// 低/中/高标签在轨道下方，与轨道/滑钮完全错开不遮挡
		drawText(c, "低", fontHint, colHint, rect(r.X+6, r.Y+38, 20, 16), fmtCenter)
		drawText(c, "中", fontHint, colHint, rect(r.X+r.Width/2-10, r.Y+38, 20, 16), fmtCenter)
		drawText(c, "高", fontHint, colHint, rect(r.X+r.Width-26, r.Y+38, 20, 16), fmtCenter)
	}
	y += 16 + 4 + 30 + 6 + 56 + 6 + 22 + 8
	drawText(c, "尺寸（宽 × 高，添加视频自动填原尺寸）", fontHint, colHint, rect(ix, y, iw, 14), fmtLeft)
	for _, btn := range l.buttons {
		if btn.id == "browseCompress" {
			col := colHint
			label := "输出目录（可粘贴或打字输入）"
			if a.compressToSource {
				col = colDisabled
				label = "输出目录（已锁定：输出到原路径）"
			}
			drawText(c, label, fontHint, col, rect(ix, btn.rect.Y-18, iw, 14), fmtLeft)
		}
	}
	if l.sizeWRect.Width > 0 {
		drawText(c, "×", fontBody, colSub, rect(l.sizeWRect.X+l.sizeWRect.Width, l.sizeWRect.Y, 28, 30), fmtCenter)
	}
}

// fitRect 把 iw×ih 按比例放进 container 居中（letterbox，留黑边不拉伸）。
func fitRect(container walk.Rectangle, iw, ih int) walk.Rectangle {
	if iw <= 0 || ih <= 0 {
		return container
	}
	w, h := container.Width, container.Width*ih/iw
	if h > container.Height {
		h = container.Height
		w = container.Height * iw / ih
	}
	return rect(container.X+(container.Width-w)/2, container.Y+(container.Height-h)/2, w, h)
}

// makeAspectThumb 保比例缩略图（不裁切），最大 480×270。
func makeAspectThumb(imgBytes []byte) *walk.Bitmap {
	img, _, err := image.Decode(bytes.NewReader(imgBytes))
	if err != nil {
		return nil
	}
	b := img.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 {
		return nil
	}
	dw, dh := 480, 480*sh/sw
	if dh > 270 {
		dh = 270
		dw = 270 * sw / sh
	}
	if dw < 1 {
		dw = 1
	}
	if dh < 1 {
		dh = 1
	}
	thumb := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for yy := 0; yy < dh; yy++ {
		for xx := 0; xx < dw; xx++ {
			thumb.Set(xx, yy, img.At(b.Min.X+xx*sw/dw, b.Min.Y+yy*sh/dh))
		}
	}
	bmp, err := walk.NewBitmapFromImage(thumb)
	if err != nil {
		return nil
	}
	return bmp
}

// currentCompressItem 预览/元数据展示对象：选中优先，否则第一个。
func (a *App) currentCompressItem() *CompressItem {
	for i, it := range a.compressItems {
		if a.compressSelected[i] {
			return it
		}
	}
	if len(a.compressItems) > 0 {
		return a.compressItems[0]
	}
	return nil
}

func (a *App) paintCompressCanvas(c *walk.Canvas, l layout) {
	pr, mr := l.previewRect, l.metaRect
	roundRect(c, colPanel, colDivider, pr, 6)
	it := a.currentCompressItem()
	if it == nil {
		cx, cy := pr.X+pr.Width/2, pr.Y+pr.Height/2
		drawText(c, "🎬", fontEmpty, colAccent, rect(cx-34, cy-40, 68, 40), fmtCenter)
		drawText(c, "拖入视频文件", fontEmpty, colText, rect(pr.X, cy+6, pr.Width, 24), fmtCenter)
		drawText(c, "MP4 / MKV / WebM / MOV 等，批量队列顺序压缩", fontDesc, colHint, rect(pr.X, cy+34, pr.Width, 36), fmtWrapC)
	} else {
		inner := rect(pr.X+8, pr.Y+8, pr.Width-16, pr.Height-36)
		fillRect(c, walk.RGB(0, 0, 0), inner) // letterbox 黑边
		if it.cover != nil {
			sz := it.cover.Size()
			c.DrawImageStretched(it.cover, fitRect(inner, sz.Width, sz.Height))
		} else {
			box := fitRect(inner, it.width, it.height)
			drawText(c, "🎬", fontEmpty, colAccent, box, fmtCenter)
		}
		a.drawTextMarquee(c, "cmpPreviewTitle", it.title, fontBody, colText, colPanel,
			rect(pr.X+12, pr.Y+pr.Height-24, pr.Width-24, 18), true)
	}
	// 元数据条：Size / Extension / Duration / Dimensions / FPS
	meta := "Size —    Extension —    Duration —    Dimensions —    FPS —"
	if it != nil {
		meta = fmt.Sprintf("Size %.1f MB    Extension %s    Duration %s    Dimensions %d×%d    FPS %s",
			float64(it.size)/1048576, strings.ToUpper(it.ext),
			formatDuration(it.duration), it.width, it.height, formatFPS(it.fps))
		if it.state == stDone && it.outSize > 0 {
			meta += fmt.Sprintf("    压缩后 %.1f MB（%.0f%%）",
				float64(it.outSize)/1048576, float64(it.outSize)*100/float64(max64(it.size, 1)))
		}
	}
	a.drawTextMarquee(c, "cmpMeta", meta, fontHint, colSub, colBg, mr, false)
	restore := clipTo(c, l.listRect)
	a.withScrollFrac(c, "list", a.compressScroll, func() { a.paintCompressList(c, l) })
	restore()
}

func formatDuration(sec float64) string {
	if sec <= 0 {
		return "—"
	}
	s := int(sec + 0.5)
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

func formatFPS(f float64) string {
	if f <= 0 {
		return "—"
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func (a *App) clampCompressScroll() {
	max := len(a.compressItems)*(rowH+rowGap) - a.listRect.Height
	if max < 0 {
		max = 0
	}
	if a.compressScroll > max {
		a.compressScroll = max
	}
	if a.compressScroll < 0 {
		a.compressScroll = 0
	}
}

func (a *App) paintCompressList(c *walk.Canvas, l layout) {
	lr := l.listRect
	for i, it := range a.compressItems {
		ry := lr.Y + i*(rowH+rowGap) - a.compressScroll
		if ry+rowH < lr.Y || ry > lr.Y+lr.Height {
			continue
		}
		r := rect(lr.X, ry, lr.Width, rowH)
		rowBg := colBg
		if a.compressSelected[i] {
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
			drawText(c, "🎬", fontBody, colAccent, thumb, fmtCenter)
		}
		tx := r.X + 61
		tw := r.Width - 61 - 92
		a.drawTextMarquee(c, fmt.Sprintf("row:%d:%d:t", pageCompress, i), it.title,
			fontBody, colText, rowBg, rect(tx, r.Y+8, tw, 20), false)
		a.drawTextMarquee(c, fmt.Sprintf("row:%d:%d:s", pageCompress, i), it.sub,
			fontRowSub, colHint, rowBg, rect(tx, r.Y+31, tw, 16), false)
		var st string
		var stCol walk.Color
		switch it.state {
		case stPending:
			st, stCol = "待压缩", colHint
		case stConverting:
			if it.progress >= 0 {
				st = fmt.Sprintf("压缩中 %d%%", int(it.progress*100))
			} else {
				st = "压缩中…"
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
	contentH := len(a.compressItems)*(rowH+rowGap) - rowGap
	if contentH > lr.Height {
		thumbH := lr.Height * lr.Height / contentH
		if thumbH < 30 {
			thumbH = 30
		}
		maxScroll := contentH - lr.Height
		thumbY := lr.Y + (lr.Height-thumbH)*a.compressScroll/maxScroll
		roundRect(c, colBorder, colBorder, rect(lr.X+lr.Width-4, thumbY, 4, thumbH), 2)
	}
}

// ---------- 列表操作 ----------

func (a *App) addCompressPaths(paths []string) {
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
		for _, it := range a.compressItems {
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
		a.compressItems = append(a.compressItems, it)
		added++
		go a.probeCompressItem(it)
	}
	if added > 0 {
		a.compressLogf("已添加 %d 个视频（共 %d 个）", added, len(a.compressItems))
		a.statusBar = fmt.Sprintf("已添加 %d 个视频", added)
	} else if len(paths) > 0 {
		a.statusBar = "没有可添加的视频文件"
	}
	a.invalidate()
}

// probeCompressItem 用 ffprobe 读元数据并抽帧封面（后台，不阻塞 UI）。
func (a *App) probeCompressItem(it *CompressItem) {
	ep, missing := locateEngines()
	if len(missing) > 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	probeCmd := exec.CommandContext(ctx, ep.ffprobe, "-v", "error",
		"-show_entries", "stream=codec_type,width,height,r_frame_rate",
		"-show_entries", "format=duration", "-of", "json", it.path)
	hideWindowCmd(probeCmd) // 拖入探测不弹黑色控制台
	out, err := probeCmd.Output()
	if err == nil {
		var probe struct {
			Streams []struct {
				CodecType string `json:"codec_type"`
				Width     int    `json:"width"`
				Height    int    `json:"height"`
				RFrame    string `json:"r_frame_rate"`
			} `json:"streams"`
			Format struct {
				Duration string `json:"duration"`
			} `json:"format"`
		}
		if json.Unmarshal(out, &probe) == nil {
			for _, st := range probe.Streams {
				if st.CodecType == "video" {
					it.width, it.height = st.Width, st.Height
					if parts := strings.Split(st.RFrame, "/"); len(parts) == 2 {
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
	// 抽帧封面（第 1 秒，缩到宽 480）
	tmp := filepath.Join(a.cacheDir, fmt.Sprintf("cover-%d.jpg", time.Now().UnixNano()))
	os.MkdirAll(a.cacheDir, 0755)
	seek := "1"
	if it.duration > 0 && it.duration < 2 {
		seek = "0"
	}
	var cover *walk.Bitmap
	coverCmd := exec.CommandContext(ctx, ep.ffmpeg, "-v", "error", "-y",
		"-ss", seek, "-i", it.path, "-frames:v", "1", "-vf", "scale=480:-2", tmp)
	hideWindowCmd(coverCmd) // 封面抽取不弹黑色控制台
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
			// 添加/拖入后自动填原宽高（当前预览项或输入框还空着时）
			if a.currentCompressItem() == it ||
				(a.compressWEdit != nil && strings.TrimSpace(a.compressWEdit.Text()) == "") {
				a.fillCompressDims(it)
			}
		}
		a.invalidate()
	})
}

// fillCompressDims 把视频原宽高填入尺寸框，并记为比例锁定基准。
func (a *App) fillCompressDims(it *CompressItem) {
	if it == nil || it.width <= 0 || it.height <= 0 {
		return
	}
	a.compressOrigW, a.compressOrigH = it.width, it.height
	if a.compressWEdit != nil {
		a.compressWEdit.SetText(strconv.Itoa(it.width))
	}
	if a.compressHEdit != nil {
		a.compressHEdit.SetText(strconv.Itoa(it.height))
	}
}

func evenDim(n int) int {
	if n < 2 {
		return 2
	}
	if n%2 == 1 {
		n++
	}
	return n
}

// onCompressDimEdited 宽/高编辑完成：比例锁定时按原比例算另一边（偶数）。
func (a *App) onCompressDimEdited(isWidth bool) {
	if !a.compressKeepRatio || a.compressOrigW <= 0 || a.compressOrigH <= 0 {
		return
	}
	if isWidth && a.compressWEdit != nil && a.compressHEdit != nil {
		w, err := strconv.Atoi(strings.TrimSpace(a.compressWEdit.Text()))
		if err == nil && w > 0 {
			a.compressHEdit.SetText(strconv.Itoa(evenDim(w * a.compressOrigH / a.compressOrigW)))
		}
	}
	if !isWidth && a.compressHEdit != nil && a.compressWEdit != nil {
		h, err := strconv.Atoi(strings.TrimSpace(a.compressHEdit.Text()))
		if err == nil && h > 0 {
			a.compressWEdit.SetText(strconv.Itoa(evenDim(h * a.compressOrigW / a.compressOrigH)))
		}
	}
}

func (a *App) removeCompressItems(pred func(i int, it *CompressItem) bool) {
	kept := a.compressItems[:0]
	for i, it := range a.compressItems {
		if pred(i, it) {
			if it.cover != nil {
				it.cover.Dispose()
			}
		} else {
			kept = append(kept, it)
		}
	}
	a.compressItems = kept
	a.compressSelected = map[int]bool{}
	a.clampCompressScroll()
	a.invalidate()
}

func (a *App) doCompressAction(id string) bool {
	switch id {
	case "cmpPreset", "cmpRotate", "cmpFlip", "cmpFPS", "cmpFormat":
		return true // 选择型走下拉（doAction 拦截），不轮换
	case "cmpToSource":
		a.compressToSource = !a.compressToSource
	case "cmpMute":
		a.compressMute = !a.compressMute
	case "cmpKeepRatio":
		a.compressKeepRatio = !a.compressKeepRatio
	case "cmpQuality":
		// 滑杆点击在 onMouseDown 里按位置处理，这里不做
		return true
	case "addVideo", "tbCmpAdd":
		dlg := new(walk.FileDialog)
		dlg.Title = "选择视频文件"
		dlg.Filter = "视频文件 (*.mp4;*.mkv;*.webm;*.mov;*.avi)|*.mp4;*.mkv;*.webm;*.mov;*.avi|全部文件 (*.*)|*.*"
		if ok, _ := dlg.ShowOpenMultiple(a.mw); ok {
			a.addCompressPaths(dlg.FilePaths)
		}
		return true
	case "browseCompress":
		dlg := new(walk.FileDialog)
		dlg.Title = "选择输出目录"
		if ok, _ := dlg.ShowBrowseFolder(a.mw); ok {
			a.compressOutDir = dlg.FilePath
			if a.compressOutDirEdit != nil {
				a.compressOutDirEdit.SetText(a.compressOutDir)
			}
			a.saveSettings()
			a.compressLogf("输出目录：%s", a.compressOutDir)
		}
		return true
	case "tbCmpRemove":
		a.removeCompressItems(func(i int, _ *CompressItem) bool { return a.compressSelected[i] })
		if len(a.compressItems) == 0 {
			a.resetProgress(pageCompress)
		}
		a.statusBar = "已从列表移除选中项（不删除原文件）"
		return true
	case "tbCmpClear":
		a.removeCompressItems(func(int, *CompressItem) bool { return true })
		a.resetProgress(pageCompress)
		a.statusBar = "列表已清空（不删除原文件）"
		return true
	case "tbCmpClearDone":
		a.removeCompressItems(func(_ int, it *CompressItem) bool { return it.state == stDone })
		a.resetProgress(pageCompress)
		a.statusBar = "已清除完成项"
		return true
	case "runCompress":
		a.startCompress()
		return true
	case "cancelCompress":
		if a.compressCancel != nil {
			a.compressCancel()
			a.compressStatus = "正在取消…"
			a.statusBar = a.compressStatus
		}
		return true
	default:
		return false
	}
	a.saveSettings()
	return true
}

// ---------- 压缩执行 ----------

func (a *App) compressSettings() compress.Settings {
	parseDim := func(ed *walk.LineEdit) int {
		if ed == nil {
			return 0
		}
		n, _ := strconv.Atoi(strings.TrimSpace(ed.Text()))
		if n < 0 {
			return 0
		}
		return n
	}
	return compress.Settings{
		// 质量滑杆连续生效：Preset=3 走质量→CRF 直达映射
		// （锚点 20/50/80 与旧三档 CRF 32/26/20 完全一致），
		// compressPreset 只作档位标签与警告判断。
		Preset:    3,
		Quality:   a.compressQuality,
		Mute:      a.compressMute,
		Width:     parseDim(a.compressWEdit),
		Height:    parseDim(a.compressHEdit),
		KeepRatio: a.compressKeepRatio,
		Rotate:    a.compressRotate,
		Flip:      a.compressFlip,
		FPS:       a.compressFPS,
		Format:    compressFormats[a.compressFormat],
	}
}

func (a *App) startCompress() {
	if a.compressing {
		return
	}
	var todo []*CompressItem
	for _, it := range a.compressItems {
		if it.state == stPending || it.state == stFailed || it.state == stCancelled {
			todo = append(todo, it)
		}
	}
	if len(todo) == 0 {
		a.compressStatus = "全部已压缩完成"
		a.statusBar = a.compressStatus
		a.showToast("全部已压缩完成")
		a.invalidate()
		return
	}
	ep, missing := locateEngines()
	if len(missing) > 0 {
		showDarkMsgBox(a.mw, "视频压缩引擎不完整",
			"缺少以下文件，无法开始压缩：\n\n"+strings.Join(missing, "\n")+
				"\n\n引擎应放在程序（exe）同目录的 engines 文件夹里，"+
				"请确认解压完整、不要只把 exe 单独拷走。",
			walk.MsgBoxIconWarning)
		a.compressStatus = "引擎缺失，已取消"
		a.statusBar = a.compressStatus
		a.invalidate()
		return
	}
	if !a.compressToSource {
		if _, ok := a.resolveOutDir(pageCompress); !ok {
			a.compressStatus = "已取消：请先确认输出目录"
			a.statusBar = a.compressStatus
			a.invalidate()
			return
		}
	}
	if a.gpuNames == nil {
		a.gpuNames = detectGPUs()
	}
	settings := a.compressSettings()
	ctx, cancel := context.WithCancel(context.Background())
	a.compressCancel = cancel
	a.compressing = true
	a.compressProgState = progRunning
	a.compressProgress = 0
	a.beginProgress(pageCompress)
	a.compressStatus = fmt.Sprintf("正在压缩 0 / %d…", len(todo))
	a.compressLogf("开始压缩 %d 个视频 → %s（%s档，质量 %d，格式 %s）",
		len(todo), a.compressOutDir, compressPresets[a.compressPreset],
		a.compressQuality, strings.ToUpper(settings.Format))
	a.invalidate()

	outDir := a.compressOutDir
	go func() {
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
				a.compressStatus = fmt.Sprintf("正在压缩 %d / %d：%s", i+1, len(todo), it.title)
				a.invalidate()
			})
			err := a.compressOne(ctx, ep, it, settings, outDir, i, len(todo))
			a.mw.Synchronize(func() {
				switch {
				case ctx.Err() != nil:
					it.state = stCancelled
					cancelled = true
					a.compressLogf("已取消：%s", it.title)
				case err != nil:
					it.state = stFailed
					it.errMsg = err.Error()
					it.sub = err.Error()
					failCount++
					a.compressLogf("失败：%s（%s）", it.title, err.Error())
				default:
					it.state = stDone
					okCount++
					a.noteSuccess()
					a.compressLogf("完成：%s %.1f MB → %.1f MB（%.0f%%）", it.title,
						float64(it.size)/1048576, float64(it.outSize)/1048576,
						float64(it.outSize)*100/float64(max64(it.size, 1)))
				}
				a.compressProgress = float64(i+1) / float64(len(todo))
				a.invalidate()
			})
		}
		a.mw.Synchronize(func() {
			a.compressing = false
			a.compressCancel = nil
			switch {
			case cancelled && okCount == 0:
				a.compressProgState = progCancelled
			case failCount > 0 && okCount == 0:
				a.compressProgState = progFailed
				a.compressProgress = 0
			case cancelled:
				a.compressProgState = progCancelled
			default:
				a.compressProgState = progDone
			}
			a.processSince = time.Time{}
			if a.removeDone {
				a.removeCompressItems(func(_ int, it *CompressItem) bool { return it.state == stDone })
			}
			if cancelled {
				a.compressStatus = fmt.Sprintf("已取消：成功 %d 个，失败 %d 个", okCount, failCount)
			} else {
				a.compressStatus = fmt.Sprintf("全部完成：成功 %d 个，失败 %d 个", okCount, failCount)
			}
			a.statusBar = a.compressStatus
			a.compressLogf("%s", a.compressStatus)
			a.invalidate()
			a.maybeShowDonate()
		})
	}()
}

// compressOne 单个视频压缩：走 compress.Run（编码器探测与回退，
// 编码器名经日志通道展示）。勾选「输出到原路径」时输出到源文件目录、
// 文件名加 _compressed 后缀防覆盖源文件，重名加序号。
func (a *App) compressOne(ctx context.Context, ep enginePaths, it *CompressItem,
	settings compress.Settings, outDir string, idx, total int) error {
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
	var outPath string
	if a.compressToSource {
		base := strings.TrimSuffix(filepath.Base(it.path), filepath.Ext(it.path))
		outPath = vocal.UniquePath(filepath.Join(filepath.Dir(it.path),
			base+"_compressed."+strings.ToLower(settings.Format)), exists)
	} else {
		outPath = vocal.UniquePath(filepath.Join(outDir,
			compress.OutputName(it.path, settings.Format)), exists)
	}
	_, err := compress.Run(ctx, compress.RunOptions{
		FFmpegPath: ep.ffmpeg,
		Input:      it.path,
		Output:     outPath,
		Settings:   settings,
		GPUNames:   a.gpuNames,
		DeviceMode: a.deviceMode,
		Duration:   it.duration,
		Logf: func(format string, args ...interface{}) {
			a.mw.Synchronize(func() {
				a.compressLogf(format, args...)
				a.invalidate()
			})
		},
		OnProgress: func(frac float64) {
			a.mw.Synchronize(func() {
				it.progress = frac
				a.compressProgress = (float64(idx) + frac) / float64(total)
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
		it.sub = fmt.Sprintf("%.1f MB → %.1f MB（%.0f%%）",
			float64(it.size)/1048576, float64(it.outSize)/1048576,
			float64(it.outSize)*100/float64(max64(it.size, 1)))
	})
	return nil
}
