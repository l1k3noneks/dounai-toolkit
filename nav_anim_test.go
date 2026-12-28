package main

import (
	"math"
	"testing"
	"time"

	"github.com/lxn/walk"
)

func TestNavAnimDuration(t *testing.T) {
	if navAnimDur != 260*time.Millisecond {
		t.Fatalf("导航动效时长应约260ms, got %v", navAnimDur)
	}
}

func TestEaseInOutSlowFastSlow(t *testing.T) {
	if easeInOutCubic(0) != 0 || easeInOutCubic(1) != 1 || easeInOutCubic(0.5) != 0.5 {
		t.Fatal("端点/中点不对")
	}
	// 慢-快-慢：前 10% 时间只走 <2% 路程，中段速度最快
	if easeInOutCubic(0.1) > 0.02 {
		t.Fatalf("起步应慢, got %v", easeInOutCubic(0.1))
	}
	if easeInOutCubic(0.9) < 0.98 {
		t.Fatalf("收尾应慢, got %v", easeInOutCubic(0.9))
	}
	prev := 0.0
	for i := 1; i <= 20; i++ {
		v := easeInOutCubic(float64(i) / 20)
		if v < prev {
			t.Fatal("应单调递增")
		}
		prev = v
	}
}

func TestNavFrameStretchUp(t *testing.T) {
	from := rect(8, 204, 164, 40) // 视频压缩
	to := rect(8, 160, 164, 40)   // 人声分离（上一板块）
	if r := navFrameRect(from, to, 0); r != from {
		t.Fatalf("t=0 应为起始框, got %+v", r)
	}
	if r := navFrameRect(from, to, 1); r != to {
		t.Fatalf("t=1 应为目标框, got %+v", r)
	}
	// 前缘（上边）先动：t=0.2 上边已上移，下边几乎未动，框拉长
	q := navFrameRect(from, to, 0.2)
	if q.Y >= from.Y-2 {
		t.Fatalf("上边应先出发, got y=%d", q.Y)
	}
	if bot := q.Y + q.Height; bot < from.Y+from.Height-2 {
		t.Fatalf("下边应延迟跟上, got bot=%d", bot)
	}
	if q.Height <= 40 {
		t.Fatalf("中途应拉长, got h=%d", q.Height)
	}
	// t=0.4 上边拉伸到目标板块文字中间（中心 y=180）附近
	if r := navFrameRect(from, to, 0.4); r.Y < 176 || r.Y > 184 {
		t.Fatalf("t=0.4 上边应在目标文字中间附近, got y=%d", r.Y)
	}
	// 中点拉得最长（约 68），之后下边收缩跟上、高度回落
	mid := navFrameRect(from, to, 0.5)
	if mid.Height < 60 || mid.Height > 76 {
		t.Fatalf("中点应拉长到约68, got h=%d", mid.Height)
	}
	late := navFrameRect(from, to, 0.8)
	if late.Height >= mid.Height || late.Height <= 40 {
		t.Fatalf("后半程应收缩但未完全恢复, got h=%d", late.Height)
	}
	if late.Y != to.Y {
		t.Fatalf("后半程上边应已到达目标, got y=%d", late.Y)
	}
}

func TestNavFrameStretchDown(t *testing.T) {
	from := rect(8, 160, 164, 40) // 人声分离
	to := rect(8, 204, 164, 40)   // 视频压缩（下一板块）
	// 前缘（下边）先动：t=0.2 下边已下移，上边几乎未动
	q := navFrameRect(from, to, 0.2)
	if bot := q.Y + q.Height; bot <= from.Y+from.Height+2 {
		t.Fatalf("下边应先出发, got bot=%d", bot)
	}
	if q.Y > from.Y+2 {
		t.Fatalf("上边应延迟跟上, got y=%d", q.Y)
	}
	if q.Height <= 40 {
		t.Fatalf("中途应拉长, got h=%d", q.Height)
	}
	mid := navFrameRect(from, to, 0.5)
	if mid.Height < 60 || mid.Height > 76 {
		t.Fatalf("中点应拉长到约68, got h=%d", mid.Height)
	}
	late := navFrameRect(from, to, 0.8)
	if bot := late.Y + late.Height; bot != to.Y+to.Height {
		t.Fatalf("后半程下边应已到达目标, got bot=%d", bot)
	}
	if r := navFrameRect(from, to, 1); r != to {
		t.Fatalf("t=1 应恢复目标框, got %+v", r)
	}
}

func TestNavFrameStretchCrossAndSettings(t *testing.T) {
	// 跨多个板块：视频补帧 -> 音乐转换，拉伸更长
	from := rect(8, 248, 164, 40)
	to := rect(8, 72, 164, 40)
	mid := navFrameRect(from, to, 0.5)
	if mid.Height < 120 {
		t.Fatalf("跨板块中点拉伸应更长, got h=%d", mid.Height)
	}
	// 设置是禁区：红框不滑下去（switchPage 进设置改原地淡出，
	// toRect=fromRect），这里只验淡出/淡入 alpha 与标题浮起。
	// 连点承接：从拉伸中间态反向瞄准，起点不跳变
	midState := navFrameRect(from, to, 0.5)
	if r := navFrameRect(midState, from, 0); r != midState {
		t.Fatalf("连点起点应承接中间态, got %+v want %+v", r, midState)
	}
	if r := navFrameRect(midState, from, 1); r != from {
		t.Fatalf("连点终点应为新目标, got %+v", r)
	}
}

func TestNavCrossfadeAlpha(t *testing.T) {
	// 旧界面 1 -> 0，新界面 (1-alpha) 显现，中点各半交叉溶解
	if navCrossfadeAlpha(0) != 1 || navCrossfadeAlpha(1) != 0 {
		t.Fatal("两端应旧全显/旧全隐")
	}
	if a := navCrossfadeAlpha(0.5); math.Abs(a-0.5) > 1e-9 {
		t.Fatalf("中点两界面应各半, got %v", a)
	}
	prev := 1.0
	for i := 1; i <= 20; i++ {
		a := navCrossfadeAlpha(float64(i) / 20)
		if a > prev {
			t.Fatal("旧界面透明度应单调递减")
		}
		if a < 0 || a > 1 {
			t.Fatalf("alpha 越界 %v", a)
		}
		prev = a
	}
	// 慢-快-慢：起步旧界面淡得慢
	if a := navCrossfadeAlpha(0.1); a < 0.98 {
		t.Fatalf("起步应慢, got %v", a)
	}
	_ = walk.Rectangle{}
}

func TestNavFrameFadeSettingsAndLift(t *testing.T) {
	// 进设置：红框约100ms极快淡出，之后保持0；滑动模式恒1
	if a := navFrameAlpha(navModeFadeOut, 0); a != 1 {
		t.Fatalf("淡出起点应1, got %v", a)
	}
	if a := navFrameAlpha(navModeFadeOut, 0.5); a != 0 {
		t.Fatalf("淡出半程后应0, got %v", a)
	}
	if a := navFrameAlpha(navModeFadeIn, 0); a != 0 {
		t.Fatalf("淡入起点应0, got %v", a)
	}
	if a := navFrameAlpha(navModeFadeIn, 0.5); a != 1 {
		t.Fatalf("淡入半程后应1, got %v", a)
	}
	if a := navFrameAlpha(navModeSlide, 0.5); a != 1 {
		t.Fatalf("滑动模式红框应恒1, got %v", a)
	}
	// 标题浮起：目标升、原板块落，中点各半；进/出设置同步极快
	if l := navLift(navModeSlide, 0.5, true, false); l != 0.5 {
		t.Fatalf("目标标题中点浮起应0.5, got %v", l)
	}
	if l := navLift(navModeSlide, 0.5, false, true); l != 0.5 {
		t.Fatalf("原标题中点应落到0.5, got %v", l)
	}
	if l := navLift(navModeSlide, 1, true, false); l != 1 {
		t.Fatalf("目标标题终点应浮满, got %v", l)
	}
	if l := navLift(navModeFadeOut, 0.5, false, true); l != 0 {
		t.Fatalf("进设置原标题应落回, got %v", l)
	}
	if l := navLift(navModeFadeIn, 0.5, true, false); l != 1 {
		t.Fatalf("出设置目标标题应浮满, got %v", l)
	}
	if l := navLift(navModeSlide, 0.5, false, false); l != 0 {
		t.Fatalf("无关板块标题不应浮起, got %v", l)
	}
}

func TestNavFrameFloatContinuous(t *testing.T) {
	// 红框浮点矩形 60fps 采样：逐帧位移连续（相邻帧步长差极小），
	// 不整数跳格；选中标题无持续漂浮（wiggle 已删，静止不动）。
	from := rect(10, 100, 160, 38)
	to := rect(10, 144, 160, 38)
	_, prevY, _, _ := navFrameRectF(from, to, 0)
	prevStep := 0.0
	for i := 1; i <= 16; i++ {
		_, y, _, _ := navFrameRectF(from, to, float64(i)/16)
		step := y - prevY
		if i > 1 && math.Abs(step-prevStep) > 1.2 {
			t.Fatalf("红框逐帧步长不连续 step=%v prev=%v", step, prevStep)
		}
		prevY, prevStep = y, step
	}
}

func TestSmootherStepLift(t *testing.T) {
	if smootherStep(0) != 0 || smootherStep(1) != 1 || smootherStep(0.5) != 0.5 {
		t.Fatal("smootherStep 端点/中点不对")
	}
	// 两端速度趋近 0，浮起和落回都不会突然起步/停住。
	if d := smootherStep(0.01); d > 0.00002 {
		t.Fatalf("浮起起步应极平滑, got %v", d)
	}
	if d := 1 - smootherStep(0.99); d > 0.00002 {
		t.Fatalf("浮起收尾应极平滑, got %v", d)
	}
	prev := 0.0
	for i := 1; i <= 60; i++ {
		v := smootherStep(float64(i) / 60)
		if v < prev {
			t.Fatal("smootherStep 应单调递增")
		}
		prev = v
	}
}

// TestHideAllNativeEditsClearsEditing 板块切换动画开始隐藏全部
// 原生框并结束编辑（假框随界面交替渐变，不浮在旧界面上）。
func TestHideAllNativeEditsClearsEditing(t *testing.T) {
	a := &App{editingEdit: "compressW", editClipID: "compressW"}
	a.hideAllNativeEdits()
	if a.editingEdit != "" {
		t.Fatalf("editingEdit=%q want 空", a.editingEdit)
	}
}
