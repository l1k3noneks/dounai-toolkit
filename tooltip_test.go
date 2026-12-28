package main

import "testing"

func fakeMeasure(s string) (int, int) {
	w := 0
	for _, r := range s {
		switch {
		case r == ' ':
			w += 3
		case r < 128:
			w += 6
		default:
			w += 11
		}
	}
	return w, 15
}

func TestTooltipExactlyWrapsText(t *testing.T) {
	l := layoutTooltipText("选好屏幕或窗口后确认开始", tooltipMaxW, tooltipPadX, tooltipPadY, tooltipRadius, fakeMeasure)
	if l.rect.Width != 12*11+tooltipPadX*2 || l.rect.Height != 15+tooltipPadY*2 || len(l.lines) != 1 {
		t.Fatalf("截图提示框应刚好包住文字，得 %+v lines=%v", l.rect, l.lines)
	}
	short := layoutTooltipText("麦克风", tooltipMaxW, tooltipPadX, tooltipPadY, tooltipRadius, fakeMeasure)
	if short.rect.Width != 3*11+tooltipPadX*2 {
		t.Fatalf("短提示不应有最小宽度，得 %d", short.rect.Width)
	}
}

func TestTooltipWrapsLongText(t *testing.T) {
	l := layoutTooltipText("组件未就绪，请重新解压完整包后再重试", tooltipMaxW, tooltipPadX, tooltipPadY, tooltipRadius, fakeMeasure)
	if len(l.lines) < 2 || l.rect.Width > tooltipMaxW {
		t.Fatalf("长提示应换行且不超最大宽，得 %+v %v", l.rect, l.lines)
	}
	for _, line := range l.lines {
		if w, _ := fakeMeasure(line); w > tooltipMaxW-tooltipPadX*2 {
			t.Fatalf("行超宽 %q %d", line, w)
		}
	}
	long := layoutTooltipText("abcdefghijklmnopqrstuvwxyz0123456789abcdefghijklmnopqrstuvwxyz", 120, tooltipPadX, tooltipPadY, tooltipRadius, fakeMeasure)
	if long.rect.Width > 120 || len(long.lines) < 2 {
		t.Fatalf("ASCII 长词应拆行，得 %+v %v", long.rect, long.lines)
	}
	multi := layoutTooltipText("第一行\n第二行", tooltipMaxW, tooltipPadX, tooltipPadY, tooltipRadius, fakeMeasure)
	if len(multi.lines) != 2 || multi.rect.Height != 2*15+tooltipPadY*2 {
		t.Fatalf("显式换行不对 %+v %v", multi.rect, multi.lines)
	}
}

func TestTooltipPlacementFlipsAtEdges(t *testing.T) {
	l := layoutTooltipText("选好屏幕或窗口后确认开始", tooltipMaxW, tooltipPadX, tooltipPadY, tooltipRadius, fakeMeasure)
	placed := placeTooltipAtMouse(l, 790, 590, 800, 600)
	if placed.rect.X+placed.rect.Width > 800-tooltipMargin || placed.rect.Y+placed.rect.Height > 600-tooltipMargin {
		t.Fatalf("靠边提示应翻转钳制，得 %+v", placed.rect)
	}
	if placed.rect.X >= 790 || placed.rect.Y >= 590 {
		t.Fatalf("靠右下应翻到鼠标左上方，得 %+v", placed.rect)
	}
}
