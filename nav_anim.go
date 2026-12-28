package main

// 导航切换动效：点击左侧板块时，红色选中框像橡皮筋一样拉伸过去，
// 慢-快-慢（ease-in-out）：朝目标方向的前缘（点上面板块是上边、
// 点下面板块是下边）先出发把框拉长，后缘延迟跟上收缩，
// 到达目标时恢复原尺寸。滑动的同时右侧两个界面交替渐变（交叉溶解）：
// 切换瞬间把旧界面右侧截成离屏位图，新界面在下层正常绘制，
// 旧图逐帧 AlphaBlend 淡出，中点两界面各半透明叠加，
// 不再经过只剩背景底色的空档。
// 连点/快速切换：以当前红框插值位置为起点重新瞄准新目标，
// 并截取当前混合画面作旧图承接，不跳变、不卡死。
// 原生输入框动画期间隐藏，动画结束后再显示。

import (
	"syscall"
	"time"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"
)

const navAnimDur = 260 * time.Millisecond

// navFrameFadeDur 红框进/出设置页时的极快渐变时长：左下按钮区
// （作者 ID 下面开始）是禁区，红框绝不滑下去——点设置时在原
// 板块极快淡出，再点板块标题时在目标板块极快淡入（用户规则）。
const navFrameFadeDur = 100 * time.Millisecond

// 红框动画模式
const (
	navModeSlide   = iota // 板块间拉伸滑动
	navModeFadeOut        // 进设置：原地极快淡出
	navModeFadeIn         // 出设置：目标板块极快淡入
)

// navAnimState 一次导航切换动画的状态。
type navAnimState struct {
	active   bool
	toPage   int
	start    time.Time
	mode     int
	fromPage int
	fromRect walk.Rectangle // 起始框（可能是上一次动画的中间位置）
	toRect   walk.Rectangle
	// 旧界面右侧离屏快照（物理像素），交叉溶解时盖在新界面上淡出；
	// 截取失败为 0，降级为只有红框动效、内容直接切换。
	snapBmp win.HBITMAP
	snapW   int32
	snapH   int32
}

// easeInOutCubic 慢-快-慢。
func easeInOutCubic(t float64) float64 {
	if t < 0 {
		t = 0
	}
	if t > 1 {
		t = 1
	}
	if t < 0.5 {
		return 4 * t * t * t
	}
	u := -2*t + 2
	return 1 - u*u*u/2
}

// navEdgePhase 单条边的进度：前缘用前 78% 时间走完全程，
// 后缘延迟 22% 再用 78% 时间跟上，两条边各自慢-快-慢。
// 这样中途框被拉长（前缘已接近目标、后缘还在原地附近），
// 后半程后缘收缩跟上，最终恢复原尺寸。跨多个板块距离更大、
// 拉伸更长，公式不变。
func navEdgePhase(t float64, leading bool) float64 {
	if leading {
		return easeInOutCubic(t / 0.78)
	}
	return easeInOutCubic((t - 0.22) / 0.78)
}

// navFrameRect 给定进度 t（0..1 原始时间比）算红框矩形（拉伸式）：
// 上下边独立插值，方向决定哪条边是前缘——目标在上方则上边先动、
// 下边后跟；目标在下方则下边先动、上边后跟。宽度微收 4%。
// 连点时 from 可能是拉伸中间态，仍从当前矩形出发不跳变。
func navFrameRect(from, to walk.Rectangle, t float64) walk.Rectangle {
	x, y, w, h := navFrameRectF(from, to, t)
	return rect(int(x+0.5), int(y+0.5), int(w+0.5), int(h+0.5))
}

// navFrameRectF 红框浮点矩形：绘制用亚像素坐标，60fps 逐帧连续
// 推进不整数跳格（整数矩形每帧步进忽 2 忽 4px，像像素游戏抽）。
func navFrameRectF(from, to walk.Rectangle, t float64) (x, y, w, h float64) {
	if t <= 0 {
		return float64(from.X), float64(from.Y), float64(from.Width), float64(from.Height)
	}
	if t >= 1 {
		return float64(to.X), float64(to.Y), float64(to.Width), float64(to.Height)
	}
	fromCy := float64(from.Y) + float64(from.Height)/2
	toCy := float64(to.Y) + float64(to.Height)/2
	topLead := toCy < fromCy // 往上点：上边是前缘；往下点：下边是前缘
	topT := navEdgePhase(t, topLead)
	botT := navEdgePhase(t, !topLead)
	top := lerpF(float64(from.Y), float64(to.Y), topT)
	bot := lerpF(float64(from.Y+from.Height), float64(to.Y+to.Height), botT)
	e := easeInOutCubic(t)
	cx := lerpF(float64(from.X)+float64(from.Width)/2, float64(to.X)+float64(to.Width)/2, e)
	w = lerpF(float64(from.Width), float64(to.Width), e) * (1 - 0.04*navStretch(t))
	return cx - w/2, top, w, bot - top
}

// navStretch 拉伸程度 0..1：两端 0，中点 1（宽度微收用）。
func navStretch(t float64) float64 {
	if t <= 0 || t >= 1 {
		return 0
	}
	d := navEdgePhase(t, true) - navEdgePhase(t, false)
	if d > 1 {
		d = 1
	}
	return d
}

// navCrossfadeAlpha 交叉溶解中旧界面的不透明度：1 -> 0 慢-快-慢，
// 新界面在下层以 (1-alpha) 显现，中点两界面各半。与红框滑动同步。
func navCrossfadeAlpha(t float64) float64 {
	return 1 - easeInOutCubic(t)
}

// navFrameAlpha 红框不透明度：滑动模式恒 1；进设置前 100ms
// 极快淡出到 0；出设置前 100ms 极快淡入到 1。t 为总进度 0..1。
func navFrameAlpha(mode int, t float64) float64 {
	frac := float64(navFrameFadeDur) / float64(navAnimDur)
	switch mode {
	case navModeFadeOut:
		return 1 - easeInOutCubic(t/frac)
	case navModeFadeIn:
		return easeInOutCubic(t / frac)
	}
	return 1
}

func lerpF(a, b, t float64) float64 { return a + (b-a)*t }

// navRectForPage 当前窗口尺寸下某页导航按钮的矩形（红框目标位）。
func (a *App) navRectForPage(page int) (walk.Rectangle, bool) {
	id := map[int]string{
		pageConvert: "navConvert", pageParse: "navParse", pageVocal: "navVocal",
		pageCompress: "navCompress", pageInterp: "navInterp",
		pageSettings: "settings",
	}[page]
	if id == "" || a.cw == nil {
		return walk.Rectangle{}, false
	}
	b := a.cw.Bounds()
	l := a.computeLayout(b.Width, b.Height)
	for _, btn := range l.buttons {
		if btn.id == id {
			return btn.rect, true
		}
	}
	return walk.Rectangle{}, false
}

// navAnimProgress 当前动画原始进度 0..1（未激活返回 1）。
func (a *App) navAnimProgress(now time.Time) float64 {
	if !a.navAnim.active {
		return 1
	}
	t := float64(now.Sub(a.navAnim.start)) / float64(navAnimDur)
	if t < 0 {
		t = 0
	}
	if t > 1 {
		t = 1
	}
	return t
}

// switchPage 带动效切换板块。已在目标页且无动画时无操作；
// 动画中连点其他板块则从当前框位置/透明度重新瞄准。
func (a *App) switchPage(to int) {
	now := time.Now()
	if a.navAnim.active && a.navAnim.toPage == to {
		return
	}
	if !a.navAnim.active && a.page == to {
		return
	}
	toRect, ok := a.navRectForPage(to)
	if !ok {
		a.hideAllNativeEdits()
		a.applyPage(to) // 拿不到布局（窗口未就绪）直接切，不卡
		return
	}
	var fromRect walk.Rectangle
	if a.navAnim.active {
		fromRect = navFrameRect(a.navAnim.fromRect, a.navAnim.toRect, a.navAnimProgress(now))
	} else {
		fromRect, _ = a.navRectForPage(a.page)
	}
	// 左下按钮区是禁区：进设置红框原地极快淡出（不滑下去），
	// 出设置在目标板块极快淡入；右侧内容两种情况都交替渐变。
	mode := navModeSlide
	if to == pageSettings {
		mode = navModeFadeOut
		toRect = fromRect
	} else if a.page == pageSettings {
		mode = navModeFadeIn
		fromRect = toRect
	}
	a.closeDropdown()
	// 先截旧界面（连点时截到的是当前混合画面，天然承接），再切新页
	// 在下层绘制；旧快照盖在上面逐帧淡出即交叉溶解。
	fromPage := a.page
	// 先截旧界面（编辑中的原生框也如实入镜、随快照淡出），
	// 随即隐藏全部原生框：动画期间只有画布假框在快照下层
	// 随新界面渐变，原生框不浮在上面；连点同理。
	snapBmp, snapW, snapH := a.captureNavSnapshot()
	a.releaseNavSnapshot()
	a.hideAllNativeEdits()
	a.applyPage(to)
	a.navAnim = navAnimState{
		active: true, toPage: to, start: now, mode: mode, fromPage: fromPage,
		fromRect: fromRect, toRect: toRect,
		snapBmp: snapBmp, snapW: snapW, snapH: snapH,
	}
	a.hoverRow = -1
	a.invalidate()
}

// applyPage 真正切到目标页并做该页的进入副作用（动画开始即调用，
// 新页在旧快照下层绘制并随旧图淡出显现）。
func (a *App) applyPage(to int) {
	a.page = to
	a.hoverRow = -1
	switch to {
	case pageVocal:
		a.refreshVocalModels()
	case pageSettings:
		if a.gpuNames == nil {
			a.gpuNames = detectGPUs()
		}
	}
}

// stepNavAnim 60 帧时钟每拍调用：推进交叉溶解、结束释放快照、全程重绘。
func (a *App) stepNavAnim() {
	if !a.navAnim.active {
		return
	}
	if a.navAnimProgress(time.Now()) >= 1 {
		a.navAnim.active = false
		a.releaseNavSnapshot()
	}
	a.invalidate()
}

// captureNavSnapshot 把当前右侧界面（导航右侧整幅，含状态栏）截成
// 离屏位图（物理像素）。从屏幕 DC 按客户区屏幕坐标截：画布带
// WS_CLIPSIBLINGS，截窗口 DC 会在原生输入框位置留洞，截屏幕才是
// 用户眼里的旧界面原样。失败返回 0，调用方降级为无交叉溶解。
func (a *App) captureNavSnapshot() (win.HBITMAP, int32, int32) {
	if a.cw == nil || !a.cw.Visible() {
		return 0, 0, 0
	}
	b := a.cw.Bounds()
	if b.Width <= navW || b.Height < 200 {
		return 0, 0, 0
	}
	scale := float64(a.cw.DPI()) / 96.0
	if scale <= 0 {
		scale = 1
	}
	px := int32(float64(navW)*scale + 0.5)
	pw := int32(float64(b.Width-navW)*scale + 0.5)
	ph := int32(float64(b.Height)*scale + 0.5)
	if pw <= 0 || ph <= 0 {
		return 0, 0, 0
	}
	origin := win.POINT{}
	if !win.ClientToScreen(a.cw.Handle(), &origin) {
		return 0, 0, 0
	}
	hdc := win.GetDC(0) // 屏幕 DC
	if hdc == 0 {
		return 0, 0, 0
	}
	defer win.ReleaseDC(0, hdc)
	memDC, _, _ := gdi32CreateCompatibleDC.Call(uintptr(hdc))
	if memDC == 0 {
		return 0, 0, 0
	}
	defer gdi32DeleteDC.Call(memDC)
	bmp, _, _ := gdi32CreateCompatibleBmp.Call(uintptr(hdc), uintptr(pw), uintptr(ph))
	if bmp == 0 {
		return 0, 0, 0
	}
	old, _, _ := gdi32SelectObject.Call(memDC, bmp)
	ok := win.BitBlt(win.HDC(memDC), 0, 0, pw, ph, hdc, origin.X+px, origin.Y, win.SRCCOPY)
	gdi32SelectObject.Call(memDC, old)
	if !ok {
		win.DeleteObject(win.HGDIOBJ(bmp))
		return 0, 0, 0
	}
	return win.HBITMAP(bmp), pw, ph
}

// releaseNavSnapshot 释放旧界面快照位图。
func (a *App) releaseNavSnapshot() {
	if a.navAnim.snapBmp != 0 {
		win.DeleteObject(win.HGDIOBJ(a.navAnim.snapBmp))
		a.navAnim.snapBmp = 0
		a.navAnim.snapW, a.navAnim.snapH = 0, 0
	}
}

// paintNavAnimFrame 在导航按钮文字之下画滑动中的红框。
func (a *App) paintNavAnimFrame(c *walk.Canvas) {
	if !a.navAnim.active {
		return
	}
	t := a.navAnimProgress(time.Now())
	x, y, w, h := navFrameRectF(a.navAnim.fromRect, a.navAnim.toRect, t)
	paintNavHighlightAlphaF(c, x, y, w, h, navFrameAlpha(a.navAnim.mode, t))
}

// paintNavCrossfade 交叉溶解层：旧界面快照以 navCrossfadeAlpha
// 盖在已绘制的新界面右侧上淡出，中点两界面各半透明叠加。
// 每帧一次整幅 AlphaBlend，60 帧不卡；快照缺失时静默跳过。
func (a *App) paintNavCrossfade(c *walk.Canvas, w, h int) {
	if !a.navAnim.active || a.navAnim.snapBmp == 0 {
		return
	}
	alpha := navCrossfadeAlpha(a.navAnimProgress(time.Now()))
	if alpha <= 0.004 || w <= navW || h <= 0 {
		return
	}
	defer func() { _ = recover() }()
	hdc := c.HDC()
	memDC, _, _ := gdi32CreateCompatibleDC.Call(uintptr(hdc))
	if memDC == 0 {
		return
	}
	defer gdi32DeleteDC.Call(memDC)
	old, _, _ := gdi32SelectObject.Call(memDC, uintptr(a.navAnim.snapBmp))
	defer gdi32SelectObject.Call(memDC, old)

	scale := float64(c.DPI()) / 96.0
	x := int32(float64(navW)*scale + 0.5)
	dw := int32(float64(w-navW)*scale + 0.5)
	dh := int32(float64(h)*scale + 0.5)
	// BLENDFUNCTION{BlendOp=AC_SRC_OVER, BlendFlags=0, SourceConstantAlpha, AlphaFormat=0}
	var bf [4]byte
	bf[2] = uint8(alpha*255 + 0.5)
	msimg32AlphaBlend.Call(uintptr(hdc),
		uintptr(x), 0, uintptr(dw), uintptr(dh),
		memDC, 0, 0, uintptr(a.navAnim.snapW), uintptr(a.navAnim.snapH),
		uintptr(*(*uint32)(unsafe.Pointer(&bf))))
}

var (
	msimg32AlphaBlend        = syscall.NewLazyDLL("msimg32.dll").NewProc("AlphaBlend")
	gdi32CreateCompatibleDC  = syscall.NewLazyDLL("gdi32.dll").NewProc("CreateCompatibleDC")
	gdi32CreateCompatibleBmp = syscall.NewLazyDLL("gdi32.dll").NewProc("CreateCompatibleBitmap")
	gdi32SelectObject        = syscall.NewLazyDLL("gdi32.dll").NewProc("SelectObject")
	gdi32DeleteDC            = syscall.NewLazyDLL("gdi32.dll").NewProc("DeleteDC")
)

// smootherStep 五次平滑曲线：位置、速度、加速度在两端都连续收至 0，
// 标题浮起/落回没有起步或落点的一抽。
func smootherStep(t float64) float64 {
	if t < 0 {
		t = 0
	}
	if t > 1 {
		t = 1
	}
	return t * t * t * (t*(t*6-15) + 10)
}

// navLift 板块标题浮起量 0..1：选中平滑上浮、取消平滑落回，
// 与红框拉伸动效同步（进/出设置随红框极快渐变同步）。
func navLift(mode int, t float64, isTo, isFrom bool) float64 {
	frac := float64(navFrameFadeDur) / float64(navAnimDur)
	switch mode {
	case navModeFadeOut: // 进设置：原板块标题落回
		if isFrom {
			return 1 - smootherStep(t/frac)
		}
	case navModeFadeIn: // 出设置：目标板块标题浮起
		if isTo {
			return smootherStep(t / frac)
		}
	default:
		if isTo {
			return smootherStep(t)
		}
		if isFrom {
			return 1 - smootherStep(t)
		}
	}
	return 0
}
