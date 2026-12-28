package main

import (
	"strings"
	"unicode"

	"github.com/lxn/walk"
)

// 全软件悬停提示统一走这里：先按实际字体测量文字，再用
// “文字尺寸 + 固定内边距”决定框大小。禁止再用字数估算、
// 最小宽度或固定高度，否则短提示会留一大圈空白，长提示
// 又可能被裁。Toast 也复用同一套测量/换行逻辑。

const (
	tooltipPadX    = 10
	tooltipPadY    = 7
	tooltipMaxW    = 320
	tooltipRadius  = 7
	tooltipMargin  = 8
	tooltipOffsetX = 14
	tooltipOffsetY = 18
)

type tooltipLayout struct {
	rect   walk.Rectangle
	lines  []string
	lineH  int
	padX   int
	padY   int
	radius int
}

type textMeasureFunc func(string) (width, height int)

var measureHeightCache = map[measureRunKey]int{}

// measureCanvasText 按 drawText 的实际绘制方式测量：ASCII
// 字母/数字/符号会换粗体分段，中文保持原字体。高度取字体
// 单行实际高度，避免框高靠猜。
func measureCanvasText(c *walk.Canvas, f *walk.Font) textMeasureFunc {
	return func(s string) (int, int) {
		if s == "" {
			s = "国"
		}
		width := 0
		for _, run := range splitRuns(s) {
			rf := f
			if run.bold {
				rf = boldVariant(f)
			}
			width += measureRun(c, run.s, rf)
		}
		k := measureRunKey{f, c.DPI(), ""}
		height, ok := measureHeightCache[k]
		if !ok {
			height = 16
			if m, _, err := c.MeasureText(s, f, rect(0, 0, 100000, 64),
				walk.TextSingleLine|walk.TextNoPrefix|walk.TextCalcRect); err == nil && m.Height > 0 {
				height = m.Height
			}
			measureHeightCache[k] = height
		}
		return width, height
	}
}

// tooltipTokens 把文本切成可换行单位：中文逐字，ASCII
// 单词/数字/路径尽量整段不拆，空格保留在前一个单位后。
func tooltipTokens(s string) []string {
	var tokens []string
	var ascii strings.Builder
	flushASCII := func() {
		if ascii.Len() > 0 {
			tokens = append(tokens, ascii.String())
			ascii.Reset()
		}
	}
	for _, ch := range s {
		switch {
		case ch == ' ' || ch == '\t':
			flushASCII()
			if len(tokens) > 0 {
				tokens[len(tokens)-1] += " "
			}
		case ch < 128 && (unicode.IsLetter(ch) || unicode.IsDigit(ch) ||
			strings.ContainsRune("._%/-+:", ch)):
			ascii.WriteRune(ch)
		default:
			flushASCII()
			tokens = append(tokens, string(ch))
		}
	}
	flushASCII()
	return tokens
}

func wrapTooltipParagraph(s string, maxContentW int, measure textMeasureFunc) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return []string{""}
	}
	if w, _ := measure(s); w <= maxContentW {
		return []string{s}
	}

	var lines []string
	line := ""
	flush := func() {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, strings.TrimRight(line, " "))
		}
		line = ""
	}
	appendToken := func(token string) {
		// 单个 ASCII 长词/路径本身超宽时逐字拆，绝不溢出框外。
		for token != "" {
			candidate := line + token
			if w, _ := measure(candidate); w <= maxContentW {
				line = candidate
				return
			}
			if line != "" {
				flush()
				continue
			}
			// 当前行为空且 token 仍超宽：取能放下的最长前缀。
			runes := []rune(token)
			n := 1
			for n < len(runes) {
				if w, _ := measure(string(runes[:n+1])); w > maxContentW {
					break
				}
				n++
			}
			line = string(runes[:n])
			token = string(runes[n:])
			if token != "" {
				flush()
			}
		}
	}
	for _, token := range tooltipTokens(s) {
		appendToken(token)
	}
	flush()
	if len(lines) == 0 {
		return []string{s}
	}
	return lines
}

// layoutTooltipText 只算尺寸和分行，不定位置。maxOuterW 是
// 框外宽上限；实际宽度始终等于最长一行文字宽 + 左右内边距，
// 高度等于行数*实际行高 + 上下内边距。
func layoutTooltipText(text string, maxOuterW, padX, padY, radius int, measure textMeasureFunc) tooltipLayout {
	if maxOuterW < padX*2+1 {
		maxOuterW = padX*2 + 1
	}
	maxContentW := maxOuterW - padX*2
	_, lineH := measure("国")
	if lineH <= 0 {
		lineH = 16
	}

	var lines []string
	for _, paragraph := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		lines = append(lines, wrapTooltipParagraph(paragraph, maxContentW, measure)...)
	}
	contentW := 0
	for _, line := range lines {
		if w, _ := measure(line); w > contentW {
			contentW = w
		}
	}
	if contentW > maxContentW {
		contentW = maxContentW
	}
	return tooltipLayout{
		rect:   rect(0, 0, contentW+padX*2, len(lines)*lineH+padY*2),
		lines:  lines,
		lineH:  lineH,
		padX:   padX,
		padY:   padY,
		radius: radius,
	}
}

// placeTooltipAtMouse 优先放在鼠标右下；靠右/靠下放不下时
// 翻到鼠标左/上方，最后钳进窗口边缘内。
func placeTooltipAtMouse(layout tooltipLayout, mouseX, mouseY, winW, contentH int) tooltipLayout {
	x := mouseX + tooltipOffsetX
	y := mouseY + tooltipOffsetY
	if x+layout.rect.Width > winW-tooltipMargin {
		x = mouseX - layout.rect.Width - 10
	}
	if y+layout.rect.Height > contentH-tooltipMargin {
		y = mouseY - layout.rect.Height - 10
	}
	if x < tooltipMargin {
		x = tooltipMargin
	}
	if y < tooltipMargin {
		y = tooltipMargin
	}
	if x+layout.rect.Width > winW-tooltipMargin && winW-layout.rect.Width-tooltipMargin >= tooltipMargin {
		x = winW - tooltipMargin - layout.rect.Width
	}
	if y+layout.rect.Height > contentH-tooltipMargin && contentH-layout.rect.Height-tooltipMargin >= tooltipMargin {
		y = contentH - tooltipMargin - layout.rect.Height
	}
	layout.rect.X = x
	layout.rect.Y = y
	return layout
}

func paintTooltipLayout(c *walk.Canvas, layout tooltipLayout, f *walk.Font, fill, border, textCol walk.Color) {
	// roundRect 内部优先 GDI+ 抗锯齿圆角；不可用时才回退 GDI。
	roundRect(c, fill, border, layout.rect, layout.radius)
	for i, line := range layout.lines {
		drawText(c, line, f, textCol,
			rect(layout.rect.X+layout.padX,
				layout.rect.Y+layout.padY+i*layout.lineH,
				layout.rect.Width-layout.padX*2,
				layout.lineH),
			fmtLeft)
	}
}

// paintHoverTooltip 全软件悬停提示入口：框刚好包住文字。
func paintHoverTooltip(c *walk.Canvas, text string, mouseX, mouseY, winW, contentH int) {
	maxW := tooltipMaxW
	if winW-tooltipMargin*2 < maxW {
		maxW = winW - tooltipMargin*2
	}
	layout := layoutTooltipText(text, maxW, tooltipPadX, tooltipPadY, tooltipRadius,
		measureCanvasText(c, fontHint))
	layout = placeTooltipAtMouse(layout, mouseX, mouseY, winW, contentH)
	paintTooltipLayout(c, layout, fontHint, colPanel2, colAccent, colText)
}
