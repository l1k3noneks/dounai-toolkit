package main

import "testing"

// TestResponsiveWidths 栏宽随窗口收拢/扩张单调变化且钳制。
func TestResponsiveWidths(t *testing.T) {
	if n, p := responsiveWidths(1400); n != 180 || p != 322 {
		t.Fatalf("宽窗=%d/%d want 180/322", n, p)
	}
	if n, p := responsiveWidths(840); n != 148 || p != 272 {
		t.Fatalf("窄窗=%d/%d want 148/272", n, p)
	}
	if n, p := responsiveWidths(640); n != 148 || p != 272 {
		t.Fatalf("极窄钳制=%d/%d want 148/272", n, p)
	}
	prevN, prevP := 0, 0
	for w := 840; w <= 1200; w += 20 {
		n, p := responsiveWidths(w)
		if n < prevN || p < prevP {
			t.Fatalf("w=%d 栏宽回退 %d/%d", w, n, p)
		}
		if cw := w - (n + p + 14) - 14; cw < 380 {
			t.Fatalf("w=%d 画布过窄 cw=%d", w, cw)
		}
		prevN, prevP = n, p
	}
}

// TestAllPagesButtonsInBounds 各页在窄/中/宽窗口下按钮不溢出窗口。
func TestAllPagesButtonsInBounds(t *testing.T) {
	pages := []int{pageConvert, pageParse, pageVocal, pageCompress, pageInterp}
	for _, w := range []int{840, 920, 1060, 1400} {
		for _, pg := range pages {
			a := &App{page: pg}
			l := a.computeLayout(w, 620)
			for _, b := range l.buttons {
				r := b.rect
				if r.Width < 0 || r.X < 0 || r.X+r.Width > w {
					t.Errorf("w=%d page=%d 按钮 %s 溢出 %v", w, pg, b.id, r)
				}
			}
			if l.outDirRect.Width > 0 && l.outDirRect.X+l.outDirRect.Width > w {
				t.Errorf("w=%d page=%d 输出路径框溢出 %v", w, pg, l.outDirRect)
			}
		}
	}
	// 恢复全尺寸栏宽，避免影响其他用例
	navW, paramW = responsiveWidths(1400)
}

// TestDescTextHWrap 描述文字窄宽换行增高、宽窗单行。
func TestDescTextHWrap(t *testing.T) {
	s := "内置组件随包更新；下载多源切换+断点续传+哈希校验"
	if h := descTextH(s, 600); h != 16 {
		t.Fatalf("宽窗 descH=%d want 16", h)
	}
	if h := descTextH(s, 220); h < 32 {
		t.Fatalf("窄窗 descH=%d want >=32（下行显示）", h)
	}
	if descTextH("短", 220) != 16 {
		t.Fatal("短描述应单行")
	}
	row := settingRow{label: "x", hint: s, btnID: "b"}
	if settingRowH(row, 400) <= settingRowH(row, 900) {
		t.Fatal("设置行高应随收拢增高绑定")
	}
}
