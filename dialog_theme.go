package main

// 弹窗统一主题：所有子窗口/弹窗标题栏图标都是豆奶小人，按钮黑红
// 暗色自绘（原生 PushButton/MsgBox 是系统白底，与黑红主题不搭，
// 用户 2026-12-28 指出日志弹窗图标不对、按钮发白）。

import (
	"bytes"
	"image"
	"strings"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
)

var dounaiIconCache *walk.Icon
var dounaiIconTried bool

// dounaiIcon 内嵌豆奶小人生成的窗口图标（只生成一次，失败返回 nil）。
func dounaiIcon() *walk.Icon {
	if !dounaiIconTried {
		dounaiIconTried = true
		if img, _, err := image.Decode(bytes.NewReader(dounaiLogoPNG)); err == nil {
			dounaiIconCache, _ = walk.NewIconFromImage(img)
		}
	}
	return dounaiIconCache
}

// dounaiIconProp 声明式 Dialog/MainWindow 的 Icon 字段值：创建时
// 就带豆奶图标，窗口一露面标题栏就是小人，不等 Create 后再补设。
// 生成失败返回 nil（不设），由 applyDialogChrome 兜底去图标。
func dounaiIconProp() interface{} {
	if icon := dounaiIcon(); icon != nil {
		return icon
	}
	return nil
}

// applyDialogChrome 子窗口统一：暗色标题栏 + 豆奶小人图标。
// walk 不会自动用 exe 资源图标做窗口图标，不 SetIcon 就是系统
// 默认通用图标（主窗已踩过，弹窗同理）。图标生成失败时宁可
// 标题栏无图标（WS_EX_DLGMODALFRAME），也不露通用图标。
func applyDialogChrome(dlg *walk.Dialog) {
	if dlg == nil {
		return
	}
	applyDarkTitleBar(dlg.Handle())
	if icon := dounaiIcon(); icon != nil {
		_ = dlg.SetIcon(icon)
		return
	}
	hwnd := dlg.Handle()
	ex := win.GetWindowLong(hwnd, win.GWL_EXSTYLE)
	win.SetWindowLong(hwnd, win.GWL_EXSTYLE, ex|win.WS_EX_DLGMODALFRAME)
	win.SetWindowPos(hwnd, 0, 0, 0, 0, 0,
		win.SWP_NOMOVE|win.SWP_NOSIZE|win.SWP_NOZORDER|win.SWP_FRAMECHANGED)
}

// darkButton 黑红暗色自绘按钮：暗底浅字粗体，hover 提亮+红边，
// 按下红底色。替代原生 PushButton（系统白底）。
type darkButton struct {
	text    string
	onClick func()
	cw      *walk.CustomWidget
	hover   bool
	pressed bool
}

func newDarkButton(text string, onClick func()) *darkButton {
	return &darkButton{text: text, onClick: onClick}
}

func (b *darkButton) setText(s string) {
	b.text = s
	b.invalidate()
}

func (b *darkButton) invalidate() {
	if b.cw != nil {
		win.InvalidateRect(b.cw.Handle(), nil, false)
	}
}

func (b *darkButton) widget() Widget {
	return CustomWidget{
		AssignTo:            &b.cw,
		MinSize:             Size{Width: 110, Height: 34},
		MaxSize:             Size{Width: 110, Height: 34},
		PaintMode:           PaintBuffered,
		InvalidatesOnResize: true,
		Paint: func(c *walk.Canvas, _ walk.Rectangle) error {
			bd := b.cw.Bounds()
			fillRect(c, colPanel, rect(0, 0, bd.Width, bd.Height))
			fill, border := colPanel2, colBorder
			switch {
			case b.pressed:
				fill, border = colAccentTint, colAccent
			case b.hover:
				fill, border = colBtnHover, colAccent
			}
			roundRect(c, fill, border, rect(0, 0, bd.Width, bd.Height), 6)
			drawText(c, b.text, fontBody, colText,
				rect(0, 0, bd.Width, bd.Height), fmtCenter)
			return nil
		},
		OnMouseMove: func(x, y int, _ walk.MouseButton) {
			if !b.hover {
				b.hover = true
				b.invalidate()
			}
		},
		OnMouseDown: func(x, y int, button walk.MouseButton) {
			if button&walk.LeftButton != 0 {
				b.pressed = true
				b.invalidate()
			}
		},
		OnMouseUp: func(x, y int, button walk.MouseButton) {
			was := b.pressed
			b.pressed = false
			b.invalidate()
			bd := b.cw.Bounds()
			if was && button&walk.LeftButton != 0 &&
				x >= 0 && x < bd.Width && y >= 0 && y < bd.Height &&
				b.onClick != nil {
				b.onClick()
			}
		},
	}
}

// showDarkMsgBox 替代 walk.MsgBox：暗色弹窗 + 豆奶图标 + 暗色按钮。
// 支持现用到的两种：普通确定、YesNo（返回 DlgCmdYes/DlgCmdNo）。
// owner 为空或创建失败时退回系统 MsgBox（崩溃弹窗不能丢）。
// showDarkChoice 双按钮暗色弹窗（自定义按钮文字），返回是否点左侧按钮。
func showDarkChoice(owner walk.Form, title, msg, yesText, noText string) bool {
	return showDarkMsgBoxLabeled(owner, title, msg, walk.MsgBoxYesNo, yesText, noText) == walk.DlgCmdYes
}

func showDarkMsgBox(owner walk.Form, title, msg string, style walk.MsgBoxStyle) int {
	return showDarkMsgBoxLabeled(owner, title, msg, style, "是", "否")
}

func showDarkMsgBoxLabeled(owner walk.Form, title, msg string, style walk.MsgBoxStyle, yesText, noText string) int {
	if owner == nil {
		return walk.MsgBox(owner, title, msg, style)
	}
	// 按文本量估高：长文（使用说明/关于）给高窗可滚动，短文小窗
	lines := 0
	for _, ln := range strings.Split(msg, "\n") {
		n := len([]rune(ln)) / 36
		lines += n + 1
	}
	h := 130 + lines*20
	if h < 210 {
		h = 210
	}
	if h > 640 {
		h = 640
	}
	const w = 560

	var dlg *walk.Dialog
	var te *walk.TextEdit
	result := walk.DlgCmdOK
	buttons := []Widget{HSpacer{}}
	if style&walk.MsgBoxYesNo == walk.MsgBoxYesNo {
		result = walk.DlgCmdNo // 点 × 关闭按「否」算，与系统 MsgBox 一致
		buttons = append(buttons,
			newDarkButton(yesText, func() { result = walk.DlgCmdYes; dlg.Close(result) }).widget(),
			newDarkButton(noText, func() { result = walk.DlgCmdNo; dlg.Close(result) }).widget(),
		)
	} else {
		buttons = append(buttons,
			newDarkButton("确定", func() { result = walk.DlgCmdOK; dlg.Close(result) }).widget(),
		)
	}

	dialog := Dialog{
		AssignTo:   &dlg,
		Icon:       dounaiIconProp(),
		Title:      title,
		Size:       Size{Width: w, Height: h},
		MinSize:    Size{Width: w, Height: h},
		MaxSize:    Size{Width: w, Height: h},
		Layout:     VBox{Margins: Margins{Left: 14, Top: 14, Right: 14, Bottom: 14}, Spacing: 10},
		Background: SolidColorBrush{Color: colPanel},
		Children: []Widget{
			TextEdit{
				StretchFactor: 100,
				AssignTo:      &te,
				ReadOnly:      true,
				VScroll:       true,
				Text:          strings.ReplaceAll(msg, "\n", "\r\n"),
				TextColor:     colText,
				Font:          Font{Family: "Microsoft YaHei UI", PointSize: 10, Bold: true},
			},
			Composite{
				MaxSize:  Size{Width: 10000, Height: 34},
				Layout:   HBox{MarginsZero: true, Spacing: 10},
				Children: buttons,
			},
		},
	}
	if err := dialog.Create(owner); err != nil {
		return walk.MsgBox(owner, title, msg, style)
	}
	applyDialogChrome(dlg)
	styleDarkEdit(te)
	dlg.Run()
	return result
}
