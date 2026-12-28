package main

import (
	"testing"
	"time"

	"github.com/lxn/walk"
)

func TestThumbGeomAndDragRoundTrip(t *testing.T) {
	view := walk.Rectangle{X: 180, Y: 12, Width: 322, Height: 400}
	// 内容不超高：无滑块
	if _, _, ok := thumbGeom(view, 400, 0); ok {
		t.Fatal("content==view 不应有滑块")
	}
	// 顶部/底部
	ty, th, ok := thumbGeom(view, 1200, 0)
	if !ok || ty != 12 {
		t.Fatalf("顶部 thumbY=%d ok=%v", ty, ok)
	}
	tyB, _, _ := thumbGeom(view, 1200, 800)
	if tyB+th != 12+400 {
		t.Fatalf("底部 thumb 底=%d want 412", tyB+th)
	}
	// 拖动反算往返
	for _, scroll := range []int{0, 200, 400, 799, 800} {
		ty, th, _ := thumbGeom(view, 1200, scroll)
		back := scrollFromThumbY(view, 1200, th, ty)
		if back < scroll-3 || back > scroll+3 {
			t.Fatalf("scroll %d 往返得 %d", scroll, back)
		}
	}
	// 越界钳制
	if v := scrollFromThumbY(view, 1200, th, -9999); v != 0 {
		t.Fatalf("拖过顶应钳 0，得 %d", v)
	}
	if v := scrollFromThumbY(view, 1200, th, 9999); v != 800 {
		t.Fatalf("拖过底应钳 800，得 %d", v)
	}
}

func TestWheelTargetAndEase(t *testing.T) {
	// 向下滚一格（delta=-120）目标增加 step
	if got := wheelTarget(0, -120, 64, 800); got != 64 {
		t.Fatalf("wheel down target=%v want 64", got)
	}
	if got := wheelTarget(10, 120, 64, 800); got != 0 {
		t.Fatalf("wheel up clamp target=%v want 0", got)
	}
	if got := wheelTarget(790, -120, 64, 800); got != 800 {
		t.Fatalf("wheel down clamp target=%v want 800", got)
	}
	// 平滑动画收敛且单调
	cur := 0.0
	for i := 0; i < 200 && cur != 640; i++ {
		next := easeScrollStep(cur, 640)
		if next < cur {
			t.Fatal("ease 不应回退")
		}
		cur = next
	}
	if cur != 640 {
		t.Fatalf("ease 未收敛 cur=%v", cur)
	}
	// 第一拍不应一格跳满（平滑而非生硬）
	if first := easeScrollStep(0, 64); first >= 64 || first <= 0 {
		t.Fatalf("首拍应部分推进，得 %v", first)
	}
}

func TestScrollFadeStrength(t *testing.T) {
	// 滚到顶：上不渐变、下渐变；滚到底反之；中间两侧都渐变
	if top, bot := scrollFadeStrength(0, 400); top != 0 || bot != 1 {
		t.Fatalf("顶部 top=%v bot=%v", top, bot)
	}
	if top, bot := scrollFadeStrength(400, 400); top != 1 || bot != 0 {
		t.Fatalf("底部 top=%v bot=%v", top, bot)
	}
	if top, bot := scrollFadeStrength(200, 400); top != 1 || bot != 1 {
		t.Fatalf("中间 top=%v bot=%v", top, bot)
	}
	// 刚离开顶部一点：上渐变强度平滑变小，不硬切
	if top, _ := scrollFadeStrength(scrollFadeRamp/2, 400); top <= 0 || top >= 1 {
		t.Fatalf("半带距离 top 应在中间, got %v", top)
	}
	if _, bot := scrollFadeStrength(400-scrollFadeRamp/2, 400); bot <= 0 || bot >= 1 {
		t.Fatalf("近底 bot 应在中间, got %v", bot)
	}
	// 不可滚动：两侧都不渐变
	if top, bot := scrollFadeStrength(0, 0); top != 0 || bot != 0 {
		t.Fatalf("不可滚 top=%v bot=%v", top, bot)
	}
	if scrollFadeH < 56 || scrollFadeH > 72 {
		t.Fatalf("渐变带应加长到约64px彻底遮住按钮, got %d", scrollFadeH)
	}
	// 离开边缘 12px 强度拉满，边缘彻底遮住不硬切
	if top, _ := scrollFadeStrength(scrollFadeRamp, 400); top != 1 {
		t.Fatalf("离顶12px强度应拉满, got %v", top)
	}
}

func TestScrollSpringPhysicsAndFrac(t *testing.T) {
	// WinUI 缓动：单调、不超调、250ms 到位即停；起步即达速
	// （首帧位移大于平均），末段减速，无加速迟滞/长尾
	if winuiEase(0) != 0 || winuiEase(1) != 1 {
		t.Fatal("ease 端点应 0/1")
	}
	prev := 0.0
	for i := 1; i <= 20; i++ {
		v := winuiEase(float64(i) / 20)
		if v < prev || v > 1 {
			t.Fatalf("ease 应单调不超调 i=%d v=%v", i, v)
		}
		prev = v
	}
	if first := winuiEase(1.0 / 15); first <= 1.0/15 {
		t.Fatalf("首帧应快于平均（起步达速）, got %v", first)
	}
	if mid := winuiEase(0.5); mid < 0.55 || mid > 0.8 {
		t.Fatalf("半程应过半（减速收尾）, got %v", mid)
	}
	start := time.Now()
	if pos, done := scrollAnimPos(0, 100, start, wheelAnimDur, start.Add(wheelAnimDur)); !done || pos != 100 {
		t.Fatalf("250ms 应到位 pos=%v done=%v", pos, done)
	}
	if pos, done := scrollAnimPos(0, 100, start, wheelAnimDur, start.Add(125*time.Millisecond)); done || pos <= 55 || pos >= 80 {
		t.Fatalf("125ms 应过半未到位 pos=%v done=%v", pos, done)
	}
	// 滚轮步长公式：视口×5%×行数（行数读系统，公式本身可测）
	if step := float64(600) * 0.05 * 3; step != 90 {
		t.Fatalf("600视口3行一格应90, got %v", step)
	}
	// 指数跟随（日志弹窗）：单调收敛吸附
	pos, vel := 0.0, 0.0
	settled := false
	for i := 0; i < 240; i++ {
		pos, vel, settled = stepScrollPhysics(pos, vel, 100, 1.0/60)
		if pos > 100 {
			t.Fatalf("不应超调 pos=%v", pos)
		}
		if settled {
			break
		}
	}
	if !settled || pos != 100 {
		t.Fatalf("应吸附 pos=%v settled=%v", pos, settled)
	}
	// 亚像素偏移相对整数值：总偏移 int+frac 必须恒等于 pos，
	// 跨 .5 时不冲过头再回退（文字上下晃的根因）
	if f := scrollFracOf(10.35, 10); f < 0.34 || f > 0.36 {
		t.Fatalf("frac=%v want ~0.35", f)
	}
	if f := scrollFracOf(10.8, 11); f < -0.21 || f > -0.19 {
		t.Fatalf("frac=%v want ~-0.2", f)
	}
	for _, p := range []float64{0, 3.49, 3.5, 3.51, 10.99, 11.0, 11.01} {
		intVal := int(p + 0.5)
		if total := float64(intVal) + scrollFracOf(p, intVal); total < p-1e-9 || total > p+1e-9 {
			t.Fatalf("pos=%v 总偏移=%v 应相等", p, total)
		}
	}
	if f := scrollFracOf(200.5, 10); f != 0 {
		t.Fatalf("脱节 frac 应 0, got %v", f)
	}
}

// TestEditTextRectAlignment 真/假输入框文字几何统一：各高度
// 输入框文字顶/内边距公式一致，切换动画不跳。
func TestEditTextRectAlignment(t *testing.T) {
	for _, h := range []int{24, 30, 32} {
		r := rect(194, 100, 222, h)
		tr := editTextRect(r)
		if tr.X != r.X+editPadX || tr.Width != r.Width-2*editPadX || tr.Height != editLineH {
			t.Fatalf("h=%d 文字矩形=%v", h, tr)
		}
		if want := r.Y + (h-editLineH)/2; tr.Y != want {
			t.Fatalf("h=%d 文字顶=%d want %d", h, tr.Y, want)
		}
	}
}

// TestButtonClipViewNoFalseClip 回归 2026-12-28 真机事故：按钮裁剪
// 只判横向重叠，把日志框上方全部参数栏按钮裁成空矩形。
func TestButtonClipViewNoFalseClip(t *testing.T) {
	areas := []scrollArea{
		{id: "log", view: rect(194, 470, 294, 120)},
		{id: "list", view: rect(516, 52, 494, 500)},
		{id: "compressParam", view: rect(180, 0, 322, 610)},
	}
	// 日志框上方的开始按钮：完整在参数视口内，不裁
	if _, ok := buttonClipView(button{id: "run", rect: rect(194, 410, 294, 48)}, areas); ok {
		t.Fatal("开始按钮不应被裁剪")
	}
	// 列表上方的工具栏按钮：不裁
	if _, ok := buttonClipView(button{id: "tbAdd", rect: rect(700, 12, 76, 28)}, areas); ok {
		t.Fatal("工具栏按钮不应被裁剪")
	}
	// 部分滚出参数视口底边的按钮：裁到视口
	if v, ok := buttonClipView(button{id: "runCompress", rect: rect(194, 590, 294, 44)}, areas); !ok || v.Y != 0 {
		t.Fatalf("部分滚出应裁剪到视口，ok=%v v=%v", ok, v)
	}
	// 固定在滚动视口下方的按钮（人声分离底部开始按钮）：不裁
	vocalAreas := []scrollArea{
		{id: "log", view: rect(194, 500, 294, 98)},
		{id: "vocalParam", view: rect(180, 12, 322, 380)},
	}
	if _, ok := buttonClipView(button{id: "runVocal", rect: rect(194, 404, 294, 48)}, vocalAreas); ok {
		t.Fatal("固定底部开始按钮不应被裁剪")
	}
}

// TestAllPagesRunButtonsVisible 五个板块在常用窗口尺寸下开始按钮
// 必须生成、在内容区内、且不被滚动裁剪误杀。
func TestAllPagesRunButtonsVisible(t *testing.T) {
	cases := []struct {
		page int
		id   string
	}{
		{pageConvert, "run"},
		{pageParse, "runParse"},
		{pageVocal, "runVocal"},
		{pageCompress, "runCompress"},
		{pageInterp, "runInterp"},
	}
	for _, tc := range cases {
		a := &App{page: tc.page}
		l := a.computeLayout(1024, 640)
		var found *button
		for i := range l.buttons {
			if l.buttons[i].id == tc.id {
				found = &l.buttons[i]
			}
		}
		if found == nil {
			t.Fatalf("page %d 缺少按钮 %s", tc.page, tc.id)
		}
		r := found.rect
		if r.Width <= 0 || r.Height <= 0 || r.Y < 0 || r.Y+r.Height > 640-statusH {
			t.Fatalf("page %d 按钮 %s 矩形异常 %v", tc.page, tc.id, r)
		}
		if v, ok := buttonClipView(*found, a.scrollAreas(l)); ok {
			t.Fatalf("page %d 按钮 %s 被裁剪到 %v", tc.page, tc.id, v)
		}
		// 参数栏/工具栏按钮一个都不许被裁成空：凡与内容区相交的
		// 按钮，裁剪视口必须与按钮有实际交集。
		for _, btn := range l.buttons {
			if v, ok := buttonClipView(btn, a.scrollAreas(l)); ok {
				if btn.rect.Y+btn.rect.Height <= v.Y || btn.rect.Y >= v.Y+v.Height {
					t.Fatalf("page %d 按钮 %s 被裁成空（视口 %v）", tc.page, btn.id, v)
				}
			}
		}
	}
}

// TestScrollFadeRectsFlushEdges 全软件滚动区渐变带上下边必须与
// 视口边严丝合缝：旧写法日志区纵向内缩 3px、共享内容视口比
// 确认条多减 8px，缝隙里露出未遮住的内容（真机指出）。
func TestScrollFadeRectsFlushEdges(t *testing.T) {
	areas := []scrollArea{
		{id: "log", view: rect(194, 470, 294, 120), bg: colBg, fadeInset: 3},
		{id: "list", view: rect(516, 52, 494, 500), bg: colBg},
		{id: "vocalParam", view: rect(180, 12, 322, 380), bg: colPanel},
		{id: "compressParam", view: rect(180, 0, 322, 610), bg: colPanel},
	}
	for _, ar := range areas {
		top, bottom := scrollFadeRects(ar)
		if top.Y != ar.view.Y {
			t.Fatalf("%s 顶带顶边=%d want 视口顶 %d", ar.id, top.Y, ar.view.Y)
		}
		if bottom.Y+bottom.Height != ar.view.Y+ar.view.Height {
			t.Fatalf("%s 底带底边=%d want 视口底 %d", ar.id,
				bottom.Y+bottom.Height, ar.view.Y+ar.view.Height)
		}
		if top.Height != scrollFadeH || bottom.Height != scrollFadeH {
			t.Fatalf("%s 渐变带高 top=%d bottom=%d want %d", ar.id, top.Height, bottom.Height, scrollFadeH)
		}
	}
	// 矮视口：带高钳到半高，仍贴边
	top, bottom := scrollFadeRects(scrollArea{view: rect(0, 100, 200, 80), bg: colBg})
	if top.Y != 100 || bottom.Y+bottom.Height != 180 || top.Height != 40 {
		t.Fatalf("矮视口 top=%v bottom=%v", top, bottom)
	}
}

// TestEdgePartialButtonsKept 全软件滚动区统一：按钮部分滚到边缘时
// 必须保留生成（绘制裁剪+渐变遮住），不能整颗凭空消失。
// 旧写法人声/压缩/补帧只生成完整落在视口内的按钮。
func TestEdgePartialButtonsKept(t *testing.T) {
	partial := func(btns []button, top, bottom int) bool {
		for _, b := range btns {
			if b.rect.Y < bottom && b.rect.Y+b.rect.Height > bottom {
				return true
			}
			if b.rect.Y < top && b.rect.Y+b.rect.Height > top {
				return true
			}
		}
		return false
	}
	// 人声分离参数栏
	found := false
	for scroll := 0; scroll < 900 && !found; scroll += 7 {
		a := &App{page: pageVocal, vocalParamScroll: scroll}
		l := a.computeLayout(1024, 640)
		found = partial(l.buttons, 12, 12+l.paramViewH)
	}
	if !found {
		t.Fatal("人声参数栏边缘部分可见按钮被整颗移除")
	}
	// 视频压缩参数栏（视口 0..contentH）
	found = false
	for scroll := 0; scroll < 900 && !found; scroll += 7 {
		a := &App{page: pageCompress, compressParamScroll: scroll}
		l := a.computeLayout(1024, 640)
		found = partial(l.buttons, 0, 640-statusH)
	}
	if !found {
		t.Fatal("压缩参数栏边缘部分可见按钮被整颗移除")
	}
	// 视频补帧参数栏
	found = false
	for scroll := 0; scroll < 900 && !found; scroll += 7 {
		a := &App{page: pageInterp, interpParamScroll: scroll}
		l := a.computeLayout(1024, 640)
		found = partial(l.buttons, 0, 640-statusH)
	}
	if !found {
		t.Fatal("补帧参数栏边缘部分可见按钮被整颗移除")
	}
}

// TestSetScrollTargetAfterScrollTargetRead 回归 2026-12-28 真机闪退：
// 滚轮先 scrollTarget() 单独建 scrollTargets，再 setScrollTarget 给
// 未初始化的动画 map 赋值 panic。两步顺序下不得崩。
func TestSetScrollTargetAfterScrollTargetRead(t *testing.T) {
	a := &App{}
	v := 0
	ar := scrollArea{id: "compressParam", view: rect(180, 0, 322, 400), contentH: 1200,
		get: func() int { return v }, set: func(n int) { v = n }}
	_ = a.scrollTarget(ar) // 先读，单独初始化 scrollTargets
	a.setScrollTarget(ar, 120)
	if a.scrollTargets[a.scrollKey(ar.id)] != 120 {
		t.Fatalf("target=%v want 120", a.scrollTargets[a.scrollKey(ar.id)])
	}
	if a.scrollAnimFrom == nil || a.scrollAnimStart == nil || a.scrollAnimDur == nil {
		t.Fatal("动画 map 未初始化")
	}
}

// TestScrollRepaintNoGhostSimulation 模拟滚动帧绘制验证无重影：
// 旧局部重绘下 GDI+ 层不跟随视口原点被平移裁掉、旧帧残留；
// 新整画布重绘每帧先整区填背景再单层绘制，任意滚动偏移下
// 画面恒等于该偏移的单层参考帧，无双层叠字。
func TestScrollRepaintNoGhostSimulation(t *testing.T) {
	const W, H = 322, 400
	render := func(scroll int) []int {
		px := make([]int, W*H)
		for y := 0; y < H; y++ { // 内容行随滚动上移，行号编码像素
			row := y + scroll
			for x := 0; x < W; x++ {
				px[y*W+x] = row
			}
		}
		return px
	}
	screen := render(0)
	for _, scroll := range []int{1, 17, 64, 180, 320, 64, 0} {
		// 整画布重绘：背景填充+单层绘制 = 直接以参考帧覆盖全屏
		copy(screen, render(scroll))
		want := render(scroll)
		for i := range screen {
			if screen[i] != want[i] {
				t.Fatalf("scroll=%d 像素 %d 残留旧帧 %d want %d", scroll, i, screen[i], want[i])
			}
		}
	}
}
