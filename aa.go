package main

// 全软件抗锯齿绘制（GDI+）：导航红框、按钮/卡片边框、圆形图标、
// 进度条、滚动条滑块等一切自绘圆角矩形/圆形/线条图标走这里，
// 边角圆润无像素锯齿。GDI+ 不可用时静默退回 walk 原生 GDI。
// 画刷/画笔按颜色缓存复用；Graphics 每调用创建（尊重当前 HDC
// 裁剪），60 帧下开销可控。

import (
	"math"
	"sync"
	"syscall"
	"unsafe"

	"github.com/lxn/walk"
)

var (
	gdiplusDLL = syscall.NewLazyDLL("gdiplus.dll")

	gdipStartup          = gdiplusDLL.NewProc("GdiplusStartup")
	gdipCreateFromHDC    = gdiplusDLL.NewProc("GdipCreateFromHDC")
	gdipDeleteGraphics   = gdiplusDLL.NewProc("GdipDeleteGraphics")
	gdipSetSmoothingMode = gdiplusDLL.NewProc("GdipSetSmoothingMode")
	gdipSetPixelOffset   = gdiplusDLL.NewProc("GdipSetPixelOffsetMode")
	gdipCreatePath       = gdiplusDLL.NewProc("GdipCreatePath")
	gdipDeletePath       = gdiplusDLL.NewProc("GdipDeletePath")
	gdipAddPathArc       = gdiplusDLL.NewProc("GdipAddPathArc")
	gdipClosePathFigure  = gdiplusDLL.NewProc("GdipClosePathFigure")
	gdipFillPath         = gdiplusDLL.NewProc("GdipFillPath")
	gdipDrawPath         = gdiplusDLL.NewProc("GdipDrawPath")
	gdipCreateSolidFill  = gdiplusDLL.NewProc("GdipCreateSolidFill")
	gdipCreatePen1       = gdiplusDLL.NewProc("GdipCreatePen1")
	gdipSetPenLineCap    = gdiplusDLL.NewProc("GdipSetLineCap")
	gdipSetPenLineJoin   = gdiplusDLL.NewProc("GdipSetLineJoin")
	gdipFillEllipse      = gdiplusDLL.NewProc("GdipFillEllipse")
	gdipDrawEllipse      = gdiplusDLL.NewProc("GdipDrawEllipse")
	gdipDrawLine         = gdiplusDLL.NewProc("GdipDrawLine")
	gdipDrawLines        = gdiplusDLL.NewProc("GdipDrawLines")
	gdipDrawArc          = gdiplusDLL.NewProc("GdipDrawArc")
	// 导航标题整词平滑漂浮用（GDI+ AntiAlias 无 grid-fit，整词同一
	// 浮点偏移，不逐字吸附跳格；GDI 世界变换下 DrawText 会逐字
	// hinting 吸附，字与字不是一起飘、一抽一抽——真机反馈）。
	gdipCreateFontFamily   = gdiplusDLL.NewProc("GdipCreateFontFamilyFromName")
	gdipDeleteFontFamily   = gdiplusDLL.NewProc("GdipDeleteFontFamily")
	gdipCreateFont         = gdiplusDLL.NewProc("GdipCreateFont")
	gdipDeleteFont         = gdiplusDLL.NewProc("GdipDeleteFont")
	gdipDrawString         = gdiplusDLL.NewProc("GdipDrawString")
	gdipSetTextHint        = gdiplusDLL.NewProc("GdipSetTextRenderingHint")
	gdipStringFormatTypo   = gdiplusDLL.NewProc("GdipStringFormatGetGenericTypographic")
	gdipDeleteStringFormat = gdiplusDLL.NewProc("GdipDeleteStringFormat")
	gdipSetFormatLineAlign = gdiplusDLL.NewProc("GdipSetStringFormatLineAlign")
)

var (
	aaOnce    sync.Once
	aaOK      bool
	aaToken   uintptr
	aaBrushMu sync.Mutex
	aaBrushes = map[aaBrushKey]uintptr{}
	aaPens    = map[aaPenKey]uintptr{}
)

type aaBrushKey struct {
	col   walk.Color
	alpha uint8
}

type aaPenKey struct {
	col   walk.Color
	alpha uint8
	width float32
}

type gdipStartupInput struct {
	version           uint32
	debugEventCb      uintptr
	suppressBgThread  int32
	suppressExtCodecs int32
}

func aaInit() bool {
	aaOnce.Do(func() {
		// 所有过程先 Find 核对：任一缺失静默禁用抗锯齿退回 GDI，
		// 绝不让 LazyProc.Call 因找不到过程 panic 崩溃。
		for _, proc := range []*syscall.LazyProc{
			gdipStartup, gdipCreateFromHDC, gdipDeleteGraphics,
			gdipSetSmoothingMode, gdipSetPixelOffset, gdipCreatePath,
			gdipDeletePath, gdipAddPathArc, gdipClosePathFigure,
			gdipFillPath, gdipDrawPath, gdipCreateSolidFill, gdipCreatePen1,
			gdipSetPenLineCap, gdipSetPenLineJoin, gdipFillEllipse,
			gdipDrawEllipse, gdipDrawLine, gdipDrawLines, gdipDrawArc,
			gdipCreateFontFamily, gdipDeleteFontFamily, gdipCreateFont,
			gdipDeleteFont, gdipDrawString, gdipSetTextHint,
			gdipStringFormatTypo, gdipDeleteStringFormat, gdipSetFormatLineAlign,
		} {
			if err := proc.Find(); err != nil {
				aaOK = false
				return
			}
		}
		in := gdipStartupInput{version: 1}
		r, _, _ := gdipStartup.Call(uintptr(unsafe.Pointer(&aaToken)),
			uintptr(unsafe.Pointer(&in)), 0)
		aaOK = r == 0 && aaToken != 0
	})
	return aaOK
}

// argb walk.Color(COLORREF 0x00BBGGRR) -> GDI+ ARGB。
func aaARGB(c walk.Color) uintptr { return aaARGBAlpha(c, 0xFF) }

func aaARGBAlpha(c walk.Color, alpha uint8) uintptr {
	r := uint32(c) & 0xFF
	g := (uint32(c) >> 8) & 0xFF
	b := (uint32(c) >> 16) & 0xFF
	return uintptr(uint32(alpha)<<24 | r<<16 | g<<8 | b)
}

func f32(v float32) uintptr { return uintptr(math.Float32bits(v)) }

// aaGraphics 为画布建一个抗锯齿 Graphics；返回释放函数。
// 坐标按 DPI 缩放（画布逻辑单位 96DPI，HDC 是物理像素）。
func aaGraphics(c *walk.Canvas) (g uintptr, scale float32, done func(), ok bool) {
	if !aaInit() {
		return 0, 1, nil, false
	}
	r, _, _ := gdipCreateFromHDC.Call(uintptr(c.HDC()), uintptr(unsafe.Pointer(&g)))
	if r != 0 || g == 0 {
		return 0, 1, nil, false
	}
	gdipSetSmoothingMode.Call(g, 4) // SmoothingModeAntiAlias
	gdipSetPixelOffset.Call(g, 4)   // PixelOffsetModeHalf
	scale = float32(c.DPI()) / 96
	if scale <= 0 {
		scale = 1
	}
	return g, scale, func() { gdipDeleteGraphics.Call(g) }, true
}

func aaBrush(col walk.Color) uintptr { return aaBrushAlpha(col, 0xFF) }

func aaBrushAlpha(col walk.Color, alpha uint8) uintptr {
	aaBrushMu.Lock()
	defer aaBrushMu.Unlock()
	k := aaBrushKey{col, alpha}
	if b, ok := aaBrushes[k]; ok {
		return b
	}
	var b uintptr
	if r, _, _ := gdipCreateSolidFill.Call(aaARGBAlpha(col, alpha), uintptr(unsafe.Pointer(&b))); r != 0 {
		return 0
	}
	aaBrushes[k] = b
	return b
}

func aaPen(col walk.Color, width float32) uintptr {
	return aaPenAlpha(col, 0xFF, width)
}

func aaPenAlpha(col walk.Color, alpha uint8, width float32) uintptr {
	aaBrushMu.Lock()
	defer aaBrushMu.Unlock()
	k := aaPenKey{col, alpha, width}
	if p, ok := aaPens[k]; ok {
		return p
	}
	var p uintptr
	// UnitPixel=2
	if r, _, _ := gdipCreatePen1.Call(aaARGBAlpha(col, alpha), f32(width), 2,
		uintptr(unsafe.Pointer(&p))); r != 0 {
		return 0
	}
	gdipSetPenLineCap.Call(p, 2, 2, 2) // LineCapRound 两端+虚线端
	gdipSetPenLineJoin.Call(p, 2)      // LineJoinRound
	aaPens[k] = p
	return p
}

// aaRoundRectPath 圆角矩形路径（物理像素坐标）。
func aaRoundRectPath(x, y, w, h, radius float32) uintptr {
	if radius > w/2 {
		radius = w / 2
	}
	if radius > h/2 {
		radius = h / 2
	}
	if radius < 0 {
		radius = 0
	}
	var path uintptr
	if r, _, _ := gdipCreatePath.Call(0, uintptr(unsafe.Pointer(&path))); r != 0 {
		return 0
	}
	d := radius * 2
	gdipAddPathArc.Call(path, f32(x), f32(y), f32(d), f32(d), f32(180), f32(90))
	gdipAddPathArc.Call(path, f32(x+w-d), f32(y), f32(d), f32(d), f32(270), f32(90))
	gdipAddPathArc.Call(path, f32(x+w-d), f32(y+h-d), f32(d), f32(d), f32(0), f32(90))
	gdipAddPathArc.Call(path, f32(x), f32(y+h-d), f32(d), f32(d), f32(90), f32(90))
	gdipClosePathFigure.Call(path)
	return path
}

// aaRoundRect 抗锯齿圆角矩形填充+描边（border==fill 时只填充）。
// 描边内缩半线宽，边框不溢出矩形。
func aaRoundRect(c *walk.Canvas, fill, border walk.Color, r walk.Rectangle, radius int) bool {
	g, s, done, ok := aaGraphics(c)
	if !ok {
		return false
	}
	defer done()
	x, y := float32(r.X)*s, float32(r.Y)*s
	w, h := float32(r.Width)*s, float32(r.Height)*s
	path := aaRoundRectPath(x, y, w, h, float32(radius)*s)
	if path == 0 {
		return false
	}
	defer gdipDeletePath.Call(path)
	if b := aaBrush(fill); b != 0 {
		gdipFillPath.Call(g, b, path)
	}
	if border != fill {
		// 描边路径内缩 0.5px（逻辑），线宽 1px 逻辑
		in := 0.5 * s
		sp := aaRoundRectPath(x+in, y+in, w-2*in, h-2*in, float32(radius)*s-in)
		if sp != 0 {
			if p := aaPen(border, s); p != 0 {
				gdipDrawPath.Call(g, p, sp)
			}
			gdipDeletePath.Call(sp)
		}
	}
	return true
}

// aaRoundRectF 浮点坐标抗锯齿圆角矩形（导航红框拉伸/进度填充/
// 滑杆填充动效用）：位置尺寸全程亚像素连续，不整数跳格抽动。
func aaRoundRectF(c *walk.Canvas, fill, border walk.Color, x, y, w, h, radius float64) bool {
	if w <= 0 || h <= 0 {
		return false
	}
	// GDI 兜底底绘：真机出现过 GDI+ 路径填充不显形（质量滑杆红条
	// 消失只剩轨道白钮），先整数圆角填满再叠抗锯齿层，绝不消失。
	{
		r := walk.Rectangle{X: int(x + 0.5), Y: int(y + 0.5),
			Width: int(w + 0.5), Height: int(h + 0.5)}
		ellipse := walk.Size{Width: int(radius*2 + 0.5), Height: int(radius*2 + 0.5)}
		c.FillRoundedRectangle(brush(fill), r, ellipse)
		if border != fill {
			c.DrawRoundedRectangle(pen(border), r, ellipse)
		}
	}
	g, s, done, ok := aaGraphics(c)
	if !ok {
		return true // 兜底已绘
	}
	defer done()
	fx, fy := float32(x)*s, float32(y)*s
	fw, fh := float32(w)*s, float32(h)*s
	path := aaRoundRectPath(fx, fy, fw, fh, float32(radius)*s)
	if path == 0 {
		return false
	}
	defer gdipDeletePath.Call(path)
	if b := aaBrush(fill); b != 0 {
		gdipFillPath.Call(g, b, path)
	}
	if border != fill {
		in := 0.5 * s
		sp := aaRoundRectPath(fx+in, fy+in, fw-2*in, fh-2*in, float32(radius)*s-in)
		if sp != 0 {
			if p := aaPen(border, s); p != 0 {
				gdipDrawPath.Call(g, p, sp)
			}
			gdipDeletePath.Call(sp)
		}
	}
	return true
}

// aaStrokeRoundRectF 浮点坐标只描边圆角矩形。
func aaStrokeRoundRectF(c *walk.Canvas, col walk.Color, x, y, w, h, radius float64, width float32) bool {
	g, s, done, ok := aaGraphics(c)
	if !ok || w <= 0 || h <= 0 {
		return false
	}
	defer done()
	in := width * s / 2
	path := aaRoundRectPath(float32(x)*s+in, float32(y)*s+in,
		float32(w)*s-2*in, float32(h)*s-2*in, float32(radius)*s-in)
	if path == 0 {
		return false
	}
	defer gdipDeletePath.Call(path)
	if p := aaPen(col, width*s); p != 0 {
		gdipDrawPath.Call(g, p, path)
	}
	return true
}

// aaStrokeRoundRect 只描边圆角矩形（导航红框内圈/进度条边框等）。
func aaStrokeRoundRect(c *walk.Canvas, col walk.Color, r walk.Rectangle, radius int, width float32) bool {
	g, s, done, ok := aaGraphics(c)
	if !ok {
		return false
	}
	defer done()
	in := width * s / 2
	path := aaRoundRectPath(float32(r.X)*s+in, float32(r.Y)*s+in,
		float32(r.Width)*s-2*in, float32(r.Height)*s-2*in, float32(radius)*s-in)
	if path == 0 {
		return false
	}
	defer gdipDeletePath.Call(path)
	if p := aaPen(col, width*s); p != 0 {
		gdipDrawPath.Call(g, p, path)
	}
	return true
}

// aaEllipse 抗锯齿椭圆填充+描边（border<0 表示不描边用 fill 同色）。
func aaEllipse(c *walk.Canvas, fill, border walk.Color, r walk.Rectangle) bool {
	g, s, done, ok := aaGraphics(c)
	if !ok {
		// GDI 兜底：图标圆底绝不因 GDI+ 不可用而消失。
		c.FillEllipse(brush(fill), r)
		if border != fill {
			c.DrawEllipse(pen(border), rect(r.X, r.Y, r.Width-1, r.Height-1))
		}
		return true
	}
	defer done()
	x, y := float32(r.X)*s, float32(r.Y)*s
	w, h := float32(r.Width)*s, float32(r.Height)*s
	if b := aaBrush(fill); b != 0 {
		gdipFillEllipse.Call(g, b, f32(x), f32(y), f32(w), f32(h))
	}
	if border != fill {
		in := 0.5 * s
		if p := aaPen(border, s); p != 0 {
			gdipDrawEllipse.Call(g, p, f32(x+in), f32(y+in), f32(w-2*in), f32(h-2*in))
		}
	}
	return true
}

// aaSliderKnob 全软件统一滑杆圆钮：GDI+ 抗锯齿圆，浮点中心亚像素定位，
// 多层半透明椭圆叠出柔和投影、顶部高光和底部内阴影；细描边收住边缘。
// 不新增渐变刷过程调用，避免未经核实的 GDI+ 导出名带来崩溃风险。
// GDI+ 不可用时退回 walk 椭圆，圆钮绝不消失。
func aaSliderKnob(c *walk.Canvas, centerX, centerY, radius float32, disabled bool) {
	g, s, done, ok := aaGraphics(c)
	if !ok {
		// GDI 兜底也做细节：柔影+白身+高光+描边，绝不光秃秃一个白点
		ellipse := func(col walk.Color, cx, cy, r float32) {
			d := int(r*2 + 0.5)
			c.FillEllipse(brush(col), rect(int(cx-r+0.5), int(cy-r+0.5), d, d))
		}
		ellipse(walk.RGB(0x2A, 0x2D, 0x33), centerX, centerY+radius*0.16, radius*1.06)
		col := colText
		if disabled {
			col = colDisabled
		}
		ellipse(col, centerX, centerY, radius)
		if !disabled {
			ellipse(colWhite, centerX-radius*0.32, centerY-radius*0.38, radius*0.42)
		}
		d := int(radius*2 + 0.5)
		c.DrawEllipse(pen(walk.RGB(0xC9, 0xCD, 0xD6)),
			rect(int(centerX-radius+0.5), int(centerY-radius+0.5), d, d))
		return
	}
	defer done()

	fillEllipse := func(col walk.Color, alpha uint8, x, y, w, h float32) {
		if b := aaBrushAlpha(col, alpha); b != 0 {
			gdipFillEllipse.Call(g, b, f32(x*s), f32(y*s), f32(w*s), f32(h*s))
		}
	}
	circle := func(col walk.Color, alpha uint8, cx, cy, r float32) {
		fillEllipse(col, alpha, cx-r, cy-r, r*2, r*2)
	}

	// 柔和投影：三层低透明度圆向下错开，边缘逐层淡出。
	shadowAlpha := uint8(34)
	if disabled {
		shadowAlpha = 22
	}
	circle(walk.RGB(0, 0, 0), shadowAlpha/3, centerX, centerY+radius*0.20, radius*1.10)
	circle(walk.RGB(0, 0, 0), shadowAlpha/2, centerX, centerY+radius*0.15, radius*1.05)
	circle(walk.RGB(0, 0, 0), shadowAlpha, centerX, centerY+radius*0.10, radius*1.01)

	body := colText
	if disabled {
		body = colDisabled
	}
	circle(body, 0xFF, centerX, centerY, radius)

	// 底部内阴影与顶部高光都收在圆钮内部，低透明度叠加形成圆润体积感。
	if !disabled {
		fillEllipse(walk.RGB(0x6E, 0x7A, 0x8D), 26,
			centerX-radius*0.72, centerY+radius*0.18, radius*1.44, radius*0.62)
		fillEllipse(walk.RGB(0x6E, 0x7A, 0x8D), 18,
			centerX-radius*0.58, centerY+radius*0.38, radius*1.16, radius*0.46)
		fillEllipse(colWhite, 82,
			centerX-radius*0.58, centerY-radius*0.78, radius*1.16, radius*0.72)
		fillEllipse(colWhite, 64,
			centerX-radius*0.42, centerY-radius*0.70, radius*0.72, radius*0.42)
	} else {
		fillEllipse(colWhite, 42,
			centerX-radius*0.52, centerY-radius*0.72, radius*1.04, radius*0.62)
	}

	// 细描边：亮边与暗底之间过渡更干净，抗锯齿后不显毛边。
	edge := walk.RGB(0xFF, 0xFF, 0xFF)
	edgeAlpha := uint8(150)
	if disabled {
		edge = walk.RGB(0x9D, 0xA8, 0xB9)
		edgeAlpha = 90
	}
	in := float32(0.45)
	if p := aaPenAlpha(edge, edgeAlpha, 0.9*s); p != 0 {
		gdipDrawEllipse.Call(g, p,
			f32((centerX-radius+in)*s), f32((centerY-radius+in)*s),
			f32((radius*2-2*in)*s), f32((radius*2-2*in)*s))
	}
}

// aaStrokeEllipse 只描边椭圆（小图标圆圈）。
func aaStrokeEllipse(c *walk.Canvas, col walk.Color, r walk.Rectangle, width float32) bool {
	g, s, done, ok := aaGraphics(c)
	if !ok {
		c.DrawEllipse(pen(col), rect(r.X, r.Y, r.Width-1, r.Height-1))
		return true
	}
	defer done()
	in := width * s / 2
	if p := aaPen(col, width*s); p != 0 {
		gdipDrawEllipse.Call(g, p,
			f32(float32(r.X)*s+in), f32(float32(r.Y)*s+in),
			f32(float32(r.Width)*s-2*in), f32(float32(r.Height)*s-2*in))
	}
	return true
}

type aaPoint struct{ X, Y float32 }

// aaLines 抗锯齿折线（圆头圆角，小图标线条 1.6px 精修）。
func aaLines(c *walk.Canvas, col walk.Color, width float32, pts []aaPoint) bool {
	if len(pts) < 2 {
		return false
	}
	g, s, done, ok := aaGraphics(c)
	if !ok {
		points := make([]walk.Point, len(pts))
		for i, p := range pts {
			points[i] = walk.Point{X: int(p.X + 0.5), Y: int(p.Y + 0.5)}
		}
		c.DrawPolyline(pen(col), points)
		return true
	}
	defer done()
	scaled := make([]aaPoint, len(pts))
	for i, p := range pts {
		scaled[i] = aaPoint{p.X * s, p.Y * s}
	}
	if p := aaPen(col, width*s); p != 0 {
		gdipDrawLines.Call(g, p, uintptr(unsafe.Pointer(&scaled[0])), uintptr(len(scaled)))
	}
	return true
}

// aaArc 抗锯齿圆弧（音量波纹/麦克风弧）。
func aaArc(c *walk.Canvas, col walk.Color, width float32, r walk.Rectangle, start, sweep float32) bool {
	g, s, done, ok := aaGraphics(c)
	if !ok {
		// GDI 无现成圆弧接口时用短折线采样兜底，图标不缺笔。
		cx := float64(r.X) + float64(r.Width)/2
		cy := float64(r.Y) + float64(r.Height)/2
		rx, ry := float64(r.Width)/2, float64(r.Height)/2
		steps := 24
		points := make([]walk.Point, steps+1)
		for i := 0; i <= steps; i++ {
			ang := (float64(start) + float64(sweep)*float64(i)/float64(steps)) * math.Pi / 180
			points[i] = walk.Point{
				X: int(cx + rx*math.Cos(ang) + 0.5),
				Y: int(cy + ry*math.Sin(ang) + 0.5),
			}
		}
		c.DrawPolyline(pen(col), points)
		return true
	}
	defer done()
	if p := aaPen(col, width*s); p != 0 {
		gdipDrawArc.Call(g, p,
			f32(float32(r.X)*s), f32(float32(r.Y)*s),
			f32(float32(r.Width)*s), f32(float32(r.Height)*s),
			f32(start), f32(sweep))
	}
	return true
}

// ---- 导航标题整词平滑漂浮 ----
// 标题必须作为一个整体以同一浮点偏移平滑漂移：GDI+ DrawString
// 整词一次绘制 + TextRenderingHintAntiAlias（无 grid-fit 逐字
// 吸附），位置/字号全程浮点，60fps 亚像素连续。禁止逐字绘制、
// 禁止整数取整跳格、禁止 GDI 世界变换画文字（逐字 hinting）。

var (
	navTitleFamily uintptr
	navTitleFonts  = map[int]uintptr{} // 字号(百分之一像素) -> GpFont
	navTitleMu     sync.Mutex
)

type gdipRectF struct{ x, y, w, h float32 }

// aaDrawNavTitle 在逻辑坐标 (x,y,w,h) 内左对齐、垂直居中绘制整词
// 标题，叠加浮点偏移 (dx,dy) 与连续缩放 scaleFactor（绕 cx 缩放）。
// 成功返回 true；GDI+ 不可用返回 false 由调用方整词直画回退。
func aaDrawNavTitle(c *walk.Canvas, label string, col walk.Color,
	x, y, w, h, cx, dx, dy, scaleFactor float64) bool {
	g, s, done, ok := aaGraphics(c)
	if !ok {
		return false
	}
	defer done()
	navTitleMu.Lock()
	defer navTitleMu.Unlock()
	if navTitleFamily == 0 {
		name, err := syscall.UTF16PtrFromString("Microsoft YaHei UI")
		if err != nil {
			return false
		}
		var fam uintptr
		r, _, _ := gdipCreateFontFamily.Call(uintptr(unsafe.Pointer(name)), 0,
			uintptr(unsafe.Pointer(&fam)))
		if r != 0 || fam == 0 {
			return false
		}
		navTitleFamily = fam
	}
	// fontNav = 雅黑 10pt 粗体；10pt = 13.333 逻辑像素。
	emPx := float32(10.0*96.0/72.0*scaleFactor) * s
	key := int(emPx*100 + 0.5)
	font := navTitleFonts[key]
	if font == 0 {
		var f uintptr
		// style=1 粗体，unit=2 Pixel
		r, _, _ := gdipCreateFont.Call(navTitleFamily, f32(emPx), 1, 2,
			uintptr(unsafe.Pointer(&f)))
		if r != 0 || f == 0 {
			return false
		}
		if len(navTitleFonts) > 64 {
			for k, old := range navTitleFonts {
				gdipDeleteFont.Call(old)
				delete(navTitleFonts, k)
			}
		}
		navTitleFonts[key] = f
		font = f
	}
	var format uintptr
	r, _, _ := gdipStringFormatTypo.Call(uintptr(unsafe.Pointer(&format)))
	if r != 0 || format == 0 {
		return false
	}
	defer gdipDeleteStringFormat.Call(format)
	gdipSetFormatLineAlign.Call(format, 1) // LineAlignmentCenter
	gdipSetTextHint.Call(g, 4)             // TextRenderingHintAntiAlias（无 grid-fit）
	brush := aaBrush(col)
	if brush == 0 {
		return false
	}
	ws, err := syscall.UTF16FromString(label)
	if err != nil || len(ws) == 0 {
		return false
	}
	// 整词同一浮点偏移：绕 cx 连续缩放 + dx/dy，不取整。
	lx := float32(cx+(x-cx)*scaleFactor+dx) * s
	ly := float32(y+dy) * s
	layout := gdipRectF{lx, ly, float32(w*scaleFactor) * s, float32(h) * s}
	r, _, _ = gdipDrawString.Call(g, uintptr(unsafe.Pointer(&ws[0])),
		uintptr(len(ws)-1), font, uintptr(unsafe.Pointer(&layout)), format, brush)
	return r == 0
}
