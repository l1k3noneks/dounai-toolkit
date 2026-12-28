package main

// 日志全文弹窗（v2.2.4）：双击任意页日志区弹出居中小窗，显示该页日志
// 全文。长行自动换行不截断（公网错误那种长报错看得全），文本可选中
// 复制，也可一键复制全部。滚轮滚动与全软件统一：临界阻尼弹簧
// （惯性+缓动、60fps、真实 dt），浮点行位置累积、整数行差逐帧
// 送 EM_LINESCROLL，而不是一格跳三行。

import (
	"strings"
	"sync"
	"time"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
)

func (a *App) pageLogTitle() string {
	switch a.page {
	case pageParse:
		return "视频解析日志"
	case pageVocal:
		return "人声分离日志"
	case pageCompress:
		return "视频压缩日志"
	case pageInterp:
		return "视频补帧日志"
	default:
		return "音乐转换日志"
	}
}

// showLogDialog 弹出当前页日志全文（模态居中）。
func (a *App) showLogDialog() {
	lines := a.logLinesForPage()
	text := strings.Join(lines, "\r\n")
	if text == "" {
		text = "暂无日志"
	}
	var dlg *walk.Dialog
	var te *walk.TextEdit
	var copyBtn *darkButton
	copyBtn = newDarkButton("复制全部", func() {
		if err := walk.Clipboard().SetText(strings.Join(lines, "\n")); err == nil {
			copyBtn.setText("已复制 ✓")
		}
	})

	// 平滑滚动状态：浮点行位置/目标/速度走统一弹簧物理，
	// 已发送整数行与浮点位置的差逐帧补送，小数余量不丢不跳。
	var mu sync.Mutex
	pos, target, vel := 0.0, 0.0, 0.0
	sent := 0
	animating := false
	lastStep := time.Now()
	startAnim := func() {
		mu.Lock()
		if animating {
			mu.Unlock()
			return
		}
		animating = true
		lastStep = time.Now()
		mu.Unlock()
		go func() {
			t := time.NewTicker(16 * time.Millisecond)
			defer t.Stop()
			for range t.C {
				done := false
				dlg.Synchronize(func() {
					mu.Lock()
					defer mu.Unlock()
					now := time.Now()
					dt := now.Sub(lastStep).Seconds()
					lastStep = now
					var settled bool
					pos, vel, settled = stepScrollPhysics(pos, vel, target, dt)
					want := int(pos + 0.5)
					if pos < 0 {
						want = int(pos - 0.5)
					}
					if want != sent {
						win.SendMessage(te.Handle(), win.EM_LINESCROLL, 0, uintptr(want-sent))
						sent = want
					}
					if settled {
						animating = false
						done = true
					}
				})
				if done {
					return
				}
			}
		}()
	}
	dialog := Dialog{
		AssignTo: &dlg,
		Icon:     dounaiIconProp(),
		Title:    a.pageLogTitle(),
		// 与赞赏弹窗同理：MinSize/MaxSize 锁定尺寸，防 walk 按内容收缩
		Size:       Size{Width: 760, Height: 540},
		MinSize:    Size{Width: 760, Height: 540},
		MaxSize:    Size{Width: 760, Height: 540},
		Layout:     VBox{Margins: Margins{Left: 14, Top: 14, Right: 14, Bottom: 14}, Spacing: 10},
		Background: SolidColorBrush{Color: colPanel},
		Children: []Widget{
			TextEdit{
				StretchFactor: 100,
				AssignTo:      &te,
				ReadOnly:      true,
				VScroll:       true,
				Text:          text,
				TextColor:     colText,
				Font:          Font{Family: "Microsoft YaHei UI", PointSize: 10, Bold: true},
			},
			Composite{
				MaxSize: Size{Width: 10000, Height: 34},
				Layout:  HBox{MarginsZero: true, Spacing: 10},
				Children: []Widget{
					HSpacer{},
					copyBtn.widget(),
					newDarkButton("关闭", func() { dlg.Close(0) }).widget(),
				},
			},
		},
	}
	if err := dialog.Create(a.mw); err != nil {
		return
	}
	applyDialogChrome(dlg)
	styleDarkEdit(te)
	// 打开先滚到底看最新；滚轮拦截做平滑动画（原生一格跳三行太生硬）
	te.SetTextSelection(len([]rune(text)), len([]rune(text)))
	te.ScrollToCaret()
	te.MouseWheel().Attach(func(x, y int, button walk.MouseButton) {
		delta := walk.MouseWheelEventDelta(button)
		mu.Lock()
		target -= float64(delta) / 120 * 3 // 一格三行，弹簧摊到多帧
		mu.Unlock()
		startAnim()
	})
	dlg.Run()
}
