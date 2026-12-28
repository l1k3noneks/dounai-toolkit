package main

// 系统托盘（v2.2.4）：运行时右下角托盘图标，左键恢复窗口，右键菜单
// 打开主界面/退出。设置「关闭主面板」选最小化到托盘时点 X 只隐藏，
// 后台任务（转换/分离/压缩/补帧）继续；托盘退出真正退出并清理子进程。
// 图标为透明底豆奶小人（大头版，小尺寸清晰），内嵌 PNG。

import (
	"bytes"
	_ "embed"
	"image"
	"image/color"
	_ "image/png"
	"time"

	"github.com/lxn/walk"
	"github.com/lxn/win"
)

//go:embed assets/dounai-tray.png
var dounaiTrayPNG []byte

// trayIconImage 返回内嵌的透明底豆奶小人图标（64×64 大头版）；
// 解码失败时退回程序生成的黑红音符图，保证托盘一定有图标。
func trayIconImage() image.Image {
	if img, _, err := image.Decode(bytes.NewReader(dounaiTrayPNG)); err == nil {
		return img
	}
	return trayFallbackImage()
}

// trayFallbackImage 生成 64×64 黑底红音符图标（圆角方块+音符头/杆/旗）。
func trayFallbackImage() image.Image {
	const n = 64
	img := image.NewRGBA(image.Rect(0, 0, n, n))
	bg := color.RGBA{0x0D, 0x0F, 0x14, 0xFF}
	red := color.RGBA{0xE5, 0x48, 0x4D, 0xFF}
	// 圆角方块底
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			// 圆角半径 12
			dx, dy := 0, 0
			if x < 12 {
				dx = 12 - x
			} else if x >= n-12 {
				dx = x - (n - 13)
			}
			if y < 12 {
				dy = 12 - y
			} else if y >= n-12 {
				dy = y - (n - 13)
			}
			if dx*dx+dy*dy <= 12*12 {
				img.Set(x, y, bg)
			}
		}
	}
	// 音符头（椭圆）
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			ex := float64(x-24) / 11
			ey := float64(y-46) / 8
			if ex*ex+ey*ey <= 1 {
				img.Set(x, y, red)
			}
		}
	}
	// 音符杆
	for y := 14; y <= 46; y++ {
		for x := 33; x <= 37; x++ {
			img.Set(x, y, red)
		}
	}
	// 音符旗（斜三角）
	for y := 14; y <= 30; y++ {
		w := (y - 14) * 12 / 16
		for x := 38; x <= 38+w; x++ {
			if x < n {
				img.Set(x, y, red)
			}
		}
	}
	return img
}

func closePanelText(toTray bool) string {
	if toTray {
		return "最小化到系统托盘"
	}
	return "退出软件"
}

// setupTray 创建托盘图标与右键菜单（主窗口创建后、Run 前调用）。
func (a *App) setupTray() {
	ni, err := walk.NewNotifyIcon(a.mw)
	if err != nil {
		return // 托盘不可用不影响主功能；关闭行为退回退出
	}
	a.trayIcon = ni
	if icon, err := walk.NewIconFromImage(trayIconImage()); err == nil {
		_ = ni.SetIcon(icon)
	}
	_ = ni.SetToolTip(appName)
	openAct := walk.NewAction()
	_ = openAct.SetText("打开主界面")
	openAct.Triggered().Attach(func() { a.restoreFromTray() })
	exitAct := walk.NewAction()
	_ = exitAct.SetText("退出")
	exitAct.Triggered().Attach(func() { a.quitApp() })
	_ = ni.ContextMenu().Actions().Add(openAct)
	_ = ni.ContextMenu().Actions().Add(exitAct)
	// 左键（单击/双击都会触发 MouseDown）恢复窗口
	ni.MouseDown().Attach(func(x, y int, button walk.MouseButton) {
		if button == walk.LeftButton {
			a.restoreFromTray()
		}
	})
	_ = ni.SetVisible(true)
	// 状态提示：每秒刷新托盘 tooltip（处理中）
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for range t.C {
			if a.mw == nil {
				return
			}
			a.mw.Synchronize(func() { a.updateTrayTooltip() })
		}
	}()
}

func (a *App) updateTrayTooltip() {
	if a.trayIcon == nil {
		return
	}
	tip := appName
	switch {
	case a.converting || a.parsing || a.separating || a.compressing || a.interping:
		tip = appName + " · 处理中"
	}
	if tip != a.lastTrayTip {
		a.lastTrayTip = tip
		_ = a.trayIcon.SetToolTip(tip)
	}
}

// restoreFromTray 从托盘恢复主窗口（单实例唤起也走这里）。
func (a *App) restoreFromTray() {
	if a.mw == nil {
		return
	}
	hwnd := a.mw.Handle()
	if win.IsIconic(hwnd) {
		win.ShowWindow(hwnd, win.SW_RESTORE)
	}
	a.mw.Show()
	// 非最小化走 SW_SHOW：托盘隐藏时若窗口是最大化状态，
	// SW_RESTORE 会把它缩回普通大小（bringWindowToFront 内区分）。
	bringWindowToFront(hwnd)
	a.invalidate()
}

// hideToTray 隐藏到托盘（后台任务继续），首次给气泡提示。
func (a *App) hideToTray() {
	a.mw.Hide()
	if a.trayIcon != nil && !a.trayHintShown {
		a.trayHintShown = true
		_ = a.trayIcon.ShowInfo(appName,
			"已最小化到系统托盘，后台任务继续运行。左键点托盘图标恢复，右键可退出。")
	}
}

// quitApp 真正退出：取消处理任务、去托盘图标、关主窗。
func (a *App) quitApp() {
	a.forceQuit = true
	if a.vocalCancel != nil {
		a.vocalCancel()
	}
	if a.compressCancel != nil {
		a.compressCancel()
	}
	if a.trayIcon != nil {
		_ = a.trayIcon.SetVisible(false)
		_ = a.trayIcon.Dispose()
		a.trayIcon = nil
	}
	a.mw.Close()
}
