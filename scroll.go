package main

// 统一滚动系统：所有可滚动区（各页参数栏/列表、日志、设置窗）共用一套 WinUI/ALH 式滚动——滚轮只改目标，
// 滚轮一格=视口高×5%×系统行数，250ms WinUI 缓动到位
// （起步即达速、末段减速、无回弹无长尾），拖滑块 1:1 跟手、
// 松手惯性衰减滑行；上下边缘 64px 长纸条渐变保留。
//
// 位置整数吸附（输入框闪跳根治）：旧版浮点亚像素位置用世界
// 变换平移绘制，GDI 文字在小数偏移下 hinting 逐帧变化，
// 框/按钮（整数布局）与标签/假框文字（亚像素）相对位置也
// 逐帧错动，看着就是文字大小/粗细闪烁、框内文字跳。现在
// 每帧位置取整，全部内容同一整数偏移绘制，舍弃亚像素平滑
// 换稳定；250ms 缓动仍在，只是步进为整数像素。
//
// 根因备忘：WM_MOUSEWHEEL 的 lParam 是屏幕坐标（与 WM_MOUSEMOVE 的客户区
// 坐标不同），walk 原样透传。旧代码拿屏幕 x 与客户区 navW+paramW 比较，
// 窗口不在屏幕左上角时人声分离参数栏的命中判断永远失败（全屏/最大化时
// 窗口原点≈0 才正常）。这里统一先 ScreenToClient 再分发。
// 旧代码也没有任何滚动条拖动实现，滚动条只是画出来的。

import (
	"math"
	"syscall"
	"time"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"
)

// scrollArea 一个可滚动区：视口矩形 + 内容总高 + 当前滚动值读写。
type scrollArea struct {
	id       string
	view     walk.Rectangle
	contentH int
	get      func() int
	set      func(int)
	// thumbX 滚动条滑块左边缘 x（与各页已有绘制位置对齐）；-1 表示不画新滑块
	thumbX int
	// step 每格滚轮（120 delta）滚动像素
	step int
	// bg 视口底色，上下边缘渐变消失淡到此色
	bg walk.Color
	// fadeInset 渐变带横向内缩（日志框圆角边框，避免方角盖住面板）；
	// 纵向绝不内缩：渐变带上下边必须与视口边严丝合缝，否则缝隙里
	// 露出未遮住的内容（2026-12-28 共享确认条上方 8px 缝真机指出）。
	fadeInset int
}

func (ar scrollArea) maxScroll() int {
	m := ar.contentH - ar.view.Height
	if m < 0 {
		return 0
	}
	return m
}

func clampScrollVal(v, max int) int {
	if v > max {
		return max
	}
	if v < 0 {
		return 0
	}
	return v
}

// thumbGeom 滑块几何：高与顶 y。maxScroll<=0 时 ok=false（不画/不可拖）。
func thumbGeom(view walk.Rectangle, contentH, scroll int) (thumbY, thumbH int, ok bool) {
	max := contentH - view.Height
	if max <= 0 || view.Height <= 0 {
		return 0, 0, false
	}
	thumbH = view.Height * view.Height / contentH
	if thumbH < 30 {
		thumbH = 30
	}
	if thumbH > view.Height {
		thumbH = view.Height
	}
	scroll = clampScrollVal(scroll, max)
	thumbY = view.Y + (view.Height-thumbH)*scroll/max
	return thumbY, thumbH, true
}

// scrollFromThumbY 拖动时由滑块顶 y 反算滚动值。
func scrollFromThumbY(view walk.Rectangle, contentH, thumbH, thumbY int) int {
	max := contentH - view.Height
	if max <= 0 || view.Height-thumbH <= 0 {
		return 0
	}
	return clampScrollVal((thumbY-view.Y)*max/(view.Height-thumbH), max)
}

// ---- WinUI ScrollViewer 默认滚动行为（ALH 全用默认 ScrollViewer，
// 无自定义参数；以下按 WinUI 实测行为抄参数，不抄代码）----
//
//	滚轮一格 = 视口高 × 5% × 系统滚轮行数（SPI_GETWHEELSCROLLLINES，
//	默认 3 行 => 一格 15% 视口）；轨道点击/翻页 = 一个视口；
//	滚轮动画约 250ms 缓动收尾（起步即达速、末段减速，无加速
//	迟滞、无回弹过冲）；拖滑块 1:1 跟手，松手惯性衰减滑行。
const (
	wheelAnimDur   = 250 * time.Millisecond // 滚轮/翻页动画时长
	inertiaAnimDur = 350 * time.Millisecond // 松手惯性滑行时长
)

// winuiEase WinUI 默认关键帧缓动 cubic-bezier(0.41,0.52, 0,0.94)：
// 起步速度约 1.27 倍平均速度，末段平滑减速到 0，单调不回弹。
func winuiEase(t float64) float64 {
	if t <= 0 {
		return 0
	}
	if t >= 1 {
		return 1
	}
	// 二分求贝塞尔参数 u 使 x(u)=t
	lo, hi := 0.0, 1.0
	for i := 0; i < 24; i++ {
		u := (lo + hi) / 2
		x := 3*(1-u)*(1-u)*u*0.41 + 3*(1-u)*u*u*0 + u*u*u
		if x < t {
			lo = u
		} else {
			hi = u
		}
	}
	u := (lo + hi) / 2
	return 3*(1-u)*(1-u)*u*0.52 + 3*(1-u)*u*u*0.94 + u*u*u
}

// scrollAnimPos 有限时长缓动动画位置：from->to，dur 内 winuiEase
// 到位即停（无长尾拖沓）。返回位置与是否完成。
func scrollAnimPos(from, to float64, start time.Time, dur time.Duration, now time.Time) (float64, bool) {
	if dur <= 0 {
		return to, true
	}
	t := float64(now.Sub(start)) / float64(dur)
	if t >= 1 {
		return to, true
	}
	if t < 0 {
		t = 0
	}
	return from + (to-from)*winuiEase(t), false
}

var user32SystemParametersInfo = syscall.NewLazyDLL("user32.dll").NewProc("SystemParametersInfoW")

// wheelScrollLines 系统滚轮行数设置（默认 3）；
// 返回 -1 表示「一次滚动一屏」。
func wheelScrollLines() int {
	var lines uint32 = 3
	r, _, _ := user32SystemParametersInfo.Call(0x0068, 0, uintptr(unsafe.Pointer(&lines)), 0) // SPI_GETWHEELSCROLLLINES
	if r == 0 {
		return 3
	}
	if lines == 0xFFFFFFFF { // WHEEL_PAGESCROLL
		return -1
	}
	if lines == 0 {
		return 0
	}
	if lines > 20 {
		return 20
	}
	return int(lines)
}

// wheelStepPx 滚轮一格像素：视口高 × 5% × 系统行数（WinUI 默认）。
func wheelStepPx(viewH int) float64 {
	if viewH <= 0 {
		return 0
	}
	lines := wheelScrollLines()
	if lines < 0 {
		return float64(viewH)
	}
	return float64(viewH) * 0.05 * float64(lines)
}

// stepScrollPhysics 指数衰减跟随（日志弹窗行滚动用）：速度与剩余
// 距离成正比，起步即达速、平滑减速，tau=80ms，约 250ms 到 96%。
func stepScrollPhysics(pos, vel, target, dt float64) (float64, float64, bool) {
	if dt <= 0 {
		dt = 1.0 / 60
	}
	if dt > 0.05 {
		dt = 0.05
	}
	next := target - (target-pos)*math.Exp(-dt/0.08)
	if math.Abs(target-next) < 0.02 {
		return target, 0, true
	}
	return next, (target - next) / 0.08, false
}

// easeScrollStep 单步近似（测试/兼容）。
func easeScrollStep(cur, target float64) float64 {
	next, _, _ := stepScrollPhysics(cur, 0, target, 1.0/60)
	return next
}

// scrollKey 浮点位置/目标的键：同 id 在不同页是不同滚动区（如 list）。
func (a *App) scrollKey(id string) string {
	return string(rune('a'+a.page)) + "/" + id
}

// scrollPosOf 当前浮点位置；无记录或与整数值脱节（外部重置/钳制）时
// 以整数值为准重新同步。
func (a *App) scrollPosOf(ar scrollArea) float64 {
	if a.scrollPos == nil {
		a.scrollPos = map[string]float64{}
	}
	key := a.scrollKey(ar.id)
	pos, ok := a.scrollPos[key]
	if !ok || math.Abs(pos-float64(ar.get())) > 1.01 {
		pos = float64(ar.get())
		a.scrollPos[key] = pos
		if a.scrollVel != nil {
			delete(a.scrollVel, key) // 外部重置/钳制后旧惯性作废
		}
		return pos
	}
	return math.Round(pos) // 整数吸附，绘制永不带小数偏移
}

func (a *App) setScrollPos(ar scrollArea, pos float64) {
	if a.scrollPos == nil {
		a.scrollPos = map[string]float64{}
	}
	a.scrollPos[a.scrollKey(ar.id)] = pos
}

func (a *App) scrollVelOf(ar scrollArea) float64 {
	if a.scrollVel == nil {
		return 0
	}
	return a.scrollVel[a.scrollKey(ar.id)]
}

func (a *App) setScrollVel(ar scrollArea, vel float64) {
	if a.scrollVel == nil {
		a.scrollVel = map[string]float64{}
	}
	a.scrollVel[a.scrollKey(ar.id)] = vel
}

// scrollFracOf 浮点位置相对整数绘制值的亚像素偏移（-0.5..0.5）。
// 整数值是 round(pos)，偏移必须是 pos-intVal：旧写法 pos-floor(pos)
// 在 pos 跨过 .5 时整数先跳 +1、小数又叠加，总偏移先冲过头再回退，
// 文字每帧上下晃（用户真机指出）。与整数值脱节时为 0。
func scrollFracOf(pos float64, intVal int) float64 {
	if math.Abs(pos-float64(intVal)) > 1.01 {
		return 0
	}
	return pos - float64(intVal)
}

// withScrollFrac 滚动内容绘制入口（签名保留兼容各调用点）：
// 整数吸附后不再做亚像素世界变换，内容按整数布局直绘，
// 文字 hinting 逐帧恒定，框/UI/文本不大小闪烁。
func (a *App) withScrollFrac(c *walk.Canvas, id string, intVal int, fn func()) {
	fn()
}

// withFracOffset 同上（设置弹窗等独立滚动区复用）：整数直绘。
func withFracOffset(c *walk.Canvas, frac float64, fn func()) {
	fn()
}

// wheelTarget 滚轮一格后的新目标（钳制在范围内）。
func wheelTarget(curTarget float64, delta int, step float64, max int) float64 {
	t := curTarget - float64(delta)/120*step
	if t > float64(max) {
		t = float64(max)
	}
	if t < 0 {
		t = 0
	}
	return t
}

func (a *App) scrollTarget(ar scrollArea) float64 {
	if a.scrollTargets == nil {
		a.scrollTargets = map[string]float64{}
	}
	if t, ok := a.scrollTargets[a.scrollKey(ar.id)]; ok {
		return t
	}
	return a.scrollPosOf(ar)
}

func (a *App) setScrollTarget(ar scrollArea, t float64) {
	a.setScrollTargetDur(ar, t, wheelAnimDur)
}

// setScrollTargetDur 设定滚动目标并从当前位置起一段有限时长缓动
// （连滚时从当前帧位置重定向，位置连续不跳、速度随剩余距离走）。
func (a *App) setScrollTargetDur(ar scrollArea, t float64, dur time.Duration) {
	// 各 map 独立初始化：scrollTarget() 可能已单独建好 scrollTargets，
	// 旧写法只在它为 nil 时连带建动画 map，首次滚轮给 nil map 赋值
	// panic 闪退（2026-12-28 真机两次）。
	if a.scrollTargets == nil {
		a.scrollTargets = map[string]float64{}
	}
	if a.scrollAnimFrom == nil {
		a.scrollAnimFrom = map[string]float64{}
	}
	if a.scrollAnimStart == nil {
		a.scrollAnimStart = map[string]time.Time{}
	}
	if a.scrollAnimDur == nil {
		a.scrollAnimDur = map[string]time.Duration{}
	}
	max := float64(ar.maxScroll())
	if t > max {
		t = max
	}
	if t < 0 {
		t = 0
	}
	key := a.scrollKey(ar.id)
	a.scrollAnimFrom[key] = math.Round(a.scrollPosOf(ar))
	a.scrollAnimStart[key] = time.Now()
	a.scrollAnimDur[key] = dur
	a.scrollTargets[key] = t
}

// scrollAnimating 是否有滚动动画在进行（供 16ms ticker 判断要不要醒）。
func (a *App) scrollAnimating() bool {
	if a.dragScrollID != "" {
		return false // 拖动直接跟手，不走动画
	}
	for id, t := range a.scrollTargets {
		_ = id
		_ = t
		return true // 有目标就让 ticker 进来检查，步进时自清理
	}
	return false
}

// stepScrollAnim ticker 每拍调用（UI 线程）：按 250ms WinUI 缓动
// 推进所有滚动区并重绘对应区；到位即停清理，无长尾。
func (a *App) stepScrollAnim() {
	if len(a.scrollTargets) == 0 || a.cw == nil {
		return
	}
	now := time.Now()
	b := a.cw.Bounds()
	l := a.computeLayout(b.Width, b.Height)
	areas := a.scrollAreas(l)
	for _, ar := range areas {
		key := a.scrollKey(ar.id)
		t, ok := a.scrollTargets[key]
		if !ok {
			continue
		}
		max := float64(ar.maxScroll())
		if t > max {
			t = max
		}
		if t < 0 {
			t = 0
		}
		from, hasFrom := a.scrollAnimFrom[key]
		if !hasFrom {
			from = a.scrollPosOf(ar)
		}
		next, done := scrollAnimPos(from, t, a.scrollAnimStart[key], a.scrollAnimDur[key], now)
		if done {
			next = t
		}
		next = math.Round(next) // 整数吸附：框/UI/文本同帧同位不闪
		if next < 0 {
			next = 0
		}
		if next > max {
			next = max
		}
		a.setScrollPos(ar, next)
		ar.set(int(next))
		if done {
			delete(a.scrollTargets, key)
			delete(a.scrollAnimFrom, key)
			delete(a.scrollAnimStart, key)
			delete(a.scrollAnimDur, key)
			delete(a.scrollVel, key)
		}
		a.invalidateRect(ar.view)
	}
	// 已不在当前页的残留目标直接清掉，避免 ticker 空转
	if len(a.scrollTargets) > 0 {
		alive := map[string]bool{}
		for _, ar := range areas {
			alive[a.scrollKey(ar.id)] = true
		}
		for id := range a.scrollTargets {
			if !alive[id] {
				delete(a.scrollTargets, id)
				delete(a.scrollAnimFrom, id)
				delete(a.scrollAnimStart, id)
				delete(a.scrollAnimDur, id)
				delete(a.scrollVel, id)
			}
		}
	}
}

// logLinesForPage 当前页日志行（设置页无日志）。
func (a *App) logLinesForPage() []string {
	switch a.page {
	case pageParse:
		return a.parseLogLines
	case pageVocal:
		return a.vocalLogLines
	case pageCompress:
		return a.compressLogLines
	case pageInterp:
		return a.interpLogLines
	case pageSettings:
		return nil
	default:
		return a.logLines
	}
}

const logLineH = 16

// logScrollMax 日志可滚动像素（内容高 - 视口高）。
func (a *App) logScrollMax(viewH int) int {
	m := len(a.logLinesForPage())*logLineH - (viewH - 12)
	if m < 0 {
		return 0
	}
	return m
}

// logScrollVal 当前日志滚动（跟随模式下恒为底部）。
func (a *App) logScrollVal(viewH int) int {
	max := a.logScrollMax(viewH)
	if a.logFollow == nil || a.logFollow[a.page] {
		return max
	}
	return clampScrollVal(a.logScrollPx[a.page], max)
}

func (a *App) setLogScrollVal(viewH, v int) {
	if a.logScrollPx == nil {
		a.logScrollPx = map[int]int{}
	}
	if a.logFollow == nil {
		a.logFollow = map[int]bool{}
	}
	max := a.logScrollMax(viewH)
	v = clampScrollVal(v, max)
	a.logScrollPx[a.page] = v
	a.logFollow[a.page] = v >= max // 滚到底恢复自动跟随新日志
}

// scrollAreas 当前页全部可滚动区（优先级从高到低：日志 > 参数栏 > 列表/板块）。
func (a *App) scrollAreas(l layout) []scrollArea {
	contentH := l.h - statusH
	var areas []scrollArea
	// 日志区（设置页无）
	if a.page != pageSettings && l.logRect.Height > 0 {
		view := l.logRect
		areas = append(areas, scrollArea{
			id: "log", view: view,
			contentH: len(a.logLinesForPage())*logLineH + 12,
			get:      func() int { return a.logScrollVal(view.Height) },
			set:      func(v int) { a.setLogScrollVal(view.Height, v) },
			thumbX:   view.X + view.Width - 6,
			step:     logLineH*3 + 6,
			bg:       colBg, fadeInset: 3,
		})
	}
	switch a.page {
	case pageSettings:
		areas = append(areas, scrollArea{
			id: "settings", view: rect(navW, 40, l.w-navW, contentH-40),
			contentH: a.settingsContentH() - 40,
			get:      func() int { return a.settingsScroll },
			set:      func(v int) { a.settingsScroll = v },
			thumbX:   l.w - 8,
			step:     72,
			bg:       colBg,
		})
	case pageVocal:
		areas = append(areas, scrollArea{
			id: "vocalParam", view: rect(navW, 12, paramW, l.paramViewH),
			contentH: vocalRowsHeight(a.vocalRows()),
			get:      func() int { return a.vocalParamScroll },
			set:      func(v int) { a.vocalParamScroll = v },
			thumbX:   navW + 14 + (paramW - 28) + 5,
			step:     72,
			bg:       colPanel,
		})
	case pageCompress:
		areas = append(areas, scrollArea{
			id: "compressParam", view: rect(navW, 0, paramW, contentH),
			contentH: compressParamContentH,
			get:      func() int { return a.compressParamScroll },
			set:      func(v int) { a.compressParamScroll = v },
			thumbX:   navW + paramW - 8,
			step:     72,
			bg:       colPanel,
		})
	case pageInterp:
		areas = append(areas, scrollArea{
			id: "interpParam", view: rect(navW, 0, paramW, contentH),
			contentH: interpParamContentH,
			get:      func() int { return a.interpParamScroll },
			set:      func(v int) { a.interpParamScroll = v },
			thumbX:   navW + paramW - 8,
			step:     72,
			bg:       colPanel,
		})
	}
	// 队列列表（设置页无队列）
	if a.page != pageSettings && l.listRect.Height > 0 {
		lr := l.listRect
		var get func() int
		var set func(int)
		var count int
		switch a.page {
		case pageParse:
			count = len(a.parseItems)
			get = func() int { return a.parseScroll }
			set = func(v int) { a.parseScroll = v }
		case pageVocal:
			count = len(a.vocalItems)
			get = func() int { return a.vocalScroll }
			set = func(v int) { a.vocalScroll = v }
		case pageCompress:
			count = len(a.compressItems)
			get = func() int { return a.compressScroll }
			set = func(v int) { a.compressScroll = v }
		case pageInterp:
			count = len(a.interpItems)
			get = func() int { return a.interpScroll }
			set = func(v int) { a.interpScroll = v }
		default:
			count = len(a.items)
			get = func() int { return a.scrollPx }
			set = func(v int) { a.scrollPx = v }
		}
		areas = append(areas, scrollArea{
			id: "list", view: lr,
			contentH: count * (rowH + rowGap),
			get:      get, set: set,
			thumbX: lr.X + lr.Width - 4,
			step:   (rowH+rowGap)*2 + 12,
			bg:     colBg,
		})
	}
	return areas
}

// buttonClipView 按钮绘制时需要裁剪到的滚动视口（第二返回值 false
// 表示不裁剪、正常绘制）。只有真正装按钮的滚动区（参数栏/设置/
// 共享板块）才参与裁剪；日志区与队列列表区里没有按钮，绝不能
// 拿它们裁按钮——参数栏按钮全在日志框上方、工具栏按钮全在列表
// 上方，旧写法只判横向重叠就把它们裁成空矩形，六个板块的
// 「开始」按钮连同添加/浏览/开关一起消失（2026-12-28 真机事故）。
// 与视口纵向不重叠的按钮也不裁：滚出视口的按钮布局阶段已不
// 生成，剩下的都是固定按钮（人声分离底部开始按钮、共享确认条、
// 工具栏），必须正常画。共享浮层按钮盖在内容之上，同样不裁。
func buttonClipView(btn button, areas []scrollArea) (walk.Rectangle, bool) {
	for _, ar := range areas {
		switch ar.id {
		case "settings", "vocalParam", "compressParam", "interpParam":
		default:
			continue // log / list 区没有按钮，不裁
		}
		v := ar.view
		if btn.rect.X+btn.rect.Width <= v.X || btn.rect.X >= v.X+v.Width {
			continue
		}
		if btn.rect.Y+btn.rect.Height <= v.Y || btn.rect.Y >= v.Y+v.Height {
			continue // 纵向不重叠：固定按钮或已由布局排除，不裁
		}
		if btn.rect.Y >= v.Y && btn.rect.Y+btn.rect.Height <= v.Y+v.Height {
			continue // 完整在视口内，不用裁
		}
		return v, true // 部分滚出边缘：裁到视口内配合渐变
	}
	return walk.Rectangle{}, false
}

// onMouseWheel 统一滚轮入口：x,y 为屏幕坐标（WM_MOUSEWHEEL 原始值），
// 先转客户区再按悬停区域分发；原生单行输入框的滚轮也转发到这里。
func (a *App) onMouseWheel(screenX, screenY, delta int) {
	if a.dropdown.open {
		a.closeDropdown()
		return
	}
	pt := win.POINT{X: int32(screenX), Y: int32(screenY)}
	if !win.ScreenToClient(a.cw.Handle(), &pt) {
		return
	}
	x, y := int(pt.X), int(pt.Y)
	b := a.cw.Bounds()
	l := a.computeLayout(b.Width, b.Height)
	for _, ar := range a.scrollAreas(l) {
		v := ar.view
		if x < v.X || x >= v.X+v.Width || y < v.Y || y >= v.Y+v.Height {
			continue
		}
		if ar.maxScroll() <= 0 {
			return // 悬停区不可滚动时不穿透到其他区
		}
		cur := a.scrollTarget(ar)
		a.setScrollTarget(ar, wheelTarget(cur, delta, wheelStepPx(ar.view.Height), ar.maxScroll()))
		return
	}
	// 悬停在参数栏空白处（非日志/非可滚动参数）时，滚当前页列表，
	// 保持旧习惯；导航区不滚动。
	if x >= navW && a.page != pageSettings {
		for _, ar := range a.scrollAreas(l) {
			if ar.id == "list" && ar.maxScroll() > 0 {
				cur := a.scrollTarget(ar)
				a.setScrollTarget(ar, wheelTarget(cur, delta, wheelStepPx(ar.view.Height), ar.maxScroll()))
			}
		}
	}
}

// scrollThumbHit 命中滚动条（滑块或轨道，命中带宽放宽到 14px 好拖）。
// 返回区域与是否点在滑块上。
func (a *App) scrollThumbHit(l layout, x, y int) (scrollArea, bool, bool) {
	for _, ar := range a.scrollAreas(l) {
		thumbY, thumbH, ok := thumbGeom(ar.view, ar.contentH, ar.get())
		if !ok {
			continue
		}
		if x < ar.thumbX-6 || x > ar.thumbX+8 || y < ar.view.Y || y >= ar.view.Y+ar.view.Height {
			continue
		}
		return ar, y >= thumbY && y < thumbY+thumbH, true
	}
	return scrollArea{}, false, false
}

// scrollDragStart onMouseDown 调用：点中滚动条则开始拖动（点轨道先跳一页），
// 返回 true 表示吞掉这次点击。
func (a *App) scrollDragStart(l layout, x, y int) bool {
	ar, onThumb, hit := a.scrollThumbHit(l, x, y)
	if !hit {
		return false
	}
	thumbY, _, _ := thumbGeom(ar.view, ar.contentH, ar.get())
	if !onThumb {
		// 点轨道：向点击方向翻一整屏（WinUI 默认页滚动量=视口高），
		// 250ms 缓动过去；不进入拖动，避免松手再叠惯性窜动
		dir := 1
		if y < thumbY {
			dir = -1
		}
		a.setScrollTarget(ar, a.scrollTarget(ar)+float64(dir*ar.view.Height))
		return true
	}
	delete(a.scrollTargets, a.scrollKey(ar.id)) // 拖动跟手，取消动画目标
	delete(a.scrollVel, a.scrollKey(ar.id))
	a.dragScrollID = ar.id
	a.dragScrollKey = a.scrollKey(ar.id)
	a.dragScrollLastPos = float64(ar.get())
	a.dragScrollLastT = time.Now()
	a.dragScrollVel = 0
	a.dragGrabDY = y - thumbY
	win.SetCapture(a.cw.Handle())
	return true
}

// scrollDragMove 拖动中跟手（onMouseMove 调用），返回是否在拖滚动条。
func (a *App) scrollDragMove(x, y int) bool {
	if a.dragScrollID == "" {
		return false
	}
	b := a.cw.Bounds()
	l := a.computeLayout(b.Width, b.Height)
	for _, ar := range a.scrollAreas(l) {
		if ar.id != a.dragScrollID {
			continue
		}
		_, thumbH, ok := thumbGeom(ar.view, ar.contentH, ar.get())
		if !ok {
			return true
		}
		v := scrollFromThumbY(ar.view, ar.contentH, thumbH, y-a.dragGrabDY)
		ar.set(v)
		a.setScrollPos(ar, float64(v)) // 拖动跟手，浮点位置同步无亚像素残留
		// 采样拖动速度（指数平滑），松手后转成惯性继续滑
		now := time.Now()
		if dt := now.Sub(a.dragScrollLastT).Seconds(); dt > 0.001 {
			inst := (float64(v) - a.dragScrollLastPos) / dt
			a.dragScrollVel = a.dragScrollVel*0.65 + inst*0.35
			a.dragScrollLastPos = float64(v)
			a.dragScrollLastT = now
		}
		a.invalidateRect(ar.view)
		return true
	}
	return true
}

func (a *App) scrollDragEnd() bool {
	if a.dragScrollID == "" {
		return false
	}
	id, key, vel := a.dragScrollID, a.dragScrollKey, a.dragScrollVel
	a.dragScrollID = ""
	a.dragScrollKey = ""
	a.dragScrollVel = 0
	win.ReleaseCapture()
	// 松手惯性：拖动 1:1 跟手，松手按速度衰减滑行 350ms
	// （滑行距离=速度×0.22s，封顶 0.6 屏防窜），缓动收尾不回弹。
	if a.cw != nil && (vel > 60 || vel < -60) {
		b := a.cw.Bounds()
		l := a.computeLayout(b.Width, b.Height)
		for _, ar := range a.scrollAreas(l) {
			if ar.id == id && a.scrollKey(ar.id) == key {
				dist := vel * 0.22
				if cap := float64(ar.view.Height) * 0.6; dist > cap {
					dist = cap
				} else if dist < -cap {
					dist = -cap
				}
				a.setScrollTargetDur(ar, a.scrollPosOf(ar)+dist, inertiaAnimDur)
				break
			}
		}
	}
	return true
}

// paintScrollbars 补画统一系统新增的滑块（日志/设置/压缩参数栏）；
// 列表/人声参数栏/共享板块的滑块各页已画，不重复。
func (a *App) paintScrollbars(c *walk.Canvas, l layout) {
	for _, ar := range a.scrollAreas(l) {
		if ar.id != "log" && ar.id != "settings" && ar.id != "compressParam" && ar.id != "interpParam" {
			continue
		}
		thumbY, thumbH, ok := thumbGeom(ar.view, ar.contentH, ar.get())
		if !ok {
			continue
		}
		roundRect(c, colBorder, colBorder, rect(ar.thumbX, thumbY, 4, thumbH), 2)
	}
}

// ---------- 滚动边缘渐变消失 ----------

// scrollFadeH 上下边缘渐变带高度（逻辑像素）：加长到 64，
// 像手机拍长纸条——按钮先被渐变彻底遮住再消失，新进来的
// 渐渐显现，不凭空闪现（28px 时按钮比带还高，边缘硬切）。
const scrollFadeH = 64

// scrollFadeRamp 渐变强度随离边缘距离的爬升距离：离开边缘
// 12px 内强度就拉满，边缘处 alpha 恒为 1 彻底遮住内容。
const scrollFadeRamp = 12

// scrollFadeStrength 两侧渐变强度 0..1：没滚到头的一侧才渐变，
// 滚到顶上侧为 0（首项完整显示）、滚到底下侧为 0；
// 离边缘不足一带高时强度按距离平滑增减，不硬切。
func scrollFadeStrength(scroll float64, max int) (top, bottom float64) {
	if max <= 0 {
		return 0, 0
	}
	if scroll < 0 {
		scroll = 0
	}
	if scroll > float64(max) {
		scroll = float64(max)
	}
	top = math.Min(1, scroll/scrollFadeRamp)
	bottom = math.Min(1, (float64(max)-scroll)/scrollFadeRamp)
	return top, bottom
}

var (
	gdi32CreateDIBSection = syscall.NewLazyDLL("gdi32.dll").NewProc("CreateDIBSection")
	scrollFadeBmps        = map[scrollFadeKey]win.HBITMAP{}
)

type scrollFadeKey struct {
	col walk.Color
	top bool
	h   int32 // 物理像素高（随 DPI 变）
}

// scrollFadeBmp 1 列宽的预乘 alpha 渐变位图（缓存）：
// 顶带 alpha 从上到下 255->0，底带反之；颜色为视口底色。
func scrollFadeBmp(col walk.Color, top bool, physH int32) win.HBITMAP {
	if physH < 2 {
		return 0
	}
	key := scrollFadeKey{col, top, physH}
	if bmp, ok := scrollFadeBmps[key]; ok {
		return bmp
	}
	bmi := win.BITMAPINFO{}
	bmi.BmiHeader.BiSize = uint32(unsafe.Sizeof(bmi.BmiHeader))
	bmi.BmiHeader.BiWidth = 1
	bmi.BmiHeader.BiHeight = -physH // top-down
	bmi.BmiHeader.BiPlanes = 1
	bmi.BmiHeader.BiBitCount = 32
	var bits unsafe.Pointer
	bmp, _, _ := gdi32CreateDIBSection.Call(0, uintptr(unsafe.Pointer(&bmi)), 0,
		uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 || bits == nil {
		return 0
	}
	r, g, b := uint32(col)&0xFF, (uint32(col)>>8)&0xFF, (uint32(col)>>16)&0xFF
	px := unsafe.Slice((*uint32)(bits), physH)
	for i := int32(0); i < physH; i++ {
		t := float64(i) / float64(physH-1) // 0 顶 -> 1 底
		// smoothstep：边缘 alpha=1 彻底遮住，向内平滑降到 0，
		// 内容可见度随位置均匀增减，不在边缘附近突然冒出。
		u := t
		if top {
			u = 1 - t
		}
		a := u * u * (3 - 2*u)
		ai := uint32(a*255 + 0.5)
		px[i] = ai<<24 | (r*ai/255)<<16 | (g*ai/255)<<8 | (b * ai / 255)
	}
	scrollFadeBmps[key] = win.HBITMAP(bmp)
	return win.HBITMAP(bmp)
}

// scrollFadeRects 某滚动区上下渐变带矩形：顶带顶边=视口顶边、
// 底带底边=视口底边，纵向严丝合缝不留缝（fadeInset 只横向内缩
// 避开圆角边框）。边缘处位图 alpha=1，贴边即彻底遮严。
func scrollFadeRects(ar scrollArea) (top, bottom walk.Rectangle) {
	v := ar.view
	fh := scrollFadeH
	if fh > v.Height/2 {
		fh = v.Height / 2
	}
	if fh <= 0 {
		return walk.Rectangle{}, walk.Rectangle{}
	}
	x := v.X + ar.fadeInset
	w := v.Width - ar.fadeInset*2
	if ar.bg == colPanel {
		w-- // 不盖参数栏右侧分隔线
	}
	top = rect(x, v.Y, w, fh)
	bottom = rect(x, v.Y+v.Height-fh, w, fh)
	return top, bottom
}

// paintScrollEdgeFades 所有滚动区上下边缘渐变消失：内容滚到边缘时
// 渐渐淡到视口底色，不要硬切。滚动条之后由调用方重画保持清晰。
func (a *App) paintScrollEdgeFades(c *walk.Canvas, l layout) {
	defer func() { _ = recover() }()
	scale := float64(c.DPI()) / 96.0
	if scale <= 0 {
		scale = 1
	}
	physH := int32(scrollFadeH*scale + 0.5)
	for _, ar := range a.scrollAreas(l) {
		max := ar.maxScroll()
		topS, botS := scrollFadeStrength(a.scrollPosOf(ar), max)
		if topS <= 0.004 && botS <= 0.004 {
			continue
		}
		topR, botR := scrollFadeRects(ar)
		if topS > 0.004 && topR.Height > 0 {
			alphaBlendFadeBmp(c, scrollFadeBmp(ar.bg, true, physH), topR, topS, scale)
		}
		if botS > 0.004 && botR.Height > 0 {
			alphaBlendFadeBmp(c, scrollFadeBmp(ar.bg, false, physH), botR, botS, scale)
		}
	}
}

// alphaBlendFadeBmp 把渐变位图拉伸盖到矩形 r（逻辑单位），
// strength 作 SourceConstantAlpha 与位图自身 alpha 相乘。
func alphaBlendFadeBmp(c *walk.Canvas, bmp win.HBITMAP, r walk.Rectangle, strength, scale float64) {
	if bmp == 0 || r.Width <= 0 || r.Height <= 0 {
		return
	}
	hdc := c.HDC()
	memDC, _, _ := gdi32CreateCompatibleDC.Call(uintptr(hdc))
	if memDC == 0 {
		return
	}
	defer gdi32DeleteDC.Call(memDC)
	old, _, _ := gdi32SelectObject.Call(memDC, uintptr(bmp))
	defer gdi32SelectObject.Call(memDC, old)
	// BLENDFUNCTION{AC_SRC_OVER, 0, SourceConstantAlpha, AC_SRC_ALPHA=1}
	var bf [4]byte
	bf[2] = uint8(strength*255 + 0.5)
	bf[3] = 1
	physH := int32(scrollFadeH*scale + 0.5)
	// 物理坐标按左右/上下边缘分别取整再相减：旧写法位置与尺寸
	// 各自取整，非整数 DPI 下底边可能差 1 物理像素留缝透内容。
	dx := int32(float64(r.X)*scale + 0.5)
	dy := int32(float64(r.Y)*scale + 0.5)
	dw := int32(float64(r.X+r.Width)*scale+0.5) - dx
	dh := int32(float64(r.Y+r.Height)*scale+0.5) - dy
	if dw <= 0 || dh <= 0 {
		return
	}
	msimg32AlphaBlend.Call(uintptr(hdc),
		uintptr(dx), uintptr(dy), uintptr(dw), uintptr(dh),
		memDC, 0, 0, 1, uintptr(physH),
		uintptr(*(*uint32)(unsafe.Pointer(&bf))))
}
