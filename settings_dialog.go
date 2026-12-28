package main

// 设置弹窗：点左下「设置」弹出居中设置窗口（学 ALH 结构，不抄代码），
// 右侧不再出现设置页。暗色、豆奶图标标题栏、右上叉号关闭；内容含
// 现有全部设置项，滚动走统一惯性弹簧 + 边缘长纸条渐变。
// 红框禁区规则不变：点设置红框在原板块极快淡出，关窗后在原
// 板块极快淡入恢复，绝不滑进左下按钮区。

import (
	"math"
	"time"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
	"github.com/lxn/win"

	"ncmconverter/outdir"
)

const (
	settingsDlgW      = 780
	settingsDlgH      = 640
	settingsDlgHeader = 56
)

type settingsDialogState struct {
	dlg       *walk.Dialog
	host      *walk.Composite
	cw        *walk.CustomWidget
	cacheEdit *walk.LineEdit
	editing   bool           // 缓存框编辑中（原生控件显示），否则画布假框
	editClip  walk.Rectangle // 原生框裁剪交集（画布坐标），零=未裁剪

	pos, target, vel float64
	animFrom         float64
	animStart        time.Time
	animDur          time.Duration
	lastStep         time.Time
	animating        bool

	hover, pressed string
	dragThumb      bool
	dragGrabDY     int
	dragLastPos    float64
	dragLastT      time.Time
	dragVel        float64
}

func (a *App) settingsOwner() walk.Form {
	if a.settingsDlg != nil && a.settingsDlg.dlg != nil {
		return a.settingsDlg.dlg
	}
	return a.mw
}

// settingsDialogContentH 设置窗滚动内容总高（不含固定标题栏）。
func (a *App) settingsDialogContentH() int {
	return a.settingsContentH() - 46 + 24
}

func settingsDialogView(w, h int) walk.Rectangle {
	return rect(0, settingsDlgHeader, w, h-settingsDlgHeader)
}

// settingsDialogLayout 设置窗布局：行按钮右对齐、缓存框占一行，
// 与视口相交的行才生成按钮（边缘渐变带内照常生成、绘制裁剪）。
func (a *App) settingsDialogLayout(w, h, scroll int) ([]button, walk.Rectangle) {
	view := settingsDialogView(w, h)
	x := 28
	cw := w - 56
	y := view.Y + 12 - scroll
	var buttons []button
	var cacheRect walk.Rectangle
	for _, row := range a.settingRows() {
		if row.section != "" {
			y += setSectionH
			continue
		}
		if row.btnID == "browseCache" {
			editY := 17 + descTextH(row.hint, cw) + 4
			r := rect(x, y+editY, cw-92, 30)
			if r.Y+r.Height > view.Y && r.Y < view.Y+view.Height {
				cacheRect = r
				buttons = append(buttons, button{row.btnID,
					rect(x+cw-84, y+editY, 84, 30), row.btnText, btnNormal, true, false})
			}
			y += settingRowH(row, cw)
			continue
		}
		r := rect(x+cw-220, y+2, 220, 28)
		if r.Y+r.Height > view.Y && r.Y < view.Y+view.Height {
			buttons = append(buttons, button{row.btnID, r, row.btnText, btnNormal, true, false})
		}
		y += settingRowH(row, cw)
	}
	return buttons, cacheRect
}

func (s *settingsDialogState) maxScroll(a *App) int {
	m := a.settingsDialogContentH() - (settingsDlgH - settingsDlgHeader)
	if m < 0 {
		return 0
	}
	return m
}

func (s *settingsDialogState) invalidate() {
	if s.cw != nil {
		win.InvalidateRect(s.cw.Handle(), nil, false)
	}
}

// setSettingsScrollTarget 与全软件统一：从当前位置起 250ms
// WinUI 缓动到目标（滚轮一格=视口高×5%×系统行数）。
func (a *App) setSettingsScrollTarget(t float64, dur time.Duration) {
	s := a.settingsDlg
	if s == nil {
		return
	}
	max := float64(s.maxScroll(a))
	if t > max {
		t = max
	}
	if t < 0 {
		t = 0
	}
	s.animFrom, s.animStart, s.animDur = math.Round(s.pos), time.Now(), dur
	s.target = t
	a.startSettingsScrollAnim()
}

// startSettingsScrollAnim 本地 60 帧时钟推进缓动动画（模态期间
// 主窗 ticker 的 Synchronize 可能排队，设置窗用自己的时钟更稳）。
func (a *App) startSettingsScrollAnim() {
	s := a.settingsDlg
	if s == nil || s.animating {
		return
	}
	s.animating = true
	s.lastStep = time.Now()
	go func() {
		t := time.NewTicker(16 * time.Millisecond)
		defer t.Stop()
		for range t.C {
			done := false
			s.dlg.Synchronize(func() {
				if a.settingsDlg != s {
					done = true
					return
				}
				now := time.Now()
				s.lastStep = now
				next, settled := scrollAnimPos(s.animFrom, s.target, s.animStart, s.animDur, now)
				if settled {
					next = s.target
				}
				next = math.Round(next) // 整数吸附，框/文字不闪
				max := float64(s.maxScroll(a))
				if next < 0 {
					next = 0
				}
				if next > max {
					next = max
				}
				s.pos = next
				s.invalidate()
				if settled {
					s.animating = false
					done = true
				}
			})
			if done {
				return
			}
		}
	}()
}

func (a *App) settingsWheel(delta int) {
	s := a.settingsDlg
	if s == nil {
		return
	}
	if a.dropdown.open {
		a.closeDropdown()
		return
	}
	view := settingsDialogView(settingsDlgW, settingsDlgH)
	a.setSettingsScrollTarget(s.target-float64(delta)/120*wheelStepPx(view.Height), wheelAnimDur)
}

// fadeNavFrameForSettings 红框进/出设置弹窗的极快渐变（禁区规则）。
func (a *App) fadeNavFrameForSettings(open bool) {
	r, ok := a.navRectForPage(a.page)
	if !ok {
		return
	}
	mode := navModeFadeIn
	if open {
		mode = navModeFadeOut
	}
	a.releaseNavSnapshot()
	a.navAnim = navAnimState{
		active: true, toPage: a.page, fromPage: a.page,
		start: time.Now(), mode: mode, fromRect: r, toRect: r,
	}
	a.invalidate()
}

func (a *App) showSettingsDialog() {
	if a.settingsDlg != nil {
		return
	}
	if a.gpuNames == nil {
		a.gpuNames = detectGPUs()
	}
	a.closeDropdown()
	a.settingsOpen = true
	a.fadeNavFrameForSettings(true)

	s := &settingsDialogState{}
	a.settingsDlg = s
	dialog := Dialog{
		AssignTo:   &s.dlg,
		Icon:       dounaiIconProp(),
		Title:      "设置",
		Size:       Size{Width: settingsDlgW, Height: settingsDlgH},
		MinSize:    Size{Width: settingsDlgW, Height: settingsDlgH},
		MaxSize:    Size{Width: settingsDlgW, Height: settingsDlgH},
		Layout:     VBox{MarginsZero: true, SpacingZero: true},
		Background: SolidColorBrush{Color: colBg},
		Children: []Widget{
			Composite{
				AssignTo: &s.host,
				Children: []Widget{
					CustomWidget{
						AssignTo:            &s.cw,
						PaintMode:           PaintBuffered,
						InvalidatesOnResize: true,
						Paint:               a.paintSettingsDialog,
						OnMouseMove:         a.onSettingsMouseMove,
						OnMouseDown:         a.onSettingsMouseDown,
						OnMouseUp:           a.onSettingsMouseUp,
						OnKeyDown: func(key walk.Key) {
							if key == walk.KeyEscape {
								if a.dropdown.open {
									a.closeDropdown()
								} else {
									s.dlg.Close(0)
								}
							}
						},
					},
				},
			},
		},
	}
	if err := dialog.Create(a.mw); err != nil {
		a.settingsDlg = nil
		a.settingsOpen = false
		a.fadeNavFrameForSettings(false)
		return
	}
	applyDialogChrome(s.dlg)
	s.dlg.SetBackground(brush(colBg))
	if s.host != nil {
		s.host.SetBackground(brush(colBg))
		style := win.GetWindowLong(s.host.Handle(), win.GWL_STYLE)
		win.SetWindowLong(s.host.Handle(), win.GWL_STYLE, style|win.WS_CLIPCHILDREN)
		s.host.SetBounds(rect(0, 0, settingsDlgW, settingsDlgH))
	}
	if s.cw != nil {
		s.cw.SetBackground(brush(colBg))
		setDarkClassBrush(s.cw.Handle())
		style := win.GetWindowLong(s.cw.Handle(), win.GWL_STYLE)
		win.SetWindowLong(s.cw.Handle(), win.GWL_STYLE, style|win.WS_CLIPSIBLINGS)
		s.cw.SetBounds(rect(0, 0, settingsDlgW, settingsDlgH))
		s.cw.MouseWheel().Attach(func(x, y int, button walk.MouseButton) {
			a.settingsWheel(walk.MouseWheelEventDelta(button))
		})
	}
	// 缓存目录输入框：常态画布假框（固定字号/位置/颜色），
	// 点击假框才显示原生控件编辑，失焦立即隐藏回假框；
	// Tab 全选轮转、Escape/回车结束编辑，与主窗输入框同逻辑。
	if ed, err := walk.NewLineEdit(s.host); err == nil {
		s.cacheEdit = ed
		ed.SetFont(boldVariant(fontBody))
		styleDarkEdit(ed)
		ed.SetCueBanner("粘贴或输入目录路径")
		ed.SetText(a.cacheDir)
		ed.SetVisible(false)
		ed.EditingFinished().Attach(func() { a.commitSettingsCacheEdit() })
		ed.FocusedChanged().Attach(func() {
			if !ed.Focused() && s.editing {
				s.editing = false
				a.hideSettingsCacheEdit()
			}
			s.invalidate()
		})
		ed.KeyDown().Attach(func(key walk.Key) {
			if key == walk.KeyReturn || key == walk.KeyEscape {
				a.endSettingsCacheEdit()
			}
		})
		installEditKeyHooks(ed.Handle(), editKeyHooks{
			onTab:    func(shift bool) { a.activateSettingsCacheEdit(-1, -1, true) },
			onEscape: func() { a.endSettingsCacheEdit() },
		})
		ed.MouseWheel().Attach(func(x, y int, button walk.MouseButton) {
			a.settingsWheel(walk.MouseWheelEventDelta(button))
		})
	}
	s.dlg.Run() // 模态居中
	// 关窗：提交缓存目录、红框在原板块极快淡入恢复
	a.commitSettingsCacheEdit()
	a.closeDropdown()
	a.settingsDlg = nil
	a.settingsOpen = false
	a.fadeNavFrameForSettings(false)
	a.invalidate()
}

func (a *App) commitSettingsCacheEdit() {
	s := a.settingsDlg
	if s == nil || s.cacheEdit == nil {
		return
	}
	dir, err := outdir.Resolve(s.cacheEdit.Text())
	if err != nil || dir == a.cacheDir {
		return
	}
	a.cacheDir = dir
	s.cacheEdit.SetText(dir)
	if a.cacheDirEdit != nil {
		a.cacheDirEdit.SetText(dir)
	}
	a.saveSettings()
}

func (a *App) paintSettingsDialog(c *walk.Canvas, _ walk.Rectangle) error {
	s := a.settingsDlg
	if s == nil || s.cw == nil {
		return nil
	}
	b := s.cw.Bounds()
	w, h := b.Width, b.Height
	fillRect(c, colBg, rect(0, 0, w, h))
	view := settingsDialogView(w, h)
	scroll := int(s.pos + 0.5)
	buttons, cacheRect := a.settingsDialogLayout(w, h, scroll)

	// 滚动内容整数吸附直绘（无亚像素变换，文字不大小闪烁）
	restore := clipTo(c, view)
	a.paintSettingsDialogRows(c, w, scroll)
	for _, btn := range buttons {
		a.paintButton(c, btn)
	}
	a.paintSettingsCacheField(c, cacheRect)
	restore()

	// 同步原生缓存框：仅编辑时显示，整数跟随框走、裁剪到视口
	a.syncSettingsCacheEdit(cacheRect, view)

	// 上下边缘长纸条渐变（与全软件滚动区同一套）
	max := s.maxScroll(a)
	topS, botS := scrollFadeStrength(s.pos, max)
	scale := float64(c.DPI()) / 96.0
	if scale <= 0 {
		scale = 1
	}
	physH := int32(scrollFadeH*scale + 0.5)
	if topS > 0.004 {
		alphaBlendFadeBmp(c, scrollFadeBmp(colBg, true, physH),
			rect(view.X, view.Y, view.Width, scrollFadeH), topS, scale)
	}
	if botS > 0.004 {
		alphaBlendFadeBmp(c, scrollFadeBmp(colBg, false, physH),
			rect(view.X, view.Y+view.Height-scrollFadeH, view.Width, scrollFadeH), botS, scale)
	}
	// 滚动条滑块（渐变之后画，保持清晰）
	if thumbY, thumbH, ok := thumbGeom(view, a.settingsDialogContentH(), scroll); ok {
		roundRect(c, colBorder, colBorder, rect(w-8, thumbY, 4, thumbH), 2)
	}
	// 编辑中的原生框在渐变层之上，边框补画保持完整红环
	if s.editing && cacheRect.Width > 0 {
		restoreEdit := clipTo(c, view)
		a.paintSettingsCacheField(c, cacheRect)
		restoreEdit()
	}

	// 固定标题栏 + 右上叉号
	fillRect(c, colBg, rect(0, 0, w, settingsDlgHeader))
	drawText(c, "设置", fontLogo, colText, rect(28, 14, 200, 28), fmtLeft)
	drawText(c, "改动即时保存", fontDesc, colHint, rect(92, 18, 200, 20), fmtLeft)
	closeRect := rect(w-52, 10, 36, 36)
	if s.hover == "close" || s.pressed == "close" {
		roundRect(c, colBtnHover, colBtnHover, closeRect, 6)
	}
	cx := float32(closeRect.X + closeRect.Width/2)
	cy := float32(closeRect.Y + closeRect.Height/2)
	aaLines(c, colSub, 1.7, []aaPoint{{cx - 6, cy - 6}, {cx + 6, cy + 6}})
	aaLines(c, colSub, 1.7, []aaPoint{{cx + 6, cy - 6}, {cx - 6, cy + 6}})
	fillRect(c, colDivider, rect(0, settingsDlgHeader-1, w, 1))

	// 下拉层最上
	a.paintDropdown(c, w, h)
	return nil
}

func (a *App) paintSettingsDialogRows(c *walk.Canvas, w, scroll int) {
	x := 28
	cw := w - 56
	y := settingsDlgHeader + 12 - scroll
	for _, row := range a.settingRows() {
		if row.section != "" {
			drawText(c, row.section, fontSection, colAccent, rect(x, y+2, cw, 16), fmtLeft)
			fillRect(c, colDivider, rect(x, y+setSectionH-3, cw, 1))
			y += setSectionH
			continue
		}
		if row.btnID == "browseCache" {
			drawText(c, row.label, fontBody, colText, rect(x, y, cw, 18), fmtLeft)
			drawDesc(c, row.hint, fontDesc, colHint, rect(x, y+17, cw, descTextH(row.hint, cw)))
			y += settingRowH(row, cw)
			continue
		}
		labelW := settingLabelW(cw, row)
		drawText(c, row.label, fontBody, colText, rect(x, y+1, labelW, 16), fmtLeft)
		drawDesc(c, row.hint, fontDesc, colHint, rect(x, y+17, labelW, descTextH(row.hint, labelW)))
		if sr := settingStatusRect(x, cw, y, row); sr.Width > 0 {
			drawText(c, row.status, fontBody, colSuccess, sr, fmtCenter)
		}
		y += settingRowH(row, cw)
	}
}

// paintSettingsCacheField 画布绘制缓存框（边框+文字）：与主窗
// 输入框同逻辑，固定 fontBody/colText/editTextRect，编辑时
// 也画同一份在原生控件之下，失焦隐藏后原位露出不跳。
func (a *App) paintSettingsCacheField(c *walk.Canvas, cacheRect walk.Rectangle) {
	s := a.settingsDlg
	if s == nil || cacheRect.Width <= 0 {
		return
	}
	if s.editing && s.cacheEdit != nil && s.cacheEdit.Focused() {
		outer := rect(cacheRect.X-1, cacheRect.Y-1, cacheRect.Width+2, cacheRect.Height+2)
		aaStrokeRoundRect(c, colAccent, outer, 5, 1)
		roundRect(c, colField, colAccent, cacheRect, 5)
	} else {
		roundRect(c, colField, colBorder, cacheRect, 5)
	}
	text, col := a.cacheDir, colText
	if s.cacheEdit != nil {
		text = s.cacheEdit.Text() // 未提交的编辑文本也如实显示
	}
	if text == "" {
		text, col = "粘贴或输入目录路径", colHint
	}
	restore := clipTo(c, rect(cacheRect.X+2, cacheRect.Y+1, cacheRect.Width-4, cacheRect.Height-2))
	drawText(c, text, fontBody, col, editTextRect(cacheRect), fmtLeft)
	restore()
}

// hideSettingsCacheEdit 隐藏原生缓存框并清区域裁剪。
func (a *App) hideSettingsCacheEdit() {
	s := a.settingsDlg
	if s == nil || s.cacheEdit == nil {
		return
	}
	if s.editClip.Width > 0 {
		clearEditClipRegion(s.cacheEdit.Handle())
		s.editClip = walk.Rectangle{}
	}
	if s.cacheEdit.Visible() {
		s.cacheEdit.SetVisible(false)
	}
}

// syncSettingsCacheEdit 原生缓存框同步：仅编辑时显示，整数
// 矩形跟随假框（滚动时固定在框内跟框走，部分滚出裁剪到
// 视口）；滚出视口/下拉打开时结束编辑回假框。
func (a *App) syncSettingsCacheEdit(cacheRect, view walk.Rectangle) {
	s := a.settingsDlg
	if s == nil || s.cacheEdit == nil {
		return
	}
	canEdit := s.editing && cacheRect.Width > 0 && !a.dropdown.open &&
		rectIntersect(cacheRect, view).Width > 0
	if !canEdit {
		wasFocused := s.cacheEdit.Focused()
		a.hideSettingsCacheEdit()
		if s.editing {
			s.editing = false
			if wasFocused && s.cw != nil {
				s.cw.SetFocus()
			}
		}
		return
	}
	want := rect(cacheRect.X+1, cacheRect.Y+1, cacheRect.Width-2, cacheRect.Height-2)
	if s.cacheEdit.Bounds() != want {
		s.cacheEdit.SetBounds(want)
		alignEditText(s.cacheEdit.Handle(), cacheRect, 1, false)
	}
	inter := rectIntersect(want, view)
	if inter == want {
		if s.editClip.Width > 0 {
			clearEditClipRegion(s.cacheEdit.Handle())
			s.editClip = walk.Rectangle{}
		}
	} else if inter.Width > 0 && s.editClip != inter {
		setEditClipRegion(s.cacheEdit.Handle(), want, inter)
		s.editClip = inter
	}
	if !s.cacheEdit.Visible() {
		s.cacheEdit.SetVisible(true)
		s.cacheEdit.BringToTop()
		s.cacheEdit.Invalidate()
	}
}

// activateSettingsCacheEdit 点击缓存假框/Tab 进入编辑：显示
// 原生控件聚焦，clickX>=0 按点击位置落光标，selectAll 全选。
func (a *App) activateSettingsCacheEdit(clickX, clickY int, selectAll bool) bool {
	s := a.settingsDlg
	if s == nil || s.cacheEdit == nil || a.dropdown.open {
		return false
	}
	_, cacheRect := a.settingsDialogLayout(settingsDlgW, settingsDlgH, int(s.pos+0.5))
	if cacheRect.Width <= 0 {
		return false
	}
	s.editing = true
	want := rect(cacheRect.X+1, cacheRect.Y+1, cacheRect.Width-2, cacheRect.Height-2)
	if s.cacheEdit.Bounds() != want {
		s.cacheEdit.SetBounds(want)
	}
	alignEditText(s.cacheEdit.Handle(), cacheRect, 1, false)
	view := settingsDialogView(settingsDlgW, settingsDlgH)
	inter := rectIntersect(want, view)
	if inter == want {
		if s.editClip.Width > 0 {
			clearEditClipRegion(s.cacheEdit.Handle())
			s.editClip = walk.Rectangle{}
		}
	} else if inter.Width > 0 && s.editClip != inter {
		setEditClipRegion(s.cacheEdit.Handle(), want, inter)
		s.editClip = inter
	}
	if !s.cacheEdit.Visible() {
		s.cacheEdit.SetVisible(true)
	}
	s.cacheEdit.BringToTop()
	s.cacheEdit.Invalidate()
	s.cacheEdit.SetFocus()
	f := editField{id: "settingsCache", line: s.cacheEdit, r: cacheRect, enabled: true}
	switch {
	case selectAll:
		s.cacheEdit.SetTextSelection(0, -1)
	case clickX >= 0:
		s.cacheEdit.SetTextSelection(0, 0)
		idx := editCaretIndexAt(f, clickX, clickY)
		s.cacheEdit.SetTextSelection(idx, idx)
	default:
		n := editTextUnits(s.cacheEdit.Text())
		s.cacheEdit.SetTextSelection(n, n)
	}
	s.invalidate()
	return true
}

// endSettingsCacheEdit 结束编辑：隐藏原生框回画布假框，
// 焦点还给设置窗画布（失焦提交，与点别处一致）。
func (a *App) endSettingsCacheEdit() {
	s := a.settingsDlg
	if s == nil || !s.editing {
		return
	}
	s.editing = false
	a.hideSettingsCacheEdit()
	if s.cw != nil {
		s.cw.SetFocus()
	}
	s.invalidate()
}

// settingsCacheFieldAt 点击命中的缓存假框矩形。
func (a *App) settingsCacheFieldAt(x, y int) (walk.Rectangle, bool) {
	s := a.settingsDlg
	if s == nil {
		return walk.Rectangle{}, false
	}
	_, cacheRect := a.settingsDialogLayout(settingsDlgW, settingsDlgH, int(s.pos+0.5))
	if cacheRect.Width <= 0 {
		return walk.Rectangle{}, false
	}
	view := settingsDialogView(settingsDlgW, settingsDlgH)
	if y < view.Y || y >= view.Y+view.Height {
		return walk.Rectangle{}, false
	}
	if x >= cacheRect.X && x < cacheRect.X+cacheRect.Width &&
		y >= cacheRect.Y && y < cacheRect.Y+cacheRect.Height {
		return cacheRect, true
	}
	return walk.Rectangle{}, false
}

func (a *App) settingsHit(x, y int) string {
	s := a.settingsDlg
	if s == nil || s.cw == nil {
		return ""
	}
	b := s.cw.Bounds()
	if x >= b.Width-52 && x < b.Width-16 && y >= 10 && y < 46 {
		return "close"
	}
	view := settingsDialogView(b.Width, b.Height)
	if y < view.Y || y >= view.Y+view.Height {
		return ""
	}
	buttons, _ := a.settingsDialogLayout(b.Width, b.Height, int(s.pos+0.5))
	for _, btn := range buttons {
		r := btn.rect
		if x >= r.X && x < r.X+r.Width && y >= r.Y && y < r.Y+r.Height {
			return btn.id
		}
	}
	return ""
}

func (a *App) onSettingsMouseMove(x, y int, _ walk.MouseButton) {
	s := a.settingsDlg
	if s == nil {
		return
	}
	if s.dragThumb {
		view := settingsDialogView(settingsDlgW, settingsDlgH)
		_, thumbH, ok := thumbGeom(view, a.settingsDialogContentH(), int(s.pos+0.5))
		if ok {
			v := scrollFromThumbY(view, a.settingsDialogContentH(), thumbH, y-s.dragGrabDY)
			s.pos, s.target = float64(v), float64(v)
			now := time.Now()
			if dt := now.Sub(s.dragLastT).Seconds(); dt > 0.001 {
				inst := (float64(v) - s.dragLastPos) / dt
				s.dragVel = s.dragVel*0.65 + inst*0.35
				s.dragLastPos = float64(v)
				s.dragLastT = now
			}
			s.invalidate()
		}
		return
	}
	if a.dropdown.open && a.dropdown.inSettings {
		s.cw.SetCursor(nil)
		d := &a.dropdown
		hover := -1
		r := d.rect
		if x >= r.X && x < r.X+r.Width && y >= r.Y && y < r.Y+r.Height {
			hover = (y - r.Y - 4) / dropItemH
			if hover >= len(d.options) {
				hover = -1
			}
		}
		if hover != d.hover {
			d.hover = hover
			s.invalidate()
		}
		return
	}
	if _, ok := a.settingsCacheFieldAt(x, y); ok {
		s.cw.SetCursor(editIBeamCursor())
	} else {
		s.cw.SetCursor(nil)
	}
	id := a.settingsHit(x, y)
	if id != s.hover {
		s.hover = id
		a.hoverID = id // paintButton 共用 hover 态
		s.invalidate()
	}
}

func (a *App) onSettingsMouseDown(x, y int, button walk.MouseButton) {
	s := a.settingsDlg
	if s == nil {
		return
	}
	if button&walk.RightButton != 0 {
		// 右键缓存假框：激活原生控件并弹出其右键菜单（粘贴/全选）
		if !a.dropdown.open {
			if cacheRect, ok := a.settingsCacheFieldAt(x, y); ok {
				if a.activateSettingsCacheEdit(x, y, false) {
					f := editField{id: "settingsCache", line: s.cacheEdit, r: cacheRect, enabled: true}
					showEditContextMenu(f, s.cw.Handle(), x, y)
				}
				return
			}
		}
		return
	}
	if button&walk.LeftButton == 0 {
		return
	}
	s.cw.SetFocus()
	if a.dropdown.open && a.dropdown.inSettings {
		a.dropdownMouseDown(x, y)
		s.invalidate()
		return
	}
	// 点击缓存假框进入编辑（原生控件按点击位置落光标）
	if _, ok := a.settingsCacheFieldAt(x, y); ok {
		a.activateSettingsCacheEdit(x, y, false)
		return
	}
	// 滚动条拖动
	view := settingsDialogView(settingsDlgW, settingsDlgH)
	if thumbY, thumbH, ok := thumbGeom(view, a.settingsDialogContentH(), int(s.pos+0.5)); ok &&
		x >= settingsDlgW-14 && y >= view.Y && y < view.Y+view.Height {
		if y >= thumbY && y < thumbY+thumbH {
			s.dragThumb = true
			s.dragGrabDY = y - thumbY
			s.dragLastPos = s.pos
			s.dragLastT = time.Now()
			s.dragVel = 0
			s.vel = 0
			win.SetCapture(s.cw.Handle())
			return
		}
		// 点轨道翻一整屏（WinUI 默认页滚动量=视口高）
		dir := 1.0
		if y < thumbY {
			dir = -1
		}
		a.setSettingsScrollTarget(s.target+dir*float64(view.Height), wheelAnimDur)
		return
	}
	s.pressed = a.settingsHit(x, y)
	a.pressedID = s.pressed
	s.invalidate()
}

func (a *App) onSettingsMouseUp(x, y int, button walk.MouseButton) {
	s := a.settingsDlg
	if s == nil {
		return
	}
	if s.dragThumb {
		s.dragThumb = false
		win.ReleaseCapture()
		if s.dragVel > 60 || s.dragVel < -60 {
			view := settingsDialogView(settingsDlgW, settingsDlgH)
			dist := s.dragVel * 0.22
			if cap := float64(view.Height) * 0.6; dist > cap {
				dist = cap
			} else if dist < -cap {
				dist = -cap
			}
			a.setSettingsScrollTarget(s.pos+dist, inertiaAnimDur)
		}
		s.dragVel = 0
		return
	}
	if button&walk.LeftButton == 0 {
		return
	}
	pressed := s.pressed
	s.pressed = ""
	a.pressedID = ""
	s.invalidate()
	if pressed == "" || pressed != a.settingsHit(x, y) {
		return
	}
	if pressed == "close" {
		s.dlg.Close(0)
		return
	}
	if isDropdownID(pressed) {
		buttons, _ := a.settingsDialogLayout(settingsDlgW, settingsDlgH, int(s.pos+0.5))
		for _, btn := range buttons {
			if btn.id == pressed {
				a.openDropdownAt(pressed, btn.rect, settingsDlgW, settingsDlgH, true, s.invalidate)
				break
			}
		}
		s.invalidate()
		return
	}
	a.doSettingsAction(pressed)
	s.invalidate()
	a.invalidate()
}
