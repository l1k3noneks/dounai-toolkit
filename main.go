package main

// 豆奶Toolkit（内测阶段，原网易云 NCM 转换器）
// 界面按 ALH Pro 的深黑扁平工作台骨架自绘：左导航 + 参数栏 + 列表画布 + 状态栏，
// 强调色换成红色。转换逻辑在 core 包，视频解析（抖音/X/Instagram）本地内置在 parser 包。

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
	"golang.org/x/sys/windows/registry"

	"ncmconverter/compress"
	"ncmconverter/core"
	"ncmconverter/interp"
	"ncmconverter/outdir"
	"ncmconverter/parser"
	"ncmconverter/vocal"
)

const appName = "豆奶Toolkit"

const appVersion = "v2.2.30"

// ---------- 崩溃记录（闪退不再无声无息） ----------

// crashLogPath 崩溃日志放在 exe 同目录，方便用户直接发回排查；
// exe 目录不可写时退到系统临时目录。
func crashLogPath() string {
	if exe, err := os.Executable(); err == nil {
		return filepath.Join(filepath.Dir(exe), "dounai-toolkit-crash.log")
	}
	return filepath.Join(os.TempDir(), "dounai-toolkit-crash.log")
}

// runLogPath 运行日志文件（程序目录，exe 目录不可写时退临时目录）。
// 全软件各页日志都追加写这里，用户可直接把文件发回排查；
// 设置页「打开日志目录」打开的就是这个目录。
func runLogPath() string {
	if exe, err := os.Executable(); err == nil {
		return filepath.Join(filepath.Dir(exe), "dounai-toolkit.log")
	}
	return filepath.Join(os.TempDir(), "dounai-toolkit.log")
}

var runLogMu sync.Mutex

// appendRunLog 把一行日志追加进运行日志文件（带日期，超 5MB 轮转
// 一份 .1）。写失败静默（界面日志照常），绝不因日志拖垮功能。
func appendRunLog(page, line string) {
	runLogMu.Lock()
	defer runLogMu.Unlock()
	path := runLogPath()
	if info, err := os.Stat(path); err == nil && info.Size() > 5*1024*1024 {
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		f, err = os.OpenFile(filepath.Join(os.TempDir(), "dounai-toolkit.log"),
			os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
		if err != nil {
			return
		}
	}
	defer f.Close()
	fmt.Fprintf(f, "%s [%s] %s\n", time.Now().Format("2006-01-02"), page, line)
}

// reportCrash 把 panic/致命错误连同堆栈追加写进崩溃日志，并弹窗告知用户。
func reportCrash(owner walk.Form, what string, r interface{}) {
	appendRunLog("崩溃", fmt.Sprintf("%s: %v（堆栈见 dounai-toolkit-crash.log）", what, r))
	path := crashLogPath()
	msg := fmt.Sprintf("[%s] %s: %v\n%s\n", time.Now().Format("2006-01-02 15:04:05"), what, r, debug.Stack())
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		path = filepath.Join(os.TempDir(), "dounai-toolkit-crash.log")
		f, err = os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	}
	if err == nil {
		f.WriteString(msg)
		f.Close()
	}
	showDarkMsgBox(owner, appName+"出错了",
		"程序遇到错误，已把详情写进日志文件：\n"+path+"\n\n把这个文件发给作者即可排查。\n错误："+fmt.Sprint(r),
		walk.MsgBoxIconError)
}

// 解析声明（完整版见「关于」弹窗与使用说明；解析页底部展示简版小字）。
const parseDisclaimer = "解析声明：本软件的视频解析功能仅用于解析用户本人有权访问的公开内容，供个人学习、研究与备份使用。请尊重原作者的著作权及各平台规则，不得将解析所得内容用于商业用途、二次分发或侵犯他人权益的行为；涉及付费、私密或受限内容，本软件不提供绕过手段。因使用本功能产生的任何后果由使用者自行承担，与作者无关。如权利方认为内容不应被解析，请联系作者处理。"
const parseDisclaimerShort = "解析声明：仅供解析本人有权访问的公开内容，用于个人学习、研究与备份；请尊重著作权与平台规则，不得商用或二次分发。完整声明见左下角「关于」。"

//go:embed assets/zanshang.jpg
var zanshangJPEG []byte

// 豆奶图标（左上角 Logo 区）：透明底小人本体，与 exe 图标同源。
//
//go:embed assets/dounai-logo.png
var dounaiLogoPNG []byte

var logoBitmap *walk.Bitmap
var logoBitmapTried bool

// logoBmp 解码豆奶 Logo 位图（只试一次，失败返回 nil 走文字兜底）。
func logoBmp() *walk.Bitmap {
	if !logoBitmapTried {
		logoBitmapTried = true
		if img, _, err := image.Decode(bytes.NewReader(dounaiLogoPNG)); err == nil {
			logoBitmap, _ = walk.NewBitmapFromImage(img)
		}
	}
	return logoBitmap
}

// ---------- 设计令牌（源自 ALH Pro，强调色改红） ----------
var (
	colBg          = walk.RGB(0x07, 0x08, 0x0A)
	colPanel       = walk.RGB(0x0D, 0x0F, 0x14)
	colPanel2      = walk.RGB(0x14, 0x17, 0x1F)
	colField       = walk.RGB(0x10, 0x13, 0x19)
	colBorder      = walk.RGB(0x26, 0x2B, 0x36)
	colDivider     = walk.RGB(0x1A, 0x1F, 0x2B)
	colHover       = walk.RGB(0x16, 0x1A, 0x22)
	colText        = walk.RGB(0xED, 0xF1, 0xF7)
	colSub         = walk.RGB(0x9D, 0xA8, 0xB9)
	colHint        = walk.RGB(0x9A, 0xA3, 0xB2)
	colAccent      = walk.RGB(0xE5, 0x48, 0x4D)
	colAccentHover = walk.RGB(0xF2, 0x55, 0x5A)
	colAccentPress = walk.RGB(0xC9, 0x3A, 0x40)
	colAccentTint  = walk.RGB(0x2B, 0x12, 0x15)
	colSuccess     = walk.RGB(0x7B, 0xD8, 0x8F)
	colWarn        = walk.RGB(0xF0, 0xB4, 0x5A)
	colDanger      = walk.RGB(0xF0, 0x71, 0x78)
	colDisabled    = walk.RGB(0x5A, 0x64, 0x74)
	colBtnHover    = walk.RGB(0x1C, 0x21, 0x2C)
	colWhite       = walk.RGB(0xFF, 0xFF, 0xFF)
	colPink        = walk.RGB(0xF4, 0x8F, 0xA5) // 进度条粉红斜纹
	colCommentWho  = walk.RGB(0xFF, 0x8A, 0x8E) // 评论昵称亮红（方便看清）
	colSuccessDeep = walk.RGB(0x1F, 0x9D, 0x4D) // 完成进度条深绿底
	colSuccessDark = walk.RGB(0x17, 0x7A, 0x3B) // 完成进度条深绿斜纹
)

const progAreaH = 54 // 右侧列表下方统一进度区高度（文字行+斜纹条）

const (
	statusH = 30
	rowH    = 58
	rowGap  = 4
)

// navW/paramW 响应式栏宽：窗口收拢时导航与参数栏同步收窄、
// 扩张时恢复，给右侧画布留出可用宽度，全软件不截断不溢出。
// computeLayout 入口按窗口宽刷新，所有绘制/命中共用同一组值。
var (
	navW   = 180
	paramW = 322
)

// responsiveWidths 窗口宽 -> (导航宽, 参数栏宽)。
// >=1060 全尺寸 180/322；840 时收至 148/272；中间线性过渡；
// 更窄钳在下限（窗口 MinSize 840，画布仍有约 390px）。
func responsiveWidths(w int) (int, int) {
	if w >= 1060 {
		return 180, 322
	}
	if w <= 840 {
		return 148, 272
	}
	t := float64(w-840) / 220.0
	return 148 + int(32*t+0.5), 272 + int(50*t+0.5)
}

var (
	fontLogo    *walk.Font
	fontNav     *walk.Font
	fontSection *walk.Font
	fontBody    *walk.Font
	fontHint    *walk.Font
	fontDesc    *walk.Font // 功能/用法说明小字（保持原字重）
	fontRowSub  *walk.Font
	fontEmpty   *walk.Font
	fontIcon    *walk.Font
	fontLog     *walk.Font
	fontTitle   *walk.Font // 大标题（舞台文案等）
	fontStage   *walk.Font // 舞台按钮/强调文字
)

// initFonts 字体层级：等线大标题 + 微软雅黑 UI 正文，均为 Windows
// 系统自带字体，缺等线时 GDI 自动回退雅黑，不打包第三方字体。
func initFonts() {
	mk := func(family string, size int, bold bool) *walk.Font {
		style := walk.FontStyle(0)
		if bold {
			style = walk.FontBold
		}
		f, _ := walk.NewFont(family, size, style)
		return f
	}
	const yahei = "Microsoft YaHei UI"
	const deng = "DengXian"
	// 全软件字体加粗（用户要求）：标题/导航/按钮/标签/列表/状态/数字英文全粗；
	// 只有描述功能与用法的说明小字（fontDesc/列表副信息 fontRowSub）保持原字重。
	fontLogo = mk(deng, 16, true)
	fontNav = mk(yahei, 10, true)
	fontSection = mk(yahei, 9, true)
	fontBody = mk(yahei, 10, true)
	fontHint = mk(yahei, 8, true)
	fontDesc = mk(yahei, 8, false)
	fontRowSub = mk(yahei, 8, false)
	fontEmpty = mk(yahei, 14, true)
	fontIcon = mk(yahei, 14, true)
	fontLog = mk(yahei, 8, true)
	fontTitle = mk(deng, 20, true)
	fontStage = mk(yahei, 11, true)
}

var brushCache = map[walk.Color]*walk.SolidColorBrush{}
var penCache = map[walk.Color]*walk.CosmeticPen{}

func brush(c walk.Color) *walk.SolidColorBrush {
	if b, ok := brushCache[c]; ok {
		return b
	}
	b, _ := walk.NewSolidColorBrush(c)
	brushCache[c] = b
	return b
}

func pen(c walk.Color) *walk.CosmeticPen {
	if p, ok := penCache[c]; ok {
		return p
	}
	p, _ := walk.NewCosmeticPen(walk.PenSolid, c)
	penCache[c] = p
	return p
}

// ---------- 深色标题栏（DWM） ----------

var dwmSetWindowAttribute = syscall.NewLazyDLL("dwmapi.dll").NewProc("DwmSetWindowAttribute")

// applyDarkTitleBar 把窗口标题栏/边框设为与界面一致的深色，像 ALH 那样整窗统一。
// Win10 1809+ 用 DWMWA_USE_IMMERSIVE_DARK_MODE(20，旧版 19)；
// Win11 再精确指定标题栏/边框/文字颜色。任何失败都静默降级，不影响启动。
func applyDarkTitleBar(hwnd win.HWND) {
	if hwnd == 0 {
		return
	}
	defer func() { _ = recover() }()
	set := func(attr uint32, val uint32) uintptr {
		r, _, _ := dwmSetWindowAttribute.Call(
			uintptr(hwnd), uintptr(attr),
			uintptr(unsafe.Pointer(&val)), unsafe.Sizeof(val))
		return r
	}
	if set(20, 1) != 0 { // DWMWA_USE_IMMERSIVE_DARK_MODE
		set(19, 1) // 旧版 Win10 的属性号
	}
	set(35, uint32(colBg))   // DWMWA_CAPTION_COLOR 标题栏底色 #07080A
	set(34, uint32(colBg))   // DWMWA_BORDER_COLOR 边框色
	set(36, uint32(colText)) // DWMWA_TEXT_COLOR 标题文字 #EDF1F7
}

// ---------- 原生输入框暗色统一 ----------

var (
	user32GetWindowLongPtr = syscall.NewLazyDLL("user32.dll").NewProc("GetWindowLongPtrW")
	user32SetWindowLongPtr = syscall.NewLazyDLL("user32.dll").NewProc("SetWindowLongPtrW")
	user32SetClassLongPtr  = syscall.NewLazyDLL("user32.dll").NewProc("SetClassLongPtrW")
	user32SetWindowPos     = syscall.NewLazyDLL("user32.dll").NewProc("SetWindowPos")
	uxthemeSetWindowTheme  = syscall.NewLazyDLL("uxtheme.dll").NewProc("SetWindowTheme")
	gdi32CreateSolidBrush  = syscall.NewLazyDLL("gdi32.dll").NewProc("CreateSolidBrush")
)

var darkClassBrush uintptr

// setDarkClassBrush 把窗口类背景画刷换成界面底色（GCLP_HBRBACKGROUND），
// 系统擦除背景时擦深色不闪白。画刷进程内只建一个、常驻不释放。
func setDarkClassBrush(hwnd win.HWND) {
	if hwnd == 0 {
		return
	}
	defer func() { _ = recover() }()
	if darkClassBrush == 0 {
		// COLORREF 是 0x00BBGGRR，colBg 本身就是该布局
		b, _, _ := gdi32CreateSolidBrush.Call(uintptr(uint32(colBg)))
		darkClassBrush = b
	}
	if darkClassBrush != 0 {
		gclpHbrBackground := -10 // GCLP_HBRBACKGROUND
		user32SetClassLongPtr.Call(uintptr(hwnd),
			uintptr(int64(gclpHbrBackground)), darkClassBrush)
	}
}

// styleDarkEdit 把原生输入框（LineEdit/TextEdit）压成黑红主题：
// 暗底浅字 + 去掉系统亮色立体边框（WS_EX_CLIENTEDGE 是白框刺眼的
// 主因）+ DarkMode_Explorer 主题。边框改由画布在控件外圈自绘
// （低调灰边，聚焦红边，见 paintInputBorders）。失败静默降级。
func styleDarkEdit(ed interface {
	Handle() win.HWND
	SetTextColor(walk.Color)
	SetBackground(walk.Brush)
}) {
	if ed == nil {
		return
	}
	ed.SetTextColor(colText)
	ed.SetBackground(brush(colField))
	hwnd := ed.Handle()
	if hwnd == 0 {
		return
	}
	defer func() { _ = recover() }()
	gwlExStyle := -20
	const wsExClientEdge = 0x00000200
	style, _, _ := user32GetWindowLongPtr.Call(uintptr(hwnd), uintptr(gwlExStyle))
	user32SetWindowLongPtr.Call(uintptr(hwnd), uintptr(gwlExStyle), style&^wsExClientEdge)
	// SWP_NOMOVE|SWP_NOSIZE|SWP_NOZORDER|SWP_FRAMECHANGED
	user32SetWindowPos.Call(uintptr(hwnd), 0, 0, 0, 0, 0, 0x0002|0x0001|0x0004|0x0020)
	if name, err := syscall.UTF16PtrFromString("DarkMode_Explorer"); err == nil {
		uxthemeSetWindowTheme.Call(uintptr(hwnd), uintptr(unsafe.Pointer(name)), 0)
	}
}

// 输入框真/假框文字像素对齐：画布假框是常态（见下方输入框
// 层说明），原生 EDIT 只在编辑时出现，两边共用同一套几何：
// 左右内边距 editPadX、行高 editLineH、文字顶 =
// 框顶 + (框高-行高)/2。真框用 EM_SETMARGINS + EM_SETRECTNP
// 把格式化矩形钉到同一位置，假框按同一矩形画，点击进编辑/
// 失焦回假框时文字像素级不动。
const (
	editPadX     = 7  // 文字距框左/右边缘（96DPI 逻辑像素）
	editLineH    = 19 // fontBody 10pt 行高（96DPI）
	editMultiTop = 5  // 多行框（链接输入）文字距框顶
)

// editTextRect 单行输入框文字矩形（假框绘制与真框格式化共用）。
func editTextRect(r walk.Rectangle) walk.Rectangle {
	top := (r.Height - editLineH) / 2
	if top < 0 {
		top = 0
	}
	return rect(r.X+editPadX, r.Y+top, r.Width-2*editPadX, editLineH)
}

var (
	user32GetDpiForWindow = syscall.NewLazyDLL("user32.dll").NewProc("GetDpiForWindow")
	alignedEditRects      = map[win.HWND]walk.Rectangle{}
)

// alignEditText 把原生输入框的文字钉到与假框完全相同的位置。
// inset 为控件相对外框的内缩（单行框 1、多行链接框 0）。
// 同一矩形只发一次消息，避免 paint 内反复触发控件重绘。
func alignEditText(hwnd win.HWND, outer walk.Rectangle, inset int, multi bool) {
	if hwnd == 0 || outer.Width <= 0 || outer.Height <= 0 {
		return
	}
	key := outer
	if multi {
		key.Height = -key.Height // 与单行区分缓存
	}
	if alignedEditRects[hwnd] == key {
		return
	}
	alignedEditRects[hwnd] = key
	defer func() { _ = recover() }()
	scale := 1.0
	if dpi, _, _ := user32GetDpiForWindow.Call(uintptr(hwnd)); dpi > 0 {
		scale = float64(dpi) / 96.0
	}
	px := func(v int) int32 { return int32(float64(v)*scale + 0.5) }
	margin := px(editPadX - inset)
	if margin < 0 {
		margin = 0
	}
	const (
		emSetMargins = 0x00D3
		emSetRectNP  = 0x00B4
		ecLeft       = 0x0001
		ecRight      = 0x0002
	)
	win.SendMessage(hwnd, emSetMargins, ecLeft|ecRight,
		uintptr(uint32(margin)|uint32(margin)<<16))
	clientW := px(outer.Width - 2*inset)
	clientH := px(outer.Height - 2*inset)
	var top int32
	if multi {
		top = px(editMultiTop - inset)
	} else {
		top = px((outer.Height-editLineH)/2 - inset)
	}
	if top < 0 {
		top = 0
	}
	bottom := clientH
	if !multi {
		bottom = top + px(editLineH)
	}
	rc := win.RECT{Left: margin, Top: top, Right: clientW - margin, Bottom: bottom}
	win.SendMessage(hwnd, emSetRectNP, 0, uintptr(unsafe.Pointer(&rc)))
}

// ---------- 输入框：画布假框常态 + 原生 EDIT 仅编辑时 ----------
//
// 输入框文字闪跳根治（用户提了三四版，视频实证切换板块路径框/
// 尺寸框文字先白后暗、位置大小变）：旧逻辑常态显示原生 EDIT，
// 只在切换动画/下拉/滚动渐变带里换画布假框，两套渲染（原生
// ClearType/系统内边距 vs 画布 GDI drawText）交替接替，字重、
// 位置、亮度必然跳，动画结束原生框突然全亮接替，就是
// 「先白后暗」。v2.2.16 起假框随板块交替渐变、原生框动画期隐藏。
//
// 新逻辑与 UI 描述文字完全同路：常态一律画布绘制，固定
// fontBody/colText/editTextRect，整数坐标；切换交叉溶解时
// 假框在快照之下随新界面一起渐变（不浮在旧界面上）；原生 EDIT
// 只在点击假框/Tab 进入编辑时出现，失焦立即隐藏回画布文字。
// 滚动整数吸附（scroll.go），框/文字跟框走、大小位置恒定。
// 点击假框按点击位置落光标，粘贴/全选/右键菜单走原生控件；
// Tab 顺序按各页界面从上到下（editFields 顺序），隐藏控件会被
// 对话框管理器跳过，故子类化拦截 Tab/Escape 自行轮转。

// editField 一个输入框的统一描述（画布假框与原生控件共用）。
type editField struct {
	id      string
	line    *walk.LineEdit // 单行（与 text 二选一）
	text    *walk.TextEdit // 多行链接框
	r       walk.Rectangle // 画布坐标外框（整数）
	cue     string         // 空文本占位提示
	multi   bool
	enabled bool // false 时假框文字变灰、点击不进编辑
}

func (f editField) handle() win.HWND {
	if f.line != nil {
		return f.line.Handle()
	}
	if f.text != nil {
		return f.text.Handle()
	}
	return 0
}

func (f editField) textValue() string {
	if f.line != nil {
		return f.line.Text()
	}
	if f.text != nil {
		return f.text.Text()
	}
	return ""
}

func (f editField) visible() bool {
	if f.line != nil {
		return f.line.Visible()
	}
	if f.text != nil {
		return f.text.Visible()
	}
	return false
}

func (f editField) focused() bool {
	if f.line != nil {
		return f.line.Focused()
	}
	if f.text != nil {
		return f.text.Focused()
	}
	return false
}

func (f editField) setVisible(v bool) {
	if f.line != nil {
		f.line.SetVisible(v)
	} else if f.text != nil {
		f.text.SetVisible(v)
	}
}

func (f editField) setEnabled(v bool) {
	// walk SetEnabled 每次都同步重绘控件，paint 内调用必须守卫
	if f.line != nil && f.line.Enabled() != v {
		f.line.SetEnabled(v)
	} else if f.text != nil && f.text.Enabled() != v {
		f.text.SetEnabled(v)
	}
}

func (f editField) bounds() walk.Rectangle {
	if f.line != nil {
		return f.line.Bounds()
	}
	if f.text != nil {
		return f.text.Bounds()
	}
	return walk.Rectangle{}
}

func (f editField) setBounds(r walk.Rectangle) {
	if f.line != nil {
		f.line.SetBounds(r)
	} else if f.text != nil {
		f.text.SetBounds(r)
	}
}

func (f editField) bringToTop() {
	if f.line != nil {
		f.line.BringToTop()
	} else if f.text != nil {
		f.text.BringToTop()
	}
}

func (f editField) invalidate() {
	if f.line != nil {
		f.line.Invalidate()
	} else if f.text != nil {
		f.text.Invalidate()
	}
}

func (f editField) setFocus() {
	if f.line != nil {
		f.line.SetFocus()
	} else if f.text != nil {
		f.text.SetFocus()
	}
}

func (f editField) setSelection(start, end int) {
	if f.line != nil {
		f.line.SetTextSelection(start, end)
	} else if f.text != nil {
		f.text.SetTextSelection(start, end)
	}
}

// inset 原生控件相对外框的内缩：单行内缩 1px 给画布边框环，
// 多行链接框与外框重合（边框画在外框边缘，控件不盖文字区）。
func (f editField) inset() int {
	if f.multi {
		return 0
	}
	return 1
}

// nativeRect 原生控件的画布坐标矩形（钳制在参数栏/内容区内）。
func (f editField) nativeRect(page int) walk.Rectangle {
	if f.multi {
		return clampToParam(f.r)
	}
	return clampEditRect(page, f.r)
}

// editFields 当前页全部输入框，顺序即 Tab 顺序（界面从上到下）：
// 解析页 链接→输出目录；压缩页 宽→高→输出目录；补帧页
// 指定 FPS→输出目录；人声页 输出目录→预设名；其余页单个。
// 滚出视口的框布局矩形为零，不生成（Tab 自然跳过）。
func (a *App) editFields(l layout) []editField {
	var fs []editField
	add := func(f editField) {
		if f.handle() != 0 && f.r.Width > 2 && f.r.Height > 2 {
			fs = append(fs, f)
		}
	}
	switch a.page {
	case pageParse:
		add(editField{id: "parseLink", text: a.input, r: l.inputRect, multi: true, enabled: true})
		add(editField{id: "parseOutDir", line: a.parseOutDirEdit, r: l.outDirRect,
			cue: "粘贴或输入目录路径", enabled: !a.parsing})
	case pageVocal:
		add(editField{id: "vocalOutDir", line: a.vocalOutDirEdit, r: l.outDirRect,
			cue: "粘贴或输入目录路径", enabled: !a.separating})
		add(editField{id: "vocalPresetName", line: a.vocalPresetNameEdit, r: l.presetNameRect,
			cue: "预设名，如：我的常用", enabled: !a.separating})
	case pageCompress:
		add(editField{id: "compressW", line: a.compressWEdit, r: l.sizeWRect,
			cue: "宽", enabled: !a.compressing})
		add(editField{id: "compressH", line: a.compressHEdit, r: l.sizeHRect,
			cue: "高", enabled: !a.compressing})
		add(editField{id: "compressOutDir", line: a.compressOutDirEdit, r: l.outDirRect,
			cue: "粘贴或输入目录路径", enabled: !a.compressing && !a.compressToSource})
	case pageInterp:
		if a.interpTarget == 3 {
			add(editField{id: "interpFPS", line: a.interpFPSEdit, r: l.interpFPSRect,
				cue: "60", enabled: !a.interping})
		}
		add(editField{id: "interpOutDir", line: a.interpOutDirEdit, r: l.outDirRect,
			cue: "粘贴或输入目录路径", enabled: !a.interping})
	case pageSettings:
		add(editField{id: "settingsCache", line: a.cacheDirEdit, r: l.cacheRect,
			cue: "粘贴或输入目录路径", enabled: true})
	default:
		add(editField{id: "convertOutDir", line: a.outDirEdit, r: l.outDirRect,
			cue: "粘贴或输入目录路径", enabled: !a.converting})
	}
	return fs
}

// allEditControls 全部原生输入控件（不分页面），隐藏残留用。
func (a *App) allEditControls() []editField {
	return []editField{
		{id: "convertOutDir", line: a.outDirEdit},
		{id: "parseLink", text: a.input, multi: true},
		{id: "parseOutDir", line: a.parseOutDirEdit},
		{id: "vocalOutDir", line: a.vocalOutDirEdit},
		{id: "vocalPresetName", line: a.vocalPresetNameEdit},
		{id: "compressW", line: a.compressWEdit},
		{id: "compressH", line: a.compressHEdit},
		{id: "compressOutDir", line: a.compressOutDirEdit},
		{id: "interpFPS", line: a.interpFPSEdit},
		{id: "interpOutDir", line: a.interpOutDirEdit},
		{id: "settingsCache", line: a.cacheDirEdit},
	}
}

// editFieldAt 点击命中的当前页输入框假框。
func (a *App) editFieldAt(l layout, x, y int) (editField, bool) {
	for _, f := range a.editFields(l) {
		if x >= f.r.X && x < f.r.X+f.r.Width && y >= f.r.Y && y < f.r.Y+f.r.Height {
			return f, true
		}
	}
	return editField{}, false
}

// editFieldByID 按 id 取当前页输入框（当前布局矩形）。
func (a *App) editFieldByID(id string) (editField, bool) {
	if a.cw == nil {
		return editField{}, false
	}
	b := a.cw.Bounds()
	for _, f := range a.editFields(a.computeLayout(b.Width, b.Height)) {
		if f.id == id {
			return f, true
		}
	}
	return editField{}, false
}

// editScrollView 输入框所在的滚动视口（参数栏/设置页内容区）。
// 日志/列表/共享区里没有输入框，绝不能拿它们裁框（同
// buttonClipView 的教训）。横向重叠即认定，纵向完全滚出也
// 返回视口，供同步逻辑结束编辑。
func (a *App) editScrollView(l layout, r walk.Rectangle) (walk.Rectangle, bool) {
	for _, ar := range a.scrollAreas(l) {
		switch ar.id {
		case "settings", "vocalParam", "compressParam", "interpParam":
		default:
			continue
		}
		v := ar.view
		if r.X+r.Width > v.X && r.X < v.X+v.Width {
			return v, true
		}
	}
	return walk.Rectangle{}, false
}

// rectIntersect 两矩形交集，无交集返回零矩形。
func rectIntersect(a, b walk.Rectangle) walk.Rectangle {
	x := a.X
	if b.X > x {
		x = b.X
	}
	y := a.Y
	if b.Y > y {
		y = b.Y
	}
	x2 := a.X + a.Width
	if b.X+b.Width < x2 {
		x2 = b.X + b.Width
	}
	y2 := a.Y + a.Height
	if b.Y+b.Height < y2 {
		y2 = b.Y + b.Height
	}
	if x2 <= x || y2 <= y {
		return walk.Rectangle{}
	}
	return rect(x, y, x2-x, y2-y)
}

// paintInputBorders 画布绘制当前页全部输入框（边框+文字）：
// 常态与编辑时都画同一份固定字号/位置/颜色的文字，编辑时
// 原生控件盖在上面，失焦隐藏后假框原位露出，像素级不跳。
func (a *App) paintInputBorders(c *walk.Canvas, l layout) {
	a.paintEditFields(c, l, false)
}

// paintEditFields 绘制输入框层；onlyEditing 时只重绘编辑中
// 那一个的边框（滚动渐变层之后补画，边框不被渐变吞掉）。
func (a *App) paintEditFields(c *walk.Canvas, l layout, onlyEditing bool) {
	for _, f := range a.editFields(l) {
		if onlyEditing && f.id != a.editingEdit {
			continue
		}
		// 部分滚出滚动视口时裁剪到视口，配合边缘渐变彻底
		// 遮住再消失，半截假框不画到视口外
		var restoreClip func()
		if v, ok := a.editScrollView(l, f.r); ok &&
			(f.r.Y < v.Y || f.r.Y+f.r.Height > v.Y+v.Height) {
			restoreClip = clipTo(c, v)
		}
		if f.id == a.editingEdit && f.focused() {
			// 聚焦高亮：外扩 1px 红环 + 本圈红边，约 2px 宽看得清；
			// 失焦时外环区域由底色重绘自然清除，无残影。
			outer := rect(f.r.X-1, f.r.Y-1, f.r.Width+2, f.r.Height+2)
			aaStrokeRoundRect(c, colAccent, outer, 5, 1)
			roundRect(c, colField, colAccent, f.r, 4)
		} else {
			roundRect(c, colField, colBorder, f.r, 4)
		}
		text, col := f.textValue(), colText
		if !f.enabled {
			col = colDisabled
		}
		if text == "" {
			text = f.cue
			col = colHint
			if !f.enabled {
				col = colDisabled
			}
		}
		if text != "" {
			restore := clipTo(c, rect(f.r.X+2, f.r.Y+1, f.r.Width-4, f.r.Height-2))
			if f.multi {
				drawText(c, text, fontBody, col,
					rect(f.r.X+editPadX, f.r.Y+editMultiTop, f.r.Width-2*editPadX,
						f.r.Height-editMultiTop-4), fmtWrap)
			} else {
				drawText(c, text, fontBody, col, editTextRect(f.r), fmtLeft)
			}
			restore()
		}
		if restoreClip != nil {
			restoreClip()
		}
	}
}

// ---------- 原生控件区域裁剪（滚动时跟框走、部分滚出裁到视口） ----------

var user32SetWindowRgn = syscall.NewLazyDLL("user32.dll").NewProc("SetWindowRgn")

// setEditClipRegion 把原生控件裁剪到与滚动视口的交集：
// native/inter 均为画布坐标逻辑矩形，区域坐标换算为控件
// 窗口内物理像素，边缘分别取整不差像素。区域所有权归系统。
func setEditClipRegion(hwnd win.HWND, native, inter walk.Rectangle) {
	if hwnd == 0 || inter.Width <= 0 || inter.Height <= 0 {
		return
	}
	defer func() { _ = recover() }()
	scale := 1.0
	if dpi, _, _ := user32GetDpiForWindow.Call(uintptr(hwnd)); dpi > 0 {
		scale = float64(dpi) / 96.0
	}
	left := int32(float64(inter.X-native.X)*scale + 0.5)
	top := int32(float64(inter.Y-native.Y)*scale + 0.5)
	right := int32(float64(inter.X+inter.Width-native.X)*scale + 0.5)
	bottom := int32(float64(inter.Y+inter.Height-native.Y)*scale + 0.5)
	if right <= left || bottom <= top {
		return
	}
	if rgn := win.CreateRectRgn(left, top, right, bottom); rgn != 0 {
		user32SetWindowRgn.Call(uintptr(hwnd), uintptr(rgn), 1)
	}
}

// clearEditClipRegion 取消控件区域裁剪，恢复完整矩形。
func clearEditClipRegion(hwnd win.HWND) {
	if hwnd == 0 {
		return
	}
	defer func() { _ = recover() }()
	user32SetWindowRgn.Call(uintptr(hwnd), 0, 1)
}

// ---------- Tab/Escape 子类化拦截 ----------
//
// 原生控件常态隐藏，对话框管理器的 Tab 轮转会跳过隐藏控件，
// Tab 顺序就断了。子类化每个输入框：WM_GETDLGCODE 对 Tab/
// Escape 声明自己要键，WM_KEYDOWN 时自行轮转到下一个假框
// （显示+聚焦+全选）或失焦回画布；其余消息原样链回 walk
// 的窗口过程，粘贴/全选/IME 等原生行为不受影响。

type editKeyHooks struct {
	onTab    func(shift bool)
	onEscape func()
}

var (
	editOrigProcs  = map[win.HWND]uintptr{}
	editHookByHWND = map[win.HWND]editKeyHooks{}
	editHookProc   = syscall.NewCallback(editHookWndProc)
)

func editHookWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	h := win.HWND(hwnd)
	if msg == win.WM_GETDLGCODE && (wParam == win.VK_TAB || wParam == win.VK_ESCAPE) {
		return win.DLGC_WANTTAB | win.DLGC_WANTALLKEYS
	}
	if msg == win.WM_KEYDOWN {
		hooks := editHookByHWND[h]
		if wParam == win.VK_TAB && hooks.onTab != nil {
			hooks.onTab(win.GetKeyState(win.VK_SHIFT) < 0)
			return 0
		}
		if wParam == win.VK_ESCAPE && hooks.onEscape != nil {
			hooks.onEscape()
			return 0
		}
	}
	if orig := editOrigProcs[h]; orig != 0 {
		return win.CallWindowProc(orig, h, uint32(msg), wParam, lParam)
	}
	return win.DefWindowProc(h, uint32(msg), wParam, lParam)
}

// installEditKeyHooks 给输入框装 Tab/Escape 拦截（重复安装
// 只更新回调；设置窗缓存框每次新建，句柄复用时按当前窗口
// 过程是否已是拦截过程判断，不误用已销毁窗口的原过程）。
func installEditKeyHooks(hwnd win.HWND, hooks editKeyHooks) {
	if hwnd == 0 {
		return
	}
	editHookByHWND[hwnd] = hooks
	cur := win.GetWindowLongPtr(hwnd, win.GWLP_WNDPROC)
	if cur == editHookProc {
		return
	}
	editOrigProcs[hwnd] = cur
	win.SetWindowLongPtr(hwnd, win.GWLP_WNDPROC, editHookProc)
}

var cachedIBeamCursor walk.Cursor

// editIBeamCursor 假框悬停的 I 型光标（缓存，stock 光标不释放）。
func editIBeamCursor() walk.Cursor {
	if cachedIBeamCursor == nil {
		cachedIBeamCursor = walk.CursorIBeam()
	}
	return cachedIBeamCursor
}

// showEditContextMenu 右键假框：先激活原生控件，再把右键
// 菜单消息转发给它，粘贴/全选菜单与原生框完全一致。
// x,y 为所属画布逻辑坐标。
func showEditContextMenu(f editField, canvas win.HWND, x, y int) {
	if f.handle() == 0 || canvas == 0 {
		return
	}
	defer func() { _ = recover() }()
	origin := win.POINT{}
	if !win.ClientToScreen(canvas, &origin) {
		return
	}
	scale := 1.0
	if dpi, _, _ := user32GetDpiForWindow.Call(uintptr(f.handle())); dpi > 0 {
		scale = float64(dpi) / 96.0
	}
	sx := origin.X + int32(float64(x)*scale+0.5)
	sy := origin.Y + int32(float64(y)*scale+0.5)
	win.SendMessage(f.handle(), win.WM_CONTEXTMENU, uintptr(f.handle()),
		uintptr(uint32(sx&0xFFFF)|uint32(sy&0xFFFF)<<16))
}

// ---------- 数据 ----------

const (
	stPending = iota
	stConverting
	stDone
	stFailed
)

type Item struct {
	path   string
	title  string
	sub    string
	format string
	cover  *walk.Bitmap
	state  int
	errMsg string
}

// vocalPreset 人声分离保存的设置预设（存 settings.json）。
type vocalPreset struct {
	Name      string  `json:"name"`
	Model     string  `json:"model"` // 模型文件名
	Format    int     `json:"format"`
	Segment   int     `json:"segment"`
	Overlap   float64 `json:"overlap"`
	UseGPU    bool    `json:"useGPU"`
	Only      string  `json:"only"`
	Sample30  bool    `json:"sample30"`
	BitDepth  string  `json:"bitDepth"`
	Normalize bool    `json:"normalize"`
}

type settings struct {
	OutDir      string `json:"outDir"`
	ParseOutDir string `json:"parseOutDir"`
	ExportCover bool   `json:"exportCover"`
	Remember    bool   `json:"remember"`
	// 赞赏弹窗每日计数（转换+解析共用），与「记住参数」开关无关，始终持久化。
	DonateDate      string `json:"donateDate"`
	DonateCount     int    `json:"donateCount"`
	DonateShownDate string `json:"donateShownDate"`
	// v2.2.0 人声分离与设置页（始终持久化，改动即时保存）
	VocalOutDir      string `json:"vocalOutDir"`
	VocalFormat      int    `json:"vocalFormat"` // 0 WAV 1 MP3
	DefaultPage      int    `json:"defaultPage"` // 启动默认打开的界面
	RemoveDone       bool   `json:"removeDone"`  // 处理完成后从列表移除
	DeviceMode       int    `json:"deviceMode"`  // 0 自动GPU 1 强制GPU 2 CPU
	SmoothPriority   bool   `json:"smoothPriority"`
	EngineThreads    int    `json:"engineThreads"`   // 0 自动
	CooldownWorkMin  int    `json:"cooldownWorkMin"` // 0 关
	CooldownRestMin  int    `json:"cooldownRestMin"`
	CacheDir         string `json:"cacheDir"`
	CompressOutDir   string `json:"compressOutDir"`
	CompressPreset   int    `json:"compressPreset"`
	CompressQuality  int    `json:"compressQuality"`
	CompressFormat   int    `json:"compressFormat"`
	CompressToSource bool   `json:"compressToSource"` // 输出到原路径
	// CompressDefaultHigh v2.2.2 起默认高质量的一次性迁移标记：
	// 旧版默认均衡会被自动存盘，升级时把存量非自定义档一次性切到
	// 高质量；之后用户再选其他档正常保存、不再覆盖。
	CompressDefaultHigh bool `json:"compressDefaultHigh"`
	// 人声分离丰富选项（UVR 式，始终持久化）
	VocalModel       string        `json:"vocalModel"`
	VocalSegment     int           `json:"vocalSegment"`
	VocalOverlap     float64       `json:"vocalOverlap"` // -1 表示 Default
	VocalNoGPU       bool          `json:"vocalNoGPU"`   // 反存：零值即默认开 GPU
	VocalOnly        string        `json:"vocalOnly"`    // both|vocals|instrumental
	VocalSample30    bool          `json:"vocalSample30"`
	VocalBitDepth    string        `json:"vocalBitDepth"`
	VocalNormalize   bool          `json:"vocalNormalize"`
	VocalNoNormalize bool          `json:"vocalNoNormalize"` // 反存：零值即默认开标准化`
	VocalPresets     []vocalPreset `json:"vocalPresets"`
	VocalPresetName  string        `json:"vocalPresetName"`
	CloseToTray      bool          `json:"closeToTray"` // 关闭主面板最小化到托盘（默认 false=退出）
	// 视频补帧页（始终持久化）
	InterpOutDir    string `json:"interpOutDir"`
	InterpModel     string `json:"interpModel"`
	InterpTarget    int    `json:"interpTarget"` // 0=30 1=60 2=120 3=指定
	InterpCustomFPS int    `json:"interpCustomFPS"`
	InterpSceneOff  bool   `json:"interpSceneOff"` // 反存：零值即默认开转场识别
	InterpDedupOff  bool   `json:"interpDedupOff"` // 反存：零值即默认先去重
	InterpDedupMode int    `json:"interpDedupMode"`
	PageLayoutV2    bool   `json:"pageLayoutV2"`   // 导航加补帧页后默认页下标迁移标记
	UpdateCheckOff  bool   `json:"updateCheckOff"` // 反存：零值即默认启动检查更新
}

// ParseItem 视频解析列表行。
type ParseItem struct {
	url      string
	title    string
	sub      string
	platform string
	cover    *walk.Bitmap
	state    int
	progress float64 // 下载进度 0..1，未知为 -1
	size     int64
	errMsg   string
	outPath  string
}

const (
	pageConvert = iota
	pageParse
	pageVocal
	pageCompress
	pageInterp
	pageSettings
)

const stCancelled = 4

type App struct {
	mw                *walk.MainWindow
	host              *walk.Composite // 无布局宿主：画布与原生输入框都挂它下面，手动定位
	cw                *walk.CustomWidget
	updateBanner      *walk.CustomWidget // 顶部更新横幅（独立画布，出现时主画布平滑下移）
	fitCanvas         func()             // 主窗布局函数（横幅动画/缩放共用）
	update            updateBannerState  // 更新横幅状态（update.go）
	settingsOpen      bool               // 设置弹窗打开中（红框淡出、原板块不切换）
	updateDownloading bool               // 软件内下载更新包中
	updateDownloadPct int                // 下载百分比（按钮文字实时显示）
	updateDownloadBps float64            // 下载速度 B/s（按钮文字实时显示）
	updatePhase       string             // 下载后阶段文字（替换中/重启中）
	settingsDlg       *settingsDialogState

	fitting          bool // fitCanvas 重入保护
	paintCrashLogged bool // paint panic 只记录/弹窗一次，避免刷屏

	page    int
	navAnim navAnimState // 导航切换动效（nav_anim.go）

	items    []*Item
	selected map[int]bool
	scrollPx int

	parseItems    []*ParseItem
	parseSelected map[int]bool
	parseScroll   int
	input         *walk.TextEdit

	// 输出目录可编辑输入框（每页一个原生 LineEdit，叠在自绘参数栏上）
	outDirEdit          *walk.LineEdit
	parseOutDirEdit     *walk.LineEdit
	vocalOutDirEdit     *walk.LineEdit
	compressOutDirEdit  *walk.LineEdit
	interpOutDirEdit    *walk.LineEdit
	interpFPSEdit       *walk.LineEdit
	compressWEdit       *walk.LineEdit
	compressHEdit       *walk.LineEdit
	vocalPresetNameEdit *walk.LineEdit
	cacheDirEdit        *walk.LineEdit
	editingEdit         string         // 正在编辑的输入框 id，空=全是画布假框
	editClipID          string         // 已设区域裁剪的输入框 id
	editClipRect        walk.Rectangle // 其裁剪交集（画布坐标），零=未裁剪
	suppressPresetSave  bool           // 预设名回车已保存，失焦那次别重复存

	hoverID   string
	pressedID string
	hoverRow  int

	converting bool
	progress   float64 // 0..1，-1 表示不显示
	status     string  // 参数栏状态行
	statusBar  string  // 底部状态栏
	logLines   []string

	parsing       bool
	parseProgress float64
	parseStatus   string
	parseLogLines []string

	outDir      string
	parseOutDir string
	exportCover bool
	remember    bool

	// 人声分离页
	vocalItems    []*VocalItem
	vocalSelected map[int]bool
	vocalScroll   int
	separating    bool
	vocalProgress float64
	vocalStatus   string
	vocalLogLines []string
	vocalOutDir   string
	vocalFormat   int // 0 WAV 1 FLAC 2 MP3
	vocalCancel   context.CancelFunc
	// 人声分离丰富选项
	vocalModels      []vocalModel
	vocalModelPath   string
	vocalSegment     int     // 128/256/512
	vocalOverlap     float64 // -1 Default，否则 0.25/0.5/0.75
	vocalUseGPU      bool
	vocalOnly        string // both|vocals|instrumental
	vocalSample30    bool
	vocalBitDepth    string // pcm16|pcm24|pcm32|float
	vocalNormalize   bool
	vocalPresets     []vocalPreset
	vocalPresetName  string
	vocalParamScroll int

	// 视频压缩页
	compressItems       []*CompressItem
	compressSelected    map[int]bool
	compressScroll      int
	compressing         bool
	compressProgress    float64
	compressStatus      string
	compressLogLines    []string
	compressOutDir      string
	compressPreset      int
	compressQuality     int
	compressMute        bool
	compressKeepRatio   bool
	compressRotate      int
	compressFlip        int
	compressFPS         int
	compressFormat      int
	compressToSource    bool
	compressDefaultHigh bool
	compressCancel      context.CancelFunc
	draggingQuality     bool
	compressOrigW       int // 当前预览视频原宽高（比例锁定换算基准）
	compressOrigH       int

	// 视频补帧页
	interpItems       []*CompressItem
	interpSelected    map[int]bool
	interpScroll      int
	interping         bool
	interpProgress    float64
	interpStatus      string
	interpLogLines    []string
	interpOutDir      string
	interpModelID     string
	interpTarget      int // 0=30 1=60 2=120 3=指定
	interpCustomFPS   int
	interpScene       bool
	interpDedup       bool
	interpDedupMode   int
	interpCancel      context.CancelFunc
	interpParamScroll int

	// 设置页（持久化到 settings.json）
	defaultPage     int
	removeDone      bool
	deviceMode      int
	smoothPriority  bool
	engineThreads   int
	cooldownWorkMin int
	cooldownRestMin int
	cacheDir        string
	gpuNames        []string
	processSince    time.Time // 连续处理起始（降温休息用）

	donateDate      string
	donateCount     int
	donateShownDate string

	listRect   walk.Rectangle // 最近一次绘制的列表视口
	lastClickT time.Time
	lastClickI int

	// 自绘下拉层 / Toast / 统一进度条
	dropdown          dropdownState
	toastText         string
	toastStart        time.Time
	lastToastRect     walk.Rectangle
	progPhase         float64
	lastProgRect      walk.Rectangle
	convertProgState  int
	parseProgState    int
	vocalProgState    int
	compressProgState int
	interpProgState   int
	// progDisp 各页进度条实际绘制值（0..1）：百分比数字先变，
	// 条身由定时器 ease 追赶目标值，不跳变。下标为 page 常量，
	// 预留到 8 页，后续新增板块直接复用同一套平滑逻辑。
	progDisp [8]float64
	// 质量滑杆动画：qualityDisp 为滑杆绘制位置，选预设时平滑滑向锚点。
	qualityDisp     float64
	lastQualityRect walk.Rectangle
	// 截断文本悬停横向滚动（marquee）
	mouseX, mouseY   int
	mouseSeen        bool
	marquee          marqueeState
	lastStripRepaint time.Time
	textWidthCache   map[textMeasureKey]int

	// 统一滚动系统（scroll.go）
	settingsScroll      int
	compressParamScroll int
	scrollTargets       map[string]float64       // 各滚动区平滑动画目标（键 页/id）
	scrollPos           map[string]float64       // 各滚动区浮点位置（亚像素渲染，键 页/id）
	scrollVel           map[string]float64       // 兼容旧清理路径（有限时长缓动后不再用速度状态）
	scrollAnimFrom      map[string]float64       // 各滚动区缓动起点位置
	scrollAnimStart     map[string]time.Time     // 各滚动区缓动开始时刻
	scrollAnimDur       map[string]time.Duration // 各滚动区缓动时长（滚轮 250ms/惯性 350ms）
	lastScrollStep      time.Time                // 兼容字段
	dragScrollID        string                   // 正在拖的滚动条区域 id
	dragGrabDY          int                      // 抓取点距滑块顶的偏移
	dragScrollKey       string                   // 拖动中的滚动区键（松手惯性用）
	dragScrollLastPos   float64                  // 拖动采样位置
	dragScrollLastT     time.Time                // 拖动采样时刻
	dragScrollVel       float64                  // 拖动采样速度 px/s（松手后继续惯性）
	logScrollPx         map[int]int              // 各页日志滚动像素
	logFollow           map[int]bool             // 各页日志是否自动跟随底部
	lastLogClickT       time.Time                // 日志区双击检测
	lastLogClickPage    int

	// 系统托盘（tray.go）
	closeToTray     bool // 关闭主面板：true 最小化到托盘，false 退出（默认）
	autoCheckUpdate bool // 启动静默检查更新（默认开）
	trayIcon        *walk.NotifyIcon
	forceQuit       bool
	trayHintShown   bool
	lastTrayTip     string
}

// marqueeState 当前悬停滚动的截断文本（同一时刻只滚一处）。
type marqueeState struct {
	key   string
	since time.Time // 开始悬停时刻（滚动相位基准）
	seen  time.Time // 最近一次 paint 确认该元素仍在画（防切页后残留）
	rect  walk.Rectangle
	done  bool // 已滚满轮次冻结，等鼠标动一下再重播
}

type textMeasureKey struct {
	font *walk.Font
	text string
}

// 进度状态（统一进度条空闲/运行/完成/失败/取消）
const (
	progIdle = iota
	progRunning
	progDone
	progFailed
	progCancelled
)

// invalidate 请求画布重绘但不擦除背景：walk 的 Invalidate 固定 bErase=true，
// 会先用窗口类默认白色画刷擦一遍再画深色界面，鼠标移动时就是「插黑/全白闪」。
// 这里直接 InvalidateRect(bErase=false)，配合 PaintBuffered 双缓冲彻底消闪。
func (a *App) invalidate() {
	if a.cw != nil {
		win.InvalidateRect(a.cw.Handle(), nil, false)
	}
}

// invalidateRect 请求重绘（保留签名兼容各调用点）。真机重影根因：
// walk PaintBuffered 局部重绘时把缓冲位图缩到更新区大小并用
// SetViewportOrgEx 平移原点，GDI 绘制跟随平移，但 GDI+
// （aaRoundRect 按钮/卡片/滑杆等抗锯齿层）不跟随视口原点，
// 形状被平移出更新区裁掉、旧帧残留，与 GDI 文字叠成双层重影
// （参数栏滚动最明显，滚回顶部全量重绘才恢复）。改为整画布
// 重绘：paint 先整区填背景再单层绘制，双缓冲消闪，绝无残留。
func (a *App) invalidateRect(r walk.Rectangle) {
	if r.Width <= 0 || r.Height <= 0 {
		return
	}
	a.invalidate()
}

// hideWindowCmd 隐藏引擎子进程（ffmpeg/ffprobe/python 等控制台程序）的
// 黑色控制台弹窗：CREATE_NO_WINDOW + HideWindow 双保险。
// 注意 explorer 是 GUI 程序、没有控制台，绝不能套这个（会把文件夹窗口也藏掉）。
func hideWindowCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
}

func (a *App) logf(format string, args ...interface{}) {
	line := time.Now().Format("15:04:05") + "  " + fmt.Sprintf(format, args...)
	appendRunLog("音乐转换", line)
	a.logLines = append(a.logLines, line)
	if len(a.logLines) > 200 {
		a.logLines = a.logLines[len(a.logLines)-200:]
	}
}

func (a *App) parseLogf(format string, args ...interface{}) {
	line := time.Now().Format("15:04:05") + "  " + fmt.Sprintf(format, args...)
	appendRunLog("视频解析", line)
	a.parseLogLines = append(a.parseLogLines, line)
	if len(a.parseLogLines) > 200 {
		a.parseLogLines = a.parseLogLines[len(a.parseLogLines)-200:]
	}
}

// settingsPath 设置文件路径。目录名保留旧版 NCMConverter，
// 改名豆奶Toolkit 后旧设置（输出目录/托盘行为等）直接沿用，不丢。
func settingsPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "NCMConverter", "settings.json")
}

// desktopDir 返回当前用户桌面路径。OneDrive 等重定向桌面时，
// 优先读注册表 Shell Folders 的 Desktop 值，读不到回退 ~/Desktop。
func desktopDir() string {
	if k, err := registry.OpenKey(registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Explorer\Shell Folders`,
		registry.QUERY_VALUE); err == nil {
		v, _, err := k.GetStringValue("Desktop")
		k.Close()
		if err == nil && v != "" {
			return filepath.Clean(os.ExpandEnv(v))
		}
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Desktop")
}

// sanitizeOutDir 校验已保存的输出目录：为空、旧版音乐文件夹、或路径已不存在/
// 不是文件夹（例如从别的电脑拷来的写死路径 C:\\Users\\别人\\Desktop）时，
// 回退到本机检测到的桌面，绝不静默输出到不存在的目录。
func sanitizeOutDir(saved, desktop string) string {
	if saved == "" || isOldDefaultMusicDir(saved) {
		return desktop
	}
	if info, err := os.Stat(saved); err != nil || !info.IsDir() {
		return desktop
	}
	return saved
}

// isOldDefaultMusicDir 判断保存的目录是否为旧版默认的音乐文件夹（迁移用）。
func isOldDefaultMusicDir(dir string) bool {
	home, err := os.UserHomeDir()
	if err != nil || dir == "" {
		return false
	}
	old := filepath.Join(home, "Music")
	return strings.EqualFold(filepath.Clean(dir), filepath.Clean(old))
}

func (a *App) loadSettings() {
	// 滑杆绘制位置与最终质量对齐（无设置文件提前返回时也生效）。
	defer func() { a.qualityDisp = float64(a.compressQuality) }()
	// 四页默认输出目录 = 本机检测到的桌面（注册表 Shell Folders Desktop，
	// 含 OneDrive 重定向；读不到回退 ~/Desktop），绝不写死用户名。
	desktop := desktopDir()
	a.outDir = desktop
	a.parseOutDir = desktop
	a.exportCover = false // 封面默认只嵌进音乐文件，不再单独导出一张图
	a.remember = true
	a.vocalOutDir = desktop
	a.compressOutDir = desktop
	// 默认压缩质量 = 高质量档（锚点 80），新装/无设置文件时生效；
	// 已保存的档位选择不覆盖（见下方迁移逻辑）。
	a.compressPreset = 2
	a.compressQuality = presetQuality(2)
	a.compressDefaultHigh = true // 无设置文件时已是高质量默认
	a.compressKeepRatio = true
	a.interpOutDir = desktop
	a.interpModelID = interp.Models[0].ID
	a.interpTarget = 1 // 60fps
	a.interpCustomFPS = 60
	a.interpScene = true
	a.interpDedup = true
	a.cooldownRestMin = 3
	a.autoCheckUpdate = true // 启动检查更新默认开
	a.cacheDir = defaultCacheDir()
	// 条目1/2：默认打开界面=音乐转换，计算设备=自动优先 GPU。
	a.defaultPage = pageConvert
	a.deviceMode = 0
	// 人声分离默认选项
	a.vocalFormat = 0 // WAV
	a.vocalSegment = 256
	a.vocalOverlap = -1 // Default
	a.vocalUseGPU = true
	a.vocalOnly = "both"
	a.vocalBitDepth = "pcm16"
	a.vocalNormalize = true // 标准化防爆音默认开
	data, err := os.ReadFile(settingsPath())
	if err != nil {
		return
	}
	var s settings
	if json.Unmarshal(data, &s) != nil {
		return
	}
	a.remember = s.Remember
	a.donateDate = s.DonateDate
	a.donateCount = s.DonateCount
	a.donateShownDate = s.DonateShownDate
	a.vocalOutDir = sanitizeOutDir(s.VocalOutDir, desktop)
	if s.VocalFormat >= 0 && s.VocalFormat <= 2 {
		a.vocalFormat = s.VocalFormat
	}
	// 已保存值越界（旧版/损坏设置）时回退默认值，不带病启动。
	// 导航新增「视频补帧」后页下标后移一位：旧设置（无标记）
	// 的默认页 >=4 自动 +1，不串页。
	dp := s.DefaultPage
	if !s.PageLayoutV2 && dp >= 4 {
		dp++
	}
	if dp >= pageConvert && dp <= pageInterp {
		a.defaultPage = dp
	}
	a.interpOutDir = sanitizeOutDir(s.InterpOutDir, desktop)
	if s.InterpModel != "" {
		a.interpModelID = interp.ModelByID(s.InterpModel).ID
	}
	if s.InterpTarget >= 0 && s.InterpTarget <= 3 {
		a.interpTarget = s.InterpTarget
	}
	if s.InterpCustomFPS >= 1 && s.InterpCustomFPS <= 240 {
		a.interpCustomFPS = s.InterpCustomFPS
	}
	a.interpScene = !s.InterpSceneOff
	a.interpDedup = !s.InterpDedupOff
	if s.InterpDedupMode == 0 || s.InterpDedupMode == 1 {
		a.interpDedupMode = s.InterpDedupMode
	}
	a.removeDone = s.RemoveDone
	a.closeToTray = s.CloseToTray
	a.autoCheckUpdate = !s.UpdateCheckOff
	if s.DeviceMode >= 0 && s.DeviceMode <= 2 {
		a.deviceMode = s.DeviceMode
	}
	a.smoothPriority = s.SmoothPriority
	a.engineThreads = s.EngineThreads
	a.cooldownWorkMin = s.CooldownWorkMin
	if s.CooldownRestMin > 0 {
		a.cooldownRestMin = s.CooldownRestMin
	}
	if s.CacheDir != "" {
		a.cacheDir = s.CacheDir
	}
	a.compressOutDir = sanitizeOutDir(s.CompressOutDir, desktop)
	// 压缩预设只剩极致/均衡/高质量三档（旧「自定义」档已删除）：
	// 旧设置存了自定义（3）时保留其滑杆质量值，档位按质量区间自动归档；
	// 存了三档之一时质量取该档锚点（旧版非自定义时滑杆本就禁用在锚点）。
	if s.CompressPreset == 3 {
		q := s.CompressQuality
		if q < 0 {
			q = 0
		}
		if q > 100 {
			q = 100
		}
		a.compressQuality = q
		a.compressPreset = qualityPreset(q)
	} else if s.CompressPreset >= 0 && s.CompressPreset <= 2 {
		a.compressPreset = s.CompressPreset
		a.compressQuality = presetQuality(s.CompressPreset)
	}
	a.compressDefaultHigh = s.CompressDefaultHigh
	if !s.CompressDefaultHigh && s.CompressPreset != 3 {
		// 一次性迁移：旧默认均衡（或极致）切到高质量默认；
		// 自定义质量按上条保留，不覆盖。之后保存即写标记。
		a.compressPreset = 2
		a.compressQuality = presetQuality(2)
		a.compressDefaultHigh = true
	}
	if s.CompressFormat >= 0 && s.CompressFormat <= 3 {
		a.compressToSource = s.CompressToSource
	}
	// 人声分离丰富选项恢复（逐项校验，坏值回退默认）
	a.vocalModelPath = s.VocalModel
	if s.VocalSegment == 128 || s.VocalSegment == 256 || s.VocalSegment == 512 {
		a.vocalSegment = s.VocalSegment
	}
	if s.VocalOverlap == -1 || s.VocalOverlap == 0.25 || s.VocalOverlap == 0.5 || s.VocalOverlap == 0.75 {
		a.vocalOverlap = s.VocalOverlap
	}
	a.vocalUseGPU = !s.VocalNoGPU
	if a.deviceMode == 2 {
		a.vocalUseGPU = false
	}
	switch s.VocalOnly {
	case "both", "vocals", "instrumental":
		a.vocalOnly = s.VocalOnly
	}
	a.vocalSample30 = s.VocalSample30
	switch s.VocalBitDepth {
	case "pcm16", "pcm24", "pcm32", "float":
		a.vocalBitDepth = s.VocalBitDepth
	}
	a.vocalNormalize = !s.VocalNoNormalize
	a.vocalPresets = s.VocalPresets
	a.vocalPresetName = s.VocalPresetName
	if s.Remember {
		// 已保存目录仍存在才用；不存在（写死他人路径/已删除）回退检测桌面。
		a.outDir = sanitizeOutDir(s.OutDir, desktop)
		if s.ParseOutDir == "" {
			a.parseOutDir = a.outDir
		} else {
			a.parseOutDir = sanitizeOutDir(s.ParseOutDir, desktop)
		}
		a.exportCover = s.ExportCover
	}
}

func (a *App) saveSettings() {
	p := settingsPath()
	if p == "" {
		return
	}
	os.MkdirAll(filepath.Dir(p), 0755)
	s := settings{
		Remember:            a.remember,
		DonateDate:          a.donateDate,
		DonateCount:         a.donateCount,
		DonateShownDate:     a.donateShownDate,
		VocalOutDir:         a.vocalOutDir,
		VocalFormat:         a.vocalFormat,
		DefaultPage:         a.defaultPage,
		RemoveDone:          a.removeDone,
		CloseToTray:         a.closeToTray,
		UpdateCheckOff:      !a.autoCheckUpdate,
		DeviceMode:          a.deviceMode,
		SmoothPriority:      a.smoothPriority,
		EngineThreads:       a.engineThreads,
		CooldownWorkMin:     a.cooldownWorkMin,
		CooldownRestMin:     a.cooldownRestMin,
		CacheDir:            a.cacheDir,
		CompressOutDir:      a.compressOutDir,
		CompressPreset:      a.compressPreset,
		CompressQuality:     a.compressQuality,
		CompressFormat:      a.compressFormat,
		CompressToSource:    a.compressToSource,
		CompressDefaultHigh: a.compressDefaultHigh,
		VocalModel:          a.vocalModelPath,
		VocalSegment:        a.vocalSegment,
		VocalOverlap:        a.vocalOverlap,
		VocalNoGPU:          !a.vocalUseGPU,
		VocalOnly:           a.vocalOnly,
		VocalSample30:       a.vocalSample30,
		VocalBitDepth:       a.vocalBitDepth,
		VocalNormalize:      a.vocalNormalize,
		VocalNoNormalize:    !a.vocalNormalize,
		VocalPresets:        a.vocalPresets,
		VocalPresetName:     a.vocalPresetName,
		InterpOutDir:        a.interpOutDir,
		InterpModel:         a.interpModelID,
		InterpTarget:        a.interpTarget,
		InterpCustomFPS:     a.interpCustomFPS,
		InterpSceneOff:      !a.interpScene,
		InterpDedupOff:      !a.interpDedup,
		InterpDedupMode:     a.interpDedupMode,
		PageLayoutV2:        true,
	}
	if a.remember {
		s.OutDir = a.outDir
		s.ParseOutDir = a.parseOutDir
		s.ExportCover = a.exportCover
	}
	data, _ := json.Marshal(s)
	os.WriteFile(p, data, 0644)
}

// ---------- 赞赏弹窗每日计数 ----------
// 规则：音乐转换成功 1 个文件、视频解析成功 1 条链接各计 1 次（共用计数）；
// 当天累计满 2 次后，在当前批次全部完成时自动弹一次，每天只弹一次，次日重置。

func todayStr() string {
	return time.Now().Format("2006-01-02")
}

// noteSuccess 记录一次成功（须在 UI 线程调用）。
func (a *App) noteSuccess() {
	today := todayStr()
	if a.donateDate != today {
		a.donateDate = today
		a.donateCount = 0
	}
	a.donateCount++
}

// maybeShowDonate 批次结束时调用：达到条件则弹赞赏窗并标记今日已弹。
func (a *App) maybeShowDonate() {
	today := todayStr()
	if a.donateDate != today {
		a.donateDate = today
		a.donateCount = 0
	}
	a.saveSettings()
	if a.donateCount >= 2 && a.donateShownDate != today {
		a.donateShownDate = today
		a.saveSettings()
		a.showDonateDialog()
	}
}

// ---------- 文件添加 ----------

func makeThumb(imgBytes []byte) *walk.Bitmap {
	if len(imgBytes) == 0 {
		return nil
	}
	img, _, err := image.Decode(bytes.NewReader(imgBytes))
	if err != nil {
		return nil
	}
	// 中心裁成正方形后缩到 80x80（显示 40x40，留一倍清晰度）
	b := img.Bounds()
	side := b.Dx()
	if b.Dy() < side {
		side = b.Dy()
	}
	x0 := b.Min.X + (b.Dx()-side)/2
	y0 := b.Min.Y + (b.Dy()-side)/2
	const n = 80
	thumb := image.NewRGBA(image.Rect(0, 0, n, n))
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			thumb.Set(x, y, img.At(x0+x*side/n, y0+y*side/n))
		}
	}
	bmp, err := walk.NewBitmapFromImage(thumb)
	if err != nil {
		return nil
	}
	return bmp
}

func (a *App) addPaths(paths []string) {
	var files []string
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		if info.IsDir() {
			filepath.Walk(p, func(q string, fi os.FileInfo, err error) error {
				if err == nil && !fi.IsDir() && strings.HasSuffix(strings.ToLower(q), ".ncm") {
					files = append(files, q)
				}
				return nil
			})
		} else if strings.HasSuffix(strings.ToLower(p), ".ncm") {
			files = append(files, p)
		}
	}
	added := 0
	for _, p := range files {
		dup := false
		for _, it := range a.items {
			// Windows 路径大小写不敏感，去重也按大小写不敏感比
			if strings.EqualFold(filepath.Clean(it.path), filepath.Clean(p)) {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		it := &Item{path: p, state: stPending}
		base := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
		meta, img, err := core.ReadMeta(p)
		if err != nil {
			it.title = base
			it.sub = filepath.Base(p)
			it.state = stFailed
			it.errMsg = err.Error()
		} else {
			it.title = meta.MusicName
			if it.title == "" {
				it.title = base
			}
			it.format = strings.ToUpper(meta.Format)
			if it.format == "" {
				it.format = "MP3"
			}
			parts := []string{}
			if names := meta.ArtistNames(); len(names) > 0 {
				parts = append(parts, strings.Join(names, " / "))
			}
			if meta.Album != "" {
				parts = append(parts, meta.Album)
			}
			parts = append(parts, it.format)
			it.sub = strings.Join(parts, "  ·  ")
			it.cover = makeThumb(img)
		}
		a.items = append(a.items, it)
		added++
	}
	if added > 0 {
		a.logf("已添加 %d 个文件（共 %d 个）", added, len(a.items))
		a.statusBar = fmt.Sprintf("已添加 %d 个文件", added)
	} else if len(paths) > 0 {
		a.statusBar = "没有可添加的 .ncm 文件"
		a.showToast(a.statusBar)
	}
	a.invalidate()
}

func (a *App) removeItems(pred func(i int, it *Item) bool) {
	kept := a.items[:0]
	for i, it := range a.items {
		if pred(i, it) {
			if it.cover != nil {
				it.cover.Dispose()
			}
		} else {
			kept = append(kept, it)
		}
	}
	a.items = kept
	a.selected = map[int]bool{}
	a.clampScroll()
	a.invalidate()
}

func (a *App) clampScroll() {
	max := len(a.items)*(rowH+rowGap) - a.listRect.Height
	if max < 0 {
		max = 0
	}
	if a.scrollPx > max {
		a.scrollPx = max
	}
	if a.scrollPx < 0 {
		a.scrollPx = 0
	}
}

// ---------- 布局 ----------

type button struct {
	id      string
	rect    walk.Rectangle
	label   string
	kind    int // 0 普通 1 强调 2 侧栏入口 3 紧凑工具栏 4 开关行
	enabled bool
	checked bool // 开关行用
}

const (
	btnNormal = iota
	btnAccent
	btnSidebar
	btnCompact
	btnToggle
	btnNav
)

type layout struct {
	w, h           int
	buttons        []button
	listRect       walk.Rectangle
	logRect        walk.Rectangle
	progRect       walk.Rectangle
	inputRect      walk.Rectangle
	outDirRect     walk.Rectangle
	cacheRect      walk.Rectangle
	sizeWRect      walk.Rectangle
	sizeHRect      walk.Rectangle
	previewRect    walk.Rectangle
	metaRect       walk.Rectangle
	disclaimerRect walk.Rectangle
	statusRect     walk.Rectangle // 参数栏状态行（开始按钮下方）
	presetNameRect walk.Rectangle // 人声分离预设名输入框
	interpFPSRect  walk.Rectangle // 补帧指定帧率输入框
	paramViewH     int            // 参数栏可滚动视口高度（人声分离页）
}

func rect(x, y, w, h int) walk.Rectangle {
	return walk.Rectangle{X: x, Y: y, Width: w, Height: h}
}

// authorNameRect 作者署名位置：底部入口上方 24px；与最后一个导航
// 板块「视频补帧」（y 248 高 40，底边 288）至少留 8px 间距，
// 空间不足返回 ok=false 隐藏署名。
func authorNameRect(contentH int) (walk.Rectangle, bool) {
	y := contentH - 12 - 5*34 - 24
	if y < 288+8 {
		return walk.Rectangle{}, false
	}
	return rect(16, y, navW-32, 16), true
}

func (a *App) computeLayout(w, h int) layout {
	// 小尺寸下限钳制：窗口创建初期/缩放瞬间尺寸可能为 0 或极小，
	// 钳到安全下限避免负宽高矩形传给 GDI。
	if w < 640 {
		w = 640
	}
	if h < 400 {
		h = 400
	}
	navW, paramW = responsiveWidths(w)
	l := layout{w: w, h: h}
	contentH := h - statusH

	// 左导航功能页切换
	l.buttons = append(l.buttons,
		button{"navConvert", rect(8, 72, navW-16, 40), "音乐转换", btnNav, true, a.page == pageConvert},
		button{"navParse", rect(8, 116, navW-16, 40), "视频解析", btnNav, true, a.page == pageParse},
		button{"navVocal", rect(8, 160, navW-16, 40), "人声分离", btnNav, true, a.page == pageVocal},
		button{"navCompress", rect(8, 204, navW-16, 40), "视频压缩", btnNav, true, a.page == pageCompress},
		button{"navInterp", rect(8, 248, navW-16, 40), "视频补帧", btnNav, true, a.page == pageInterp},
	)
	// 左导航底部入口（赞赏作者在最上）
	navBtns := []struct{ id, label string }{
		{"settings", "设置"},
		{"donate", "赞赏作者"},
		{"openOut", "打开输出文件夹"},
		{"help", "使用说明"},
		{"about", "关于"},
	}
	y := contentH - 12 - len(navBtns)*34
	for _, nb := range navBtns {
		checked := false // 设置是弹窗，不占板块选中态
		l.buttons = append(l.buttons, button{nb.id, rect(12, y, navW-24, 30), nb.label, btnSidebar, true, checked})
		y += 34
	}

	px := navW + 14
	pw := paramW - 28
	cx := navW + paramW + 14
	cw := w - cx - 14

	if a.page == pageSettings {
		return a.layoutSettings(l, contentH)
	}
	if a.page == pageVocal {
		return a.layoutVocal(l, px, pw, cx, cw, contentH)
	}
	if a.page == pageCompress {
		return a.layoutCompress(l, px, pw, cx, cw, contentH)
	}
	if a.page == pageInterp {
		return a.layoutInterp(l, px, pw, cx, cw, contentH)
	}
	if a.page == pageParse {
		busy := a.parsing
		hasItems := len(a.parseItems) > 0
		hasSel := len(a.parseSelected) > 0
		hasDone := false
		for _, it := range a.parseItems {
			if it.state == stDone {
				hasDone = true
			}
		}
		// 参数栏：链接输入
		y = 16
		y += 16 + 6 // 「链接」标题
		l.inputRect = rect(px, y, pw, 104)
		y += 104 + 6 + descTextH("支持整段分享文案，可多行批量粘贴", pw) // 输入框 + 描述（换行绑定）
		half := (pw - 8) / 2
		l.buttons = append(l.buttons, button{"pasteClip", rect(px, y, half, 34), "粘贴剪贴板", btnNormal, !busy, false})
		l.buttons = append(l.buttons, button{"clearInput", rect(px+half+8, y, pw-half-8, 34), "清空输入", btnNormal, !busy, false})
		y += 34 + 14 + 1 + 14
		y += 16 + 6                              // 「输出」标题
		y += descTextH("输出目录（可粘贴或打字输入）", pw) + 4 // 输出目录标签（换行绑定）
		l.outDirRect = rect(px, y, pw-72, 32)    // 可编辑输入框，可粘贴/打字
		l.buttons = append(l.buttons, button{"browseParse", rect(px+pw-64, y, 64, 32), "浏览…", btnNormal, !busy, false})
		y += 32 + 10
		l.buttons = append(l.buttons, button{"toggleRemember", rect(px, y, pw, 24), "记住上次参数", btnToggle, !busy, a.remember})
		y += 24 + 14 + 1 + 14
		l.buttons = append(l.buttons, button{"runParse", rect(px, y, pw, 48), "解析并下载", btnAccent, !busy, false})
		y += 48 + 8
		l.statusRect = rect(px, y, pw, 32)
		y += 32 + 10
		// 日志下方预留解析声明小字区，不遮挡操作控件
		const disclaimerH = 58
		logH := contentH - 14 - disclaimerH - 8 - y
		if logH < 60 {
			logH = 60
		}
		l.logRect = rect(px, y, pw, logH)
		l.disclaimerRect = rect(px, contentH-14-disclaimerH, pw, disclaimerH)

		tools := []struct {
			id, label string
			width     int
			enabled   bool
		}{
			{"tbParseRemove", "删除选中", 76, hasSel && !busy},
			{"tbParseClear", "清空", 52, hasItems && !busy},
			{"tbParseClearDone", "清除已完成", 88, hasDone && !busy},
		}
		total := 0
		for _, t := range tools {
			total += t.width + 8
		}
		tx := cx + cw - total + 8
		for _, t := range tools {
			l.buttons = append(l.buttons, button{t.id, rect(tx, 12, t.width, 28), t.label, btnCompact, t.enabled, false})
			tx += t.width + 8
		}
		l.listRect = rect(cx, 52, cw, contentH-52-12-progAreaH)
		l.progRect = rect(cx, contentH-12-progAreaH+8, cw, progAreaH-8)
		return l
	}

	// ----- 音乐转换页 -----
	hasItems := len(a.items) > 0
	hasSel := len(a.selected) > 0
	hasDone := false
	for _, it := range a.items {
		if it.state == stDone {
			hasDone = true
		}
	}
	busy := a.converting

	y = 16
	y += 16 + 6 // 「输入」标题
	l.buttons = append(l.buttons, button{"addFiles", rect(px, y, pw, 34), "添加 .ncm 文件…", btnNormal, !busy, false})
	y += 34 + 8
	l.buttons = append(l.buttons, button{"addFolder", rect(px, y, pw, 34), "添加文件夹…", btnNormal, !busy, false})
	convertHint := "未添加文件，可直接把 .ncm 拖进窗口"
	if len(a.items) > 0 {
		convertHint = fmt.Sprintf("已添加 %d 个文件", len(a.items))
	}
	y += 34 + 6 + descTextH(convertHint, pw) // 描述行（换行绑定）
	y += 14 + 1 + 14                         // 分割线
	y += 16 + 6                              // 「输出」标题
	y += descTextH("输出目录（可粘贴或打字输入）", pw) + 4 // 输出目录标签（换行绑定）
	l.outDirRect = rect(px, y, pw-72, 32)    // 可编辑输入框，可粘贴/打字
	l.buttons = append(l.buttons, button{"browse", rect(px+pw-64, y, 64, 32), "浏览…", btnNormal, !busy, false})
	y += 32 + 10
	l.buttons = append(l.buttons, button{"toggleCover", rect(px, y, pw, 24), "另外导出封面原图", btnToggle, !busy, a.exportCover})
	y += 24 + 4
	l.buttons = append(l.buttons, button{"toggleRemember", rect(px, y, pw, 24), "记住上次参数", btnToggle, !busy, a.remember})
	y += 24 + 14 + 1 + 14
	l.buttons = append(l.buttons, button{"run", rect(px, y, pw, 48), "开始转换", btnAccent, hasItems && !busy, false})
	y += 48 + 8
	l.statusRect = rect(px, y, pw, 32)
	y += 32 + 10
	logH := contentH - 14 - y
	if logH < 60 {
		logH = 60
	}
	l.logRect = rect(px, y, pw, logH)

	// 右侧工具栏
	tools := []struct {
		id, label string
		width     int
		enabled   bool
	}{
		{"tbAdd", "添加文件", 76, !busy},
		{"tbRemove", "删除选中", 76, hasSel && !busy},
		{"tbClear", "清空", 52, hasItems && !busy},
		{"tbClearDone", "清除已完成", 88, hasDone && !busy},
	}
	total := 0
	for _, t := range tools {
		total += t.width + 8
	}
	tx := cx + cw - total + 8
	for _, t := range tools {
		l.buttons = append(l.buttons, button{t.id, rect(tx, 12, t.width, 28), t.label, btnCompact, t.enabled, false})
		tx += t.width + 8
	}
	l.listRect = rect(cx, 52, cw, contentH-52-12-progAreaH)
	l.progRect = rect(cx, contentH-12-progAreaH+8, cw, progAreaH-8)
	return l
}

func (l layout) hit(x, y int) *button {
	for i := range l.buttons {
		r := l.buttons[i].rect
		if x >= r.X && x < r.X+r.Width && y >= r.Y && y < r.Y+r.Height {
			return &l.buttons[i]
		}
	}
	return nil
}

// ---------- 绘制 ----------

func fillRect(c *walk.Canvas, col walk.Color, r walk.Rectangle) {
	c.FillRectangle(brush(col), r)
}

func roundRect(c *walk.Canvas, fill, border walk.Color, r walk.Rectangle, radius int) {
	if aaRoundRect(c, fill, border, r, radius) {
		return
	}
	ellipse := walk.Size{Width: radius * 2, Height: radius * 2}
	c.FillRoundedRectangle(brush(fill), r, ellipse)
	if border != fill {
		c.DrawRoundedRectangle(pen(border), r, ellipse)
	}
}

// 英文/数字加粗（用户要求）：中文保持原字重（等线 Light 高级感），
// ASCII 字母/数字/符号用同族粗体绘制，避免英文太细看不清。
// 单行文本按中/英分段逐段绘制；多行换行文本保持原样。
var boldFontCache = map[*walk.Font]*walk.Font{}

func boldVariant(f *walk.Font) *walk.Font {
	if f == nil || f.Bold() {
		return f
	}
	if bf, ok := boldFontCache[f]; ok {
		return bf
	}
	family := f.Family()
	family = strings.TrimSuffix(family, " Light") // DengXian Light -> DengXian Bold
	bf, err := walk.NewFont(family, f.PointSize(), f.Style()|walk.FontBold)
	if err != nil || bf == nil {
		bf = f
	}
	boldFontCache[f] = bf
	return bf
}

type textRun struct {
	s    string
	bold bool
}

func splitRuns(s string) []textRun {
	var runs []textRun
	for _, ch := range s {
		bold := ch >= 0x21 && ch <= 0x7E // ASCII 可见字符
		if ch == ' ' && len(runs) > 0 {
			runs[len(runs)-1].s += " " // 空格并入前段，宽度稳定
			continue
		}
		if len(runs) > 0 && runs[len(runs)-1].bold == bold {
			runs[len(runs)-1].s += string(ch)
		} else {
			runs = append(runs, textRun{string(ch), bold})
		}
	}
	return runs
}

// measureRunCache 文本段宽度缓存：drawText 每帧对每个中/英分段调
// MeasureText 是 paint 的主要开销之一（加粗分段后更甚），字体静态
// 不变，按 (字体,DPI,文本) 缓存后每帧只剩绘制本身。
type measureRunKey struct {
	font *walk.Font
	dpi  int
	s    string
}

var measureRunCache = map[measureRunKey]int{}

func measureRun(c *walk.Canvas, s string, f *walk.Font) int {
	k := measureRunKey{f, c.DPI(), s}
	if w, ok := measureRunCache[k]; ok {
		return w
	}
	w := len([]rune(s)) * 8
	if m, _, err := c.MeasureText(s, f, rect(0, 0, 100000, 64),
		walk.TextSingleLine|walk.TextNoPrefix|walk.TextCalcRect); err == nil && m.Width > 0 {
		w = m.Width
	}
	if len(measureRunCache) > 4096 {
		measureRunCache = map[measureRunKey]int{}
	}
	measureRunCache[k] = w
	return w
}

// descTextH 描述文字（8pt 小字）在给定宽度下自动换行所需高度：
// 窗口收拢时描述下行显示，布局按此高度把后续 UI 一起下推绑定。
// 估算字宽：CJK 约 11px、ASCII 约 6px、空格 4px，行高 16。
func descTextH(s string, width int) int {
	if width < 40 {
		width = 40
	}
	lines, cur := 1, 0.0
	for _, ch := range s {
		if ch == '\n' {
			lines++
			cur = 0
			continue
		}
		w := 6.0
		if ch > 127 {
			w = 11
		} else if ch == ' ' {
			w = 4
		}
		if cur+w > float64(width) && cur > 0 {
			lines++
			cur = w
		} else {
			cur += w
		}
	}
	return lines * 16
}

// drawDesc 描述文字换行绘制（高度由 descTextH 预留，UI 绑定下推）。
func drawDesc(c *walk.Canvas, s string, f *walk.Font, col walk.Color, r walk.Rectangle) {
	drawText(c, s, f, col, r, fmtWrap)
}

func drawText(c *walk.Canvas, s string, f *walk.Font, col walk.Color, r walk.Rectangle, format walk.DrawTextFormat) {
	if f == nil || format&walk.TextWordbreak != 0 || !strings.ContainsAny(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") {
		c.DrawText(s, f, col, r, format)
		return
	}
	bf := boldVariant(f)
	runs := splitRuns(s)
	widths := make([]int, len(runs))
	total := 0
	for i, run := range runs {
		rf := f
		if run.bold {
			rf = bf
		}
		widths[i] = measureRun(c, run.s, rf)
		total += widths[i]
	}
	// 超宽且要求省略号：逐字截断到放得下 + …
	if total > r.Width && format&walk.TextEndEllipsis != 0 && r.Width > 12 {
		ellW := measureRun(c, "…", f)
		avail := r.Width - ellW
		var kept []textRun
		used := 0
	outer:
		for _, run := range runs {
			rf := f
			if run.bold {
				rf = bf
			}
			for _, ch := range run.s {
				cw := measureRun(c, string(ch), rf)
				if used+cw > avail {
					break outer
				}
				used += cw
				if len(kept) > 0 && kept[len(kept)-1].bold == run.bold {
					kept[len(kept)-1].s += string(ch)
				} else {
					kept = append(kept, textRun{string(ch), run.bold})
				}
			}
		}
		runs = append(kept, textRun{"…", false})
		widths = widths[:0]
		total = 0
		for _, run := range runs {
			rf := f
			if run.bold {
				rf = bf
			}
			w := measureRun(c, run.s, rf)
			widths = append(widths, w)
			total += w
		}
	}
	x := r.X
	if format&walk.TextCenter != 0 {
		x = r.X + (r.Width-total)/2
	} else if format&walk.TextRight != 0 {
		x = r.X + r.Width - total
	}
	restore := clipTo(c, r)
	for i, run := range runs {
		rf := f
		if run.bold {
			rf = bf
		}
		c.DrawText(run.s, rf, col, rect(x, r.Y, widths[i]+2, r.Height),
			walk.TextSingleLine|walk.TextVCenter|walk.TextNoPrefix)
		x += widths[i]
	}
	restore()
}

const (
	fmtLeft   = walk.TextSingleLine | walk.TextVCenter | walk.TextEndEllipsis
	fmtCenter = walk.TextSingleLine | walk.TextVCenter | walk.TextCenter
	fmtWrap   = walk.TextWordbreak
	fmtWrapC  = walk.TextWordbreak | walk.TextCenter
)

// ---------- 截断文本悬停横向滚动（marquee） ----------
// 所有单行文本统一走 drawTextMarquee：放得下正常画；放不下且未悬停
// 保持省略号；悬停后停顿片刻再横向滚动到尾、停顿、循环，两侧边缘
// 用分带颜色混合做渐变透明蒙版（GDI 无真 alpha：把淡出区切成窄带，
// 每带裁剪后用向背景色混合过的文字色重画，近似 alpha 渐变）。
// 同一时刻只滚鼠标下的一处，定时器只重绘该文本矩形。

const (
	marqueeFadeW    = 18 // 两侧渐变蒙版宽度
	marqueeHoldMs   = 450
	marqueeHoldEnd  = 700
	marqueeSpeedPx  = 45.0 // 滚动速度 px/s
	marqueeMaxCycle = 3    // 滚满轮次冻结，防鼠标移出窗口后无限重绘
)

// textWidth 量文本单行宽度（96DPI 单位），带缓存避免每帧重复测量。
func (a *App) textWidth(c *walk.Canvas, s string, f *walk.Font) int {
	if a.textWidthCache == nil {
		a.textWidthCache = map[textMeasureKey]int{}
	}
	k := textMeasureKey{f, s}
	if w, ok := a.textWidthCache[k]; ok {
		return w
	}
	w := 0
	for _, run := range splitRuns(s) {
		rf := f
		if run.bold {
			rf = boldVariant(f)
		}
		w += measureRun(c, run.s, rf)
	}
	if w <= 0 {
		w = len([]rune(s)) * 14 // 测量失败兜底估算
	}
	if len(a.textWidthCache) > 512 {
		a.textWidthCache = map[textMeasureKey]int{}
	}
	a.textWidthCache[k] = w
	return w
}

func (a *App) mouseIn(r walk.Rectangle) bool {
	return a.mouseSeen && a.mouseX >= r.X && a.mouseX < r.X+r.Width &&
		a.mouseY >= r.Y && a.mouseY < r.Y+r.Height
}

// marqueeOffset 当前滚动偏移与是否已滚满冻结。
func marqueeOffset(overflow int, elapsed time.Duration) (float64, bool) {
	scrollMs := float64(overflow) / marqueeSpeedPx * 1000
	if scrollMs < 600 {
		scrollMs = 600
	}
	cycle := marqueeHoldMs + scrollMs + marqueeHoldEnd
	t := float64(elapsed.Milliseconds())
	if t >= cycle*marqueeMaxCycle {
		return 0, true
	}
	t = t - float64(int(t/cycle))*cycle
	switch {
	case t < marqueeHoldMs:
		return 0, false
	case t < marqueeHoldMs+scrollMs:
		return float64(overflow) * (t - marqueeHoldMs) / scrollMs, false
	default:
		return float64(overflow), false
	}
}

var (
	gdi32CreateRoundRectRgn = syscall.NewLazyDLL("gdi32.dll").NewProc("CreateRoundRectRgn")
	gdi32ExtSelectClipRgn   = syscall.NewLazyDLL("gdi32.dll").NewProc("ExtSelectClipRgn")
)

// clipToCapsule 把画布裁剪到胶囊形区域 r（96DPI 单位，radius 为圆角半径），
// 与现有裁剪取交集，返回恢复函数。填充/斜纹在胶囊内绘制，四角不露出框外。
func clipToCapsule(c *walk.Canvas, r walk.Rectangle, radius int) func() {
	hdc := c.HDC()
	saved := win.SaveDC(hdc)
	scale := float64(c.DPI()) / 96.0
	x := int32(float64(r.X) * scale)
	y := int32(float64(r.Y) * scale)
	// CreateRoundRectRgn 右/下为排他坐标，+1 与 FillRoundedRectangle 对齐
	rgn, _, _ := gdi32CreateRoundRectRgn.Call(
		uintptr(x), uintptr(y),
		uintptr(int32(float64(r.X+r.Width)*scale)+1),
		uintptr(int32(float64(r.Y+r.Height)*scale)+1),
		uintptr(int32(float64(radius*2)*scale)),
		uintptr(int32(float64(radius*2)*scale)))
	if rgn != 0 {
		const rgnAnd = 1
		gdi32ExtSelectClipRgn.Call(uintptr(hdc), rgn, rgnAnd)
		win.DeleteObject(win.HGDIOBJ(rgn))
	}
	return func() { win.RestoreDC(hdc, saved) }
}

// clipTo 把画布裁剪到矩形 r（96DPI 单位），返回恢复函数。
func clipTo(c *walk.Canvas, r walk.Rectangle) func() {
	hdc := c.HDC()
	saved := win.SaveDC(hdc)
	scale := float64(c.DPI()) / 96.0
	win.IntersectClipRect(hdc,
		int32(float64(r.X)*scale), int32(float64(r.Y)*scale),
		int32(float64(r.X+r.Width)*scale), int32(float64(r.Y+r.Height)*scale))
	return func() { win.RestoreDC(hdc, saved) }
}

// drawTextMarquee 统一单行文本绘制。key 为该文本元素的稳定标识，
// bg 为其底色（渐变蒙版向它混合），center 表示放得下时居中。
func (a *App) drawTextMarquee(c *walk.Canvas, key, s string, f *walk.Font,
	col, bg walk.Color, r walk.Rectangle, center bool) {
	if s == "" || r.Width <= 0 {
		return
	}
	tw := a.textWidth(c, s, f)
	if tw <= r.Width {
		if center {
			drawText(c, s, f, col, r, fmtCenter)
		} else {
			drawText(c, s, f, col, r, fmtLeft)
		}
		return
	}
	if !a.mouseIn(r) {
		drawText(c, s, f, col, r, fmtLeft) // 未悬停保持省略号
		return
	}
	now := time.Now()
	if a.marquee.key != key {
		a.marquee = marqueeState{key: key, since: now, seen: now, rect: r}
	} else {
		a.marquee.seen = now
		a.marquee.rect = r
	}
	overflow := tw - r.Width
	offset, done := marqueeOffset(overflow, now.Sub(a.marquee.since))
	a.marquee.done = done
	// 分带绘制：中段全色，两侧 fade 区逐带向背景色混合。
	// 淡出强度随偏移变化：刚起步左缘不淡、滚到尾右缘不淡。
	leftStr := offset / marqueeFadeW
	if leftStr > 1 {
		leftStr = 1
	}
	rightStr := (float64(overflow) - offset) / marqueeFadeW
	if rightStr > 1 {
		rightStr = 1
	}
	textRect := rect(r.X-int(offset+0.5), r.Y, tw+4, r.Height)
	drawBand := func(x0, x1 int, alpha float64) {
		if x1 <= x0 {
			return
		}
		restore := clipTo(c, rect(x0, r.Y, x1-x0, r.Height))
		drawText(c, s, f, blendColor(bg, col, alpha), textRect,
			walk.TextSingleLine|walk.TextVCenter|walk.TextNoPrefix)
		restore()
	}
	const bandW = 3
	for x := r.X; x < r.X+marqueeFadeW && x < r.X+r.Width; x += bandW {
		frac := (float64(x-r.X) + bandW/2) / marqueeFadeW // 0..1 向内递增
		drawBand(x, x+bandW, 1-leftStr*(1-frac))
	}
	drawBand(r.X+marqueeFadeW, r.X+r.Width-marqueeFadeW, 1)
	for x := r.X + r.Width - marqueeFadeW; x < r.X+r.Width; x += bandW {
		if x < r.X+marqueeFadeW {
			continue
		}
		frac := (float64(r.X+r.Width-x) - bandW/2) / marqueeFadeW
		drawBand(x, x+bandW, 1-rightStr*(1-frac))
	}
}

// marqueeActive 定时器是否需要为 marquee 重绘。
func (a *App) marqueeActive() bool {
	return a.marquee.key != "" && !a.marquee.done
}

func (a *App) paint(c *walk.Canvas, _ walk.Rectangle) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = nil
			if !a.paintCrashLogged {
				a.paintCrashLogged = true
				reportCrash(a.mw, "paint panic", r)
			}
		}
	}()
	b := a.cw.Bounds()
	w, h := b.Width, b.Height
	if w < 200 || h < 200 {
		return nil // 画布尺寸未定（创建初期为 0），等 SizeChanged 后再画
	}
	l := a.computeLayout(w, h)
	a.listRect = l.listRect
	a.clampScroll()
	a.clampParseScroll()
	a.clampVocalScroll()
	a.clampCompressScroll()
	a.clampInterpScroll()
	contentH := h - statusH

	// 输入框常态画布假框，原生控件只在编辑时出现并跟随布局
	// 整数定位（滚动时固定在框内跟框走）
	a.syncEditFields(l)

	fillRect(c, colBg, rect(0, 0, w, h))
	// 输入框边框必须在参数栏/设置页底色之后画（见下方 paintInputBorders
	// 调用处）：之前画在这里会被整页填充盖掉，聚焦红边永远看不见。

	// ----- 左导航 -----
	fillRect(c, colDivider, rect(navW-1, 0, 1, contentH))
	// Logo：豆奶小人上半身放大 + 豆奶Toolkit（透明底无白边）
	if bmp := logoBmp(); bmp != nil {
		c.DrawImageStretched(bmp, rect(8, 10, 48, 48))
	} else {
		roundRect(c, colAccent, colAccent, rect(14, 16, 36, 36), 8)
		drawText(c, "♪", fontIcon, colWhite, rect(14, 16, 36, 36), fmtCenter)
	}
	drawText(c, appName, fontLogo, colText, rect(60, 14, navW-64, 24), fmtLeft)
	if navW >= 168 { // 窄窗导航收窄时隐藏副标题，避免截断
		drawText(c, "转换 · 解析 · 分离 · 压缩", fontDesc, colHint, rect(61, 38, navW-64, 14), fmtLeft)
	}
	// 作者署名（底部入口上方）：窗口矮时与「视频补帧」导航（248..288）
	// 会重叠，空间不够就隐藏署名，绝不压导航文字。
	if r, ok := authorNameRect(contentH); ok {
		drawText(c, "Noneks", fontSection, colSub, r, fmtLeft)
	}

	// ----- 参数栏 -----
	px := navW
	fillRect(c, colPanel, rect(px, 0, paramW, contentH))
	fillRect(c, colDivider, rect(px+paramW-1, 0, 1, contentH))
	ix := px + 14
	iw := paramW - 28
	y := 16
	if a.page == pageSettings {
		a.paintSettings(c, l, w, contentH)
	} else if a.page == pageVocal {
		restore := clipTo(c, rect(navW, 0, paramW, contentH))
		a.withScrollFrac(c, "vocalParam", a.vocalParamScroll, func() { a.paintVocalParam(c, l, ix, iw) })
		restore()
	} else if a.page == pageCompress {
		restore := clipTo(c, rect(navW, 0, paramW, contentH))
		a.withScrollFrac(c, "compressParam", a.compressParamScroll, func() { a.paintCompressParam(c, l, ix, iw) })
		restore()
	} else if a.page == pageInterp {
		restore := clipTo(c, rect(navW, 0, paramW, contentH))
		a.withScrollFrac(c, "interpParam", a.interpParamScroll, func() { a.paintInterpParam(c, l, ix, iw) })
		restore()
	} else if a.page == pageParse {
		drawText(c, "链接", fontSection, colSub, rect(ix, y, iw, 16), fmtLeft)
		y += 16 + 6 + 104 + 6
		drawDesc(c, "支持整段分享文案，可多行批量粘贴", fontDesc, colHint, rect(ix, y, iw, descTextH("支持整段分享文案，可多行批量粘贴", iw)))
		y += descTextH("支持整段分享文案，可多行批量粘贴", iw) + 34 + 14
		fillRect(c, colDivider, rect(ix, y, iw, 1))
		y += 1 + 14
		drawText(c, "输出", fontSection, colSub, rect(ix, y, iw, 16), fmtLeft)
		y += 16 + 6
		drawDesc(c, "输出目录（可粘贴或打字输入）", fontHint, colHint, rect(ix, y, iw, descTextH("输出目录（可粘贴或打字输入）", iw)))
		y += descTextH("输出目录（可粘贴或打字输入）", iw) + 4
		y += 32 + 10 + 24 + 14
		fillRect(c, colDivider, rect(ix, y, iw, 1))
	} else {
		drawText(c, "输入", fontSection, colSub, rect(ix, y, iw, 16), fmtLeft)
		y += 16 + 6 + 34 + 8 + 34 + 6
		hint := "未添加文件，可直接把 .ncm 拖进窗口"
		if len(a.items) > 0 {
			hint = fmt.Sprintf("已添加 %d 个文件", len(a.items))
		}
		drawDesc(c, hint, fontHint, colHint, rect(ix, y, iw, descTextH(hint, iw)))
		y += descTextH(hint, iw) + 14
		fillRect(c, colDivider, rect(ix, y, iw, 1))
		y += 1 + 14
		drawText(c, "输出", fontSection, colSub, rect(ix, y, iw, 16), fmtLeft)
		y += 16 + 6
		drawDesc(c, "输出目录（可粘贴或打字输入）", fontHint, colHint, rect(ix, y, iw, descTextH("输出目录（可粘贴或打字输入）", iw)))
		y += descTextH("输出目录（可粘贴或打字输入）", iw) + 4
		y += 32 + 10 + 24 + 4 + 24 + 14
		fillRect(c, colDivider, rect(ix, y, iw, 1))
	}
	// 状态行在参数栏（开始按钮下方）；统一进度条在右侧列表下方空位。
	prog, status, logLines, progState := a.progress, a.status, a.logLines, a.convertProgState
	if a.page == pageParse {
		prog, status, logLines, progState = a.parseProgress, a.parseStatus, a.parseLogLines, a.parseProgState
	} else if a.page == pageVocal {
		prog, status, logLines, progState = a.vocalProgress, a.vocalStatus, a.vocalLogLines, a.vocalProgState
	} else if a.page == pageCompress {
		prog, status, logLines, progState = a.compressProgress, a.compressStatus, a.compressLogLines, a.compressProgState
	} else if a.page == pageInterp {
		prog, status, logLines, progState = a.interpProgress, a.interpStatus, a.interpLogLines, a.interpProgState
	} else if a.page == pageSettings {
		prog, status, logLines, progState = -1, "", nil, progIdle
	}
	if a.page != pageSettings && l.statusRect.Height > 0 {
		drawText(c, status, fontHint, colHint, l.statusRect, fmtWrap)
	}
	// 日志框（设置页 logRect 为空，不画）
	if l.logRect.Height > 0 {
		roundRect(c, colBg, colDivider, l.logRect, 5)
	}
	lineH := logLineH
	maxLines := (l.logRect.Height - 12) / lineH
	lines := logLines
	if len(lines) > maxLines && maxLines > 0 {
		// 日志可滚看历史；默认跟随底部（统一滚动系统）
		start := a.logScrollVal(l.logRect.Height) / lineH
		if start > len(lines)-maxLines {
			start = len(lines) - maxLines
		}
		if start < 0 {
			start = 0
		}
		lines = lines[start : start+maxLines]
	}
	ly := l.logRect.Y + 6
	if l.logRect.Height == 0 {
		lines = nil
	}
	if len(lines) == 0 && l.logRect.Height > 0 {
		drawText(c, "日志：等待任务…", fontLog, colHint, rect(ix+8, ly, iw-16, lineH), fmtLeft)
	}
	restoreLog := clipTo(c, l.logRect)
	a.withScrollFrac(c, "log", a.logScrollVal(l.logRect.Height), func() {
		for _, line := range lines {
			a.drawTextMarquee(c, "log:"+line, line, fontLog, colSub, colBg,
				rect(ix+8, ly, iw-16, lineH), false)
			ly += lineH
		}
	})
	restoreLog()
	// 解析页参数栏底部：解析声明小字
	if a.page == pageParse && l.disclaimerRect.Height > 0 {
		drawText(c, parseDisclaimerShort, fontDesc, colHint, l.disclaimerRect, fmtWrap)
	}

	// ----- 右侧画布 -----
	cx := navW + paramW + 14
	if a.page == pageSettings {
		// 设置页内容已在 paintSettings 整页绘制
	} else if a.page == pageVocal {
		drawText(c, "分离列表", fontBody, colText, rect(cx, 12, 80, 28), fmtLeft)
		if len(a.vocalItems) > 0 {
			drawText(c, fmt.Sprintf("%d 首", len(a.vocalItems)), fontHint, colHint, rect(cx+62, 12, 60, 28), fmtLeft)
		}
		restore := clipTo(c, l.listRect)
		a.withScrollFrac(c, "list", a.vocalScroll, func() { a.paintVocalList(c, l) })
		restore()
	} else if a.page == pageCompress {
		drawText(c, "视频预览与队列", fontBody, colText, rect(cx, 12, 120, 28), fmtLeft)
		if len(a.compressItems) > 0 {
			drawText(c, fmt.Sprintf("%d 个", len(a.compressItems)), fontHint, colHint, rect(cx+112, 12, 60, 28), fmtLeft)
		}
		a.paintCompressCanvas(c, l)
	} else if a.page == pageInterp {
		drawText(c, "视频预览与队列", fontBody, colText, rect(cx, 12, 120, 28), fmtLeft)
		if len(a.interpItems) > 0 {
			drawText(c, fmt.Sprintf("%d 个", len(a.interpItems)), fontHint, colHint, rect(cx+112, 12, 60, 28), fmtLeft)
		}
		a.paintInterpCanvas(c, l)
	} else if a.page == pageParse {
		drawText(c, "解析列表", fontBody, colText, rect(cx, 12, 80, 28), fmtLeft)
		if len(a.parseItems) > 0 {
			drawText(c, fmt.Sprintf("%d 条", len(a.parseItems)), fontHint, colHint, rect(cx+62, 12, 60, 28), fmtLeft)
		}
		restore := clipTo(c, l.listRect)
		a.withScrollFrac(c, "list", a.parseScroll, func() { a.paintParseList(c, l) })
		restore()
	} else {
		drawText(c, "歌曲列表", fontBody, colText, rect(cx, 12, 80, 28), fmtLeft)
		if len(a.items) > 0 {
			drawText(c, fmt.Sprintf("%d 首", len(a.items)), fontHint, colHint, rect(cx+62, 12, 60, 28), fmtLeft)
		}
		restore := clipTo(c, l.listRect)
		a.withScrollFrac(c, "list", a.scrollPx, func() { a.paintList(c, l) })
		restore()
	}

	// ----- 按钮（统一绘制；输出目录是原生输入框，叠在参数栏上） -----
	a.paintNavAnimFrame(c) // 滑动红框在导航文字之下
	areas := a.scrollAreas(l)
	for _, btn := range l.buttons {
		// 只有真正属于滚动区的按钮滚到边缘时才裁剪到视口内，
		// 配合边缘渐变彻底遮住再消失。日志/列表区里没有按钮，
		// 参数栏按钮都在日志框上方——旧写法只看横向重叠就把
		// 它们裁成空矩形，六个板块的按钮全被误杀（真机事故）。
		if v, ok := buttonClipView(btn, areas); ok {
			restoreBtn := clipTo(c, v)
			a.paintButton(c, btn)
			restoreBtn()
		} else {
			a.paintButton(c, btn)
		}
	}
	// ----- 统一进度条（右侧列表下方） -----
	if a.page != pageSettings && l.progRect.Width > 0 {
		a.lastProgRect = l.progRect
		a.paintProgress(c, l.progRect, prog, progState, a.page)
	}
	a.paintScrollbars(c, l)
	// 原生输入框边框最后画（在所有底色/面板之上，Toast/下拉之下）：
	// 平时低调灰边，聚焦红边高亮。原生控件内缩 1px 不盖边框，
	// 画布 WS_CLIPSIBLINGS 只裁控件本体区域，边框环可正常绘制。
	a.paintInputBorders(c, l)
	// 滚动区上下边缘渐变消失（盖住滚到边缘的内容），滑块重画保持清晰
	a.paintScrollEdgeFades(c, l)
	a.paintScrollbars(c, l)
	// 编辑中的原生控件在渐变层之上，边框补画一遍保持完整红环
	if a.editingEdit != "" {
		a.paintEditFields(c, l, true)
	}

	// ----- 底部状态栏 -----
	fillRect(c, colPanel, rect(navW, contentH, w-navW, statusH))
	fillRect(c, colDivider, rect(navW, contentH, w-navW, 1))
	a.drawTextMarquee(c, "statusbar", a.statusBar, fontHint, colSub, colPanel,
		rect(navW+14, contentH, w-navW-280, statusH), false)
	rightText := "本地转换 · 不上传文件    " + appVersion
	if a.page == pageParse {
		rightText = "本地解析 · 不经服务器    " + appVersion
	} else if a.page == pageVocal {
		rightText = "本地 AI 分离 · 不上传文件    " + appVersion
	} else if a.page == pageCompress {
		rightText = "本地压缩 · 不上传文件    " + appVersion
	} else if a.page == pageInterp {
		rightText = "本地补帧 · 不上传文件    " + appVersion
	} else if a.page == pageSettings {
		rightText = "设置即时保存    " + appVersion
	}
	drawText(c, rightText, fontHint, colHint,
		rect(w-264, contentH, 250, statusH),
		walk.TextSingleLine|walk.TextVCenter|walk.TextRight)
	// 导航切换交叉溶解：旧界面快照盖在新界面右侧（含状态栏）上淡出
	a.paintNavCrossfade(c, w, h)
	// 输入框假框在快照之下随新界面一起交替渐变（旧框在快照里
	// 淡出、新框在下层淡入），绝不在快照之上全不透明重绘——
	// 那样框会浮在旧界面上不跟板块一起渐变（真机回归）。
	// 原生 EDIT 动画期间已隐藏（switchPage/syncEditFields），
	// 动画结束假框即常态，字号/位置/颜色全程固定不闪。
	// ----- Toast 轻提示 -----
	a.paintToast(c, w, contentH)
	// ----- 下拉层（最上层，盖住画布与按钮） -----
	a.paintDropdown(c, w, contentH)
	return nil
}

// clampToParam 把原生控件矩形钳制在参数栏内，坐标算错时也不会跑出参数栏通栏。
func clampToParam(r walk.Rectangle) walk.Rectangle {
	if r.X < navW {
		r.Width -= navW - r.X
		r.X = navW
	}
	if r.X+r.Width > navW+paramW {
		r.Width = navW + paramW - r.X
	}
	if r.Width < 40 {
		r.Width = 40
	}
	if r.Y < 0 {
		r.Y = 0
	}
	if r.Height < 20 {
		r.Height = 20
	}
	return r
}

// outDirEditFor 返回指定页的输出目录输入框。
func (a *App) outDirEditFor(page int) *walk.LineEdit {
	switch page {
	case pageParse:
		return a.parseOutDirEdit
	case pageVocal:
		return a.vocalOutDirEdit
	case pageCompress:
		return a.compressOutDirEdit
	case pageInterp:
		return a.interpOutDirEdit
	case pageSettings:
		return a.cacheDirEdit
	}
	return a.outDirEdit
}

// clampEditRect 目录输入框钳制：参数栏页钳在参数栏内（红线右侧），
// 设置页钳在导航右侧内容区内，绝不越过红线。
func clampEditRect(page int, r walk.Rectangle) walk.Rectangle {
	// 内缩 1px：外圈边框由画布自绘（paintInputBorders），
	// 原生控件不盖住边框。
	r = rect(r.X+1, r.Y+1, r.Width-2, r.Height-2)
	if page == pageSettings {
		if r.X < navW {
			r.Width -= navW - r.X
			r.X = navW
		}
		if r.Width < 40 {
			r.Width = 40
		}
		if r.Height < 20 {
			r.Height = 20
		}
		return r
	}
	return clampToParam(r)
}

// hideEditControl 隐藏原生控件并清其区域裁剪（回画布假框）。
func (a *App) hideEditControl(f editField) {
	if a.editClipID == f.id {
		clearEditClipRegion(f.handle())
		a.editClipID = ""
		a.editClipRect = walk.Rectangle{}
	}
	if f.visible() {
		f.setVisible(false)
	}
}

// hideAllNativeEdits 立即隐藏全部原生输入控件并结束编辑
// （板块切换动画开始时调用）：动画期间只剩画布假框随界面
// 交替渐变，原生框绝不浮在旧界面上；动画结束后常态假框
// 即恢复，点击/Tab 可再进编辑。焦点还给画布防失焦回调竞态。
func (a *App) hideAllNativeEdits() {
	wasFocused := false
	for _, f := range a.allEditControls() {
		if f.focused() {
			wasFocused = true
		}
		a.hideEditControl(f)
	}
	a.editingEdit = ""
	if wasFocused && a.cw != nil {
		a.cw.SetFocus()
	}
}

// applyEditClip 编辑中控件部分滚出视口时裁剪到视口交集，
// 完整在视口内时取消裁剪。交集不变不重复设区域，防闪烁。
func (a *App) applyEditClip(f editField, l layout) {
	native := f.nativeRect(a.page)
	inter := native
	if v, ok := a.editScrollView(l, f.r); ok {
		inter = rectIntersect(native, v)
	}
	if inter == native {
		if a.editClipID == f.id {
			clearEditClipRegion(f.handle())
			a.editClipID = ""
			a.editClipRect = walk.Rectangle{}
		}
		return
	}
	if inter.Width <= 0 || inter.Height <= 0 {
		return // 完全滚出由 syncEditFields 结束编辑
	}
	if a.editClipID == f.id && a.editClipRect == inter {
		return
	}
	setEditClipRegion(f.handle(), native, inter)
	a.editClipID = f.id
	a.editClipRect = inter
}

// syncEditFields 输入框同步（paint/fitCanvas 调用）：常态全部
// 原生控件隐藏、画布画假框；只有 editingEdit 那一个显示，
// 整数矩形跟随布局（滚动/缩放/横幅偏移时固定在框内跟框走，
// 部分滚出裁剪到视口）。编辑框被滚出视口、变禁用、切页、
// 下拉打开或切换动画中时结束编辑回假框，焦点还给画布。
func (a *App) syncEditFields(l layout) {
	var active *editField
	fields := a.editFields(l)
	for i := range fields {
		if fields[i].id == a.editingEdit {
			active = &fields[i]
			break
		}
	}
	canEdit := active != nil && active.enabled && !a.dropdown.open && !a.navAnim.active
	if canEdit {
		if v, ok := a.editScrollView(l, active.r); ok &&
			rectIntersect(active.r, v).Width <= 0 {
			canEdit = false // 完全滚出滚动视口
		}
	}
	wasFocused := false
	if a.editingEdit != "" {
		for _, f := range a.allEditControls() {
			if f.id == a.editingEdit && f.focused() {
				wasFocused = true
			}
		}
	}
	for _, f := range a.allEditControls() {
		if canEdit && f.id == active.id {
			continue
		}
		a.hideEditControl(f)
	}
	if !canEdit {
		if a.editingEdit != "" {
			a.editingEdit = ""
			if wasFocused && a.cw != nil {
				a.cw.SetFocus()
			}
		}
		return
	}
	want := a.hostRect(active.nativeRect(a.page))
	if active.bounds() != want {
		active.setBounds(want)
		alignEditText(active.handle(), active.r, active.inset(), active.multi)
	}
	active.setEnabled(true)
	if active.line != nil && active.line.TextColor() != colText {
		active.line.SetTextColor(colText)
	}
	a.applyEditClip(*active, l)
	if !active.visible() {
		active.setVisible(true)
		active.bringToTop()
		active.invalidate()
	}
}

// activateEditField 点击假框/Tab/程序化聚焦进入编辑：显示
// 原生控件、聚焦，clickX>=0 时按点击位置落光标，selectAll
// 时全选（Tab 进入），否则光标到文末。粘贴/全选/IME 全走
// 原生控件。禁用/下拉打开/切换动画中不进编辑。
func (a *App) activateEditField(f editField, clickX, clickY int, selectAll bool) bool {
	if a.cw == nil || !f.enabled || f.handle() == 0 || a.dropdown.open || a.navAnim.active {
		return false
	}
	b := a.cw.Bounds()
	l := a.computeLayout(b.Width, b.Height)
	found := false
	for _, cur := range a.editFields(l) {
		if cur.id == f.id {
			f, found = cur, true
			break
		}
	}
	if !found || !f.enabled {
		return false
	}
	a.editingEdit = f.id
	for _, o := range a.allEditControls() {
		if o.id != f.id {
			a.hideEditControl(o) // 上一个编辑框失焦提交并回假框
		}
	}
	want := a.hostRect(f.nativeRect(a.page))
	if f.bounds() != want {
		f.setBounds(want)
	}
	alignEditText(f.handle(), f.r, f.inset(), f.multi)
	f.setEnabled(true)
	if f.line != nil && f.line.TextColor() != colText {
		f.line.SetTextColor(colText)
	}
	a.applyEditClip(f, l)
	if !f.visible() {
		f.setVisible(true)
	}
	f.bringToTop()
	f.invalidate()
	f.setFocus()
	switch {
	case selectAll:
		f.setSelection(0, -1)
	case clickX >= 0:
		// 先回文首消除上次编辑的横向滚动，画布假框显示的
		// 就是文首，点击位置与光标位置才对得上
		f.setSelection(0, 0)
		if f.text != nil {
			f.text.ScrollToCaret()
		}
		idx := editCaretIndexAt(f, clickX, clickY)
		f.setSelection(idx, idx)
	default:
		n := editTextUnits(f.textValue())
		f.setSelection(n, n)
		if f.text != nil {
			f.text.ScrollToCaret()
		}
	}
	a.invalidate() // 红边框
	return true
}

// editCaretIndexAt 点击位置对应的字符下标（EM_CHARFROMPOS）。
func editCaretIndexAt(f editField, clickX, clickY int) int {
	defer func() { _ = recover() }()
	scale := 1.0
	if dpi, _, _ := user32GetDpiForWindow.Call(uintptr(f.handle())); dpi > 0 {
		scale = float64(dpi) / 96.0
	}
	px := int32(float64(clickX-f.r.X-f.inset())*scale + 0.5)
	py := int32(float64(clickY-f.r.Y-f.inset())*scale + 0.5)
	if px < 0 {
		px = 0
	}
	if py < 0 {
		py = 0
	}
	res := win.SendMessage(f.handle(), win.EM_CHARFROMPOS, 0,
		uintptr(uint32(px&0xFFFF)|uint32(py&0xFFFF)<<16))
	idx := int(res & 0xFFFF)
	if n := editTextUnits(f.textValue()); idx > n {
		idx = n
	}
	return idx
}

// editTextUnits 文本的 UTF-16 代码单元数（原生 EDIT 选区下标语义，
// 生僻字/emoji 代理对按 2 计，与 EM_CHARFROMPOS 返回值一致）。
func editTextUnits(s string) int {
	n := 0
	for _, ch := range s {
		n++
		if ch > 0xFFFF {
			n++
		}
	}
	return n
}

// endEditField 结束编辑：隐藏原生控件回画布假框，焦点还给
// 画布（失焦触发 EditingFinished 提交，与点别处一致）。
func (a *App) endEditField(id string) {
	if a.editingEdit != id {
		return
	}
	a.editingEdit = ""
	for _, f := range a.allEditControls() {
		if f.id == id {
			a.hideEditControl(f)
		}
	}
	if a.cw != nil {
		a.cw.SetFocus()
	}
	if id == "vocalPresetName" {
		a.suppressPresetSave = false
	}
	a.invalidate()
}

// onEditFocusChanged 原生控件焦点变化：失焦立即隐藏回画布
// 假框（文字同位置同颜色，无接替跳变），聚焦重绘红边框。
func (a *App) onEditFocusChanged(id string) {
	for _, f := range a.allEditControls() {
		if f.id != id {
			continue
		}
		if !f.focused() && a.editingEdit == id {
			a.editingEdit = ""
			a.hideEditControl(f)
		}
		break
	}
	if id == "vocalPresetName" {
		a.suppressPresetSave = false
	}
	a.invalidate()
}

// onEditKeyDown 单行框回车提交并结束编辑（EditingFinished 已
// 先于 KeyDown 发布，预设名防失焦重复保存）；多行框回车换行。
func (a *App) onEditKeyDown(id string, key walk.Key, multi bool) {
	if key == walk.KeyEscape {
		a.endEditField(id)
		return
	}
	if key != walk.KeyReturn || multi {
		return
	}
	if id == "vocalPresetName" {
		a.suppressPresetSave = true
	}
	a.endEditField(id)
}

// tabEditField Tab/Shift+Tab 在当前页输入框间轮转（顺序即
// editFields 界面顺序，滚出/禁用的跳过，两端回绕全选）。
func (a *App) tabEditField(id string, shift bool) {
	if a.cw == nil {
		return
	}
	b := a.cw.Bounds()
	var fields []editField
	for _, f := range a.editFields(a.computeLayout(b.Width, b.Height)) {
		if f.enabled {
			fields = append(fields, f)
		}
	}
	idx := -1
	for i, f := range fields {
		if f.id == id {
			idx = i
			break
		}
	}
	if idx < 0 || len(fields) == 0 {
		a.endEditField(id)
		return
	}
	next := idx + 1
	if shift {
		next = idx - 1
	}
	next = (next + len(fields)) % len(fields)
	a.activateEditField(fields[next], -1, -1, true)
}

// commitOutDirEdit 输入框失焦/回车时静默提交：合法就规范化并保存，
// 不合法只在状态栏提示、保留原文等用户改，不弹窗打扰。
func (a *App) commitOutDirEdit(page int) {
	ed := a.outDirEditFor(page)
	if ed == nil {
		return
	}
	dir, err := outdir.Resolve(ed.Text())
	if err != nil {
		a.statusBar = err.Error()
		a.invalidate()
		return
	}
	switch page {
	case pageParse:
		a.parseOutDir = dir
	case pageVocal:
		a.vocalOutDir = dir
	case pageCompress:
		a.compressOutDir = dir
	case pageInterp:
		a.interpOutDir = dir
	case pageSettings:
		a.cacheDir = dir
	default:
		a.outDir = dir
	}
	if ed.Text() != dir {
		ed.SetText(dir)
	}
	a.saveSettings()
}

// resolveOutDir 任务开始前校验输出目录：清洗/展开/合法性检查，
// 不存在时弹窗询问是否创建；取消或非法返回 false 并把焦点还给输入框。
func (a *App) resolveOutDir(page int) (string, bool) {
	raw := a.outDir
	switch page {
	case pageParse:
		raw = a.parseOutDir
	case pageVocal:
		raw = a.vocalOutDir
	case pageCompress:
		raw = a.compressOutDir
	case pageInterp:
		raw = a.interpOutDir
	case pageSettings:
		raw = a.cacheDir
	}
	if ed := a.outDirEditFor(page); ed != nil {
		raw = ed.Text()
	}
	dir, err := outdir.Resolve(raw)
	if err != nil {
		showDarkMsgBox(a.mw, "输出目录不正确", err.Error()+"\n\n请修改输出目录后再试。", walk.MsgBoxIconWarning)
		a.focusOutDirEdit(page)
		return "", false
	}
	if info, err := os.Stat(dir); err == nil {
		if !info.IsDir() {
			showDarkMsgBox(a.mw, "输出目录不正确",
				"这个路径是一个文件，不是文件夹：\n"+dir+"\n\n请换一个目录。",
				walk.MsgBoxIconWarning)
			a.focusOutDirEdit(page)
			return "", false
		}
	} else if os.IsNotExist(err) {
		ans := showDarkMsgBox(a.mw, "输出目录不存在",
			"输出目录还不存在：\n"+dir+"\n\n是否创建该目录并继续？",
			walk.MsgBoxYesNo|walk.MsgBoxIconQuestion)
		if ans != walk.DlgCmdYes {
			a.focusOutDirEdit(page)
			return "", false
		}
		if err := os.MkdirAll(dir, 0755); err != nil {
			showDarkMsgBox(a.mw, "创建目录失败",
				"无法创建目录：\n"+dir+"\n\n"+err.Error(),
				walk.MsgBoxIconError)
			a.focusOutDirEdit(page)
			return "", false
		}
	} else {
		showDarkMsgBox(a.mw, "输出目录不可用",
			"无法访问输出目录：\n"+dir+"\n\n"+err.Error(),
			walk.MsgBoxIconError)
		a.focusOutDirEdit(page)
		return "", false
	}
	switch page {
	case pageParse:
		a.parseOutDir = dir
	case pageVocal:
		a.vocalOutDir = dir
	case pageCompress:
		a.compressOutDir = dir
	case pageInterp:
		a.interpOutDir = dir
	case pageSettings:
		a.cacheDir = dir
	default:
		a.outDir = dir
	}
	if ed := a.outDirEditFor(page); ed != nil && ed.Text() != dir {
		ed.SetText(dir)
	}
	a.saveSettings()
	return dir, true
}

// outDirFieldID 各页输出目录输入框 id。
func outDirFieldID(page int) string {
	switch page {
	case pageParse:
		return "parseOutDir"
	case pageVocal:
		return "vocalOutDir"
	case pageCompress:
		return "compressOutDir"
	case pageInterp:
		return "interpOutDir"
	case pageSettings:
		return "settingsCache"
	}
	return "convertOutDir"
}

// focusOutDirEdit 校验失败把焦点还给输出目录框：显示原生
// 控件全选；框滚出视口时先把参数栏滚到框所在端再激活。
func (a *App) focusOutDirEdit(page int) {
	if page != a.page {
		return
	}
	id := outDirFieldID(page)
	if f, ok := a.editFieldByID(id); ok {
		a.activateEditField(f, -1, -1, true)
		return
	}
	switch page {
	case pageVocal:
		a.vocalParamScroll = 0 // 输出目录在参数栏上部
	case pageCompress:
		a.compressParamScroll = 1 << 30 // 布局钳制到最大
	case pageInterp:
		a.interpParamScroll = 1 << 30
	case pageSettings:
		a.settingsScroll = 1 << 30
	}
	a.invalidate()
	if f, ok := a.editFieldByID(id); ok {
		a.activateEditField(f, -1, -1, true)
	}
}

// paintNavHighlight 左侧导航选中态通用绘制（参考 Apex）：
// 深红底 + 亮红双层边框 + 左侧竖红条。功能页 btnNav 与底部入口
// （设置页选中时）共用；后续新增板块把按钮设为 checked 即复用。
func paintNavHighlight(c *walk.Canvas, r walk.Rectangle) {
	paintNavHighlightAlpha(c, r, 1)
}

// blendCol 两色按 alpha 混合（alpha=1 取 fg，0 取 bg）。
func blendCol(fg, bg walk.Color, alpha float64) walk.Color {
	if alpha >= 1 {
		return fg
	}
	if alpha <= 0 {
		return bg
	}
	ch := func(shift uint) int32 {
		f := int32(uint32(fg) >> shift & 0xFF)
		b := int32(uint32(bg) >> shift & 0xFF)
		return b + int32(float64(f-b)*alpha+0.5)
	}
	return walk.RGB(byte(ch(0)), byte(ch(8)), byte(ch(16)))
}

// paintNavHighlightAlpha 带不透明度的选中框：进/出设置时红框
// 极快渐变消失/出现，颜色向导航底色混合实现淡出淡入。
func paintNavHighlightAlpha(c *walk.Canvas, r walk.Rectangle, alpha float64) {
	paintNavHighlightAlphaF(c, float64(r.X), float64(r.Y),
		float64(r.Width), float64(r.Height), alpha)
}

// paintNavHighlightAlphaF 浮点坐标版：红框拉伸全程亚像素连续。
func paintNavHighlightAlphaF(c *walk.Canvas, x, y, w, h, alpha float64) {
	if alpha <= 0.004 || w <= 0 || h <= 0 {
		return
	}
	tint := blendCol(colAccentTint, colBg, alpha)
	accent := blendCol(colAccent, colBg, alpha)
	if !aaRoundRectF(c, tint, accent, x, y, w, h, 6) {
		roundRect(c, tint, accent, rect(int(x+0.5), int(y+0.5), int(w+0.5), int(h+0.5)), 6)
	}
	aaStrokeRoundRectF(c, accent, x+1, y+1, w-2, h-2, 5, 1)
	if h > 16 {
		aaRoundRectF(c, accent, accent, x+3, y+7, 3, h-14, 1.5)
	} else if h > 8 {
		aaRoundRectF(c, accent, accent, x+3, y+2, 3, h-4, 1.5)
	}
}

func (a *App) paintButton(c *walk.Canvas, btn button) {
	if btn.id == "cmpQuality" {
		return // 滑杆/来源卡/共享圆形图标在各自页面自绘，方形按钮底会盖住内容
	}
	r := btn.rect
	hover := a.hoverID == btn.id && btn.enabled
	pressed := a.pressedID == btn.id && btn.enabled

	if btn.kind == btnToggle {
		// 复选框 + 文字
		box := rect(r.X, r.Y+4, 16, 16)
		if btn.checked {
			roundRect(c, colAccent, colAccent, box, 3)
			aaLines(c, colWhite, 2, []aaPoint{{float32(box.X + 3), float32(box.Y + 8)}, {float32(box.X + 7), float32(box.Y + 12)}, {float32(box.X + 13), float32(box.Y + 4)}})
		} else {
			roundRect(c, colField, colBorder, box, 3)
		}
		col := colText
		if !btn.enabled {
			col = colDisabled
		}
		drawText(c, btn.label, fontBody, col, rect(r.X+24, r.Y, r.Width-24, r.Height), fmtLeft)
		return
	}

	if btn.kind == btnNav {
		// 左导航功能项：选中 = 深红底 + 亮红边框 + 左侧红条（Apex 式），
		// 当前板块一目了然；新板块只要用 btnNav + checked 即自动复用。
		icon := "♪"
		if btn.id == "navParse" {
			icon = "▶"
		} else if btn.id == "navVocal" {
			icon = "🎤"
		} else if btn.id == "navCompress" {
			icon = "🎬"
		} else if btn.id == "navInterp" {
			icon = "🎞"
		}
		if btn.checked && !a.navAnim.active && !a.settingsOpen {
			paintNavHighlight(c, r)
		} else if hover && !a.navAnim.active {
			roundRect(c, colHover, colHover, r, 6)
		}
		// 标题浮起特效：选中平滑上浮 + 提亮 + 连续轻微放大，
		// 取消选中平滑落回。偏移和缩放全程浮点亚像素，不取整、
		// 不在半程切换字号，避免一抽一抽。
		pageOf := map[string]int{"navConvert": pageConvert, "navParse": pageParse,
			"navVocal": pageVocal, "navCompress": pageCompress,
			"navInterp": pageInterp}[btn.id]
		lift := 0.0
		if a.navAnim.active {
			lift = navLift(a.navAnim.mode, a.navAnimProgress(time.Now()),
				pageOf == a.navAnim.toPage, pageOf == a.navAnim.fromPage)
		} else if btn.checked && !a.settingsOpen {
			lift = 1
		}
		// 选中只浮起+字号变大，平滑过渡后静止不动（去掉持续
		// 漂浮 wiggle，用户要求）；切走平滑落回原大小原位。
		dx, dy := 1.5*lift, -3.0*lift
		scaleFactor := 1 + 0.08*lift
		// 图标固定不动，只有标题文字浮起放大（用户明确要求）。
		drawText(c, icon, fontBody, blendCol(colAccentHover, colHint, lift),
			rect(r.X+14, r.Y, 20, r.Height), fmtCenter)
		// 标题整词作为一个整体平滑浮起：同一浮点偏移、60fps
		// 亚像素连续，禁止逐字不同相位/整数跳格（GDI 世界变换
		// 画文字会逐字 hinting 吸附，已弃用）。
		if !aaDrawNavTitle(c, btn.label, blendCol(colText, colSub, lift),
			float64(r.X+40), float64(r.Y), float64(r.Width-48), float64(r.Height),
			float64(r.X)+54, dx, dy, scaleFactor) {
			drawText(c, btn.label, fontNav, blendCol(colText, colSub, lift),
				rect(r.X+40+int(dx+0.5), r.Y+int(dy+0.5), r.Width-48, r.Height), fmtLeft)
		}
		return
	}

	var fill, border, textCol walk.Color
	switch btn.kind {
	case btnAccent:
		fill, border, textCol = colAccent, colAccent, colWhite
		if hover {
			fill, border = colAccentHover, colAccentHover
		}
		if pressed {
			fill, border = colAccentPress, colAccentPress
		}
		if !btn.enabled {
			fill, border, textCol = colPanel2, colPanel2, colDisabled
		}
	case btnSidebar:
		fill, border, textCol = colHover, colBorder, colText
		if hover {
			fill = colBtnHover
		}
	default:
		fill, border, textCol = colPanel2, colBorder, colText
		if hover {
			fill = colBtnHover
		}
		if pressed {
			fill = colHover
		}
		if !btn.enabled {
			textCol = colDisabled
		}
	}
	if btn.kind == btnSidebar {
		// 左下按钮区是禁区：设置不带红框，动画期间也照常填底色，
		// 不闪（旧写法动画中不填底，按钮框跟着闪、文字不闪）。
		roundRect(c, fill, border, r, 5)
	} else if btn.checked {
		// 按钮组选中态（画质档位/采集方式等）：深红底 + 亮红边框
		roundRect(c, colAccentTint, colAccent, r, 5)
		aaStrokeRoundRect(c, colAccent, rect(r.X+1, r.Y+1, r.Width-2, r.Height-2), 5, 1)
		if !btn.enabled {
			textCol = colDisabled
		}
	} else {
		roundRect(c, fill, border, r, 5)
	}
	if btn.label != "" {
		labelRect := r
		if isDropdownID(btn.id) {
			labelRect = rect(r.X+6, r.Y, r.Width-28, r.Height)
		}
		// 长标签（如模型名）放不下时悬停横向滚动，不再硬截断
		labelBg := fill
		if btn.checked {
			labelBg = colAccentTint
		}
		a.drawTextMarquee(c, "btn:"+btn.id, btn.label, fontBody, textCol,
			labelBg, labelRect, true)
	}
	if isDropdownID(btn.id) {
		arrowCol := colSub
		if !btn.enabled {
			arrowCol = colDisabled
		}
		drawText(c, "▾", fontBody, arrowCol,
			rect(r.X+r.Width-24, r.Y, 20, r.Height), fmtCenter)
	}
}

// ---------- 自绘下拉组件（所有选择型按钮统一） ----------
// 点开在按钮下方展开选项列表，当前项高亮，点选收起，点外部/Esc 关闭。
// 不再点一下轮换。下拉打开时隐藏原生输入框，避免原生控件盖住下拉层。

type dropOption struct {
	label string
	apply func()
}

type dropdownState struct {
	open       bool
	id         string
	anchor     walk.Rectangle
	options    []dropOption
	current    int
	hover      int
	rect       walk.Rectangle
	inSettings bool   // 设置弹窗内下拉（坐标为弹窗画布，不受红线约束）
	invalidate func() // 所属画布重绘（主窗或设置弹窗）
}

// isDropdownID 选择型按钮 id 集合（画 ▾ 箭头、点击展开下拉）。
func isDropdownID(id string) bool {
	switch id {
	case "setDefaultPage", "setRemoveDone", "setClosePanel", "setDevice", "setSmooth",
		"setThreads", "setCooldownWork", "setCooldownRest", "setUpdateCheck",
		"cmpPreset", "cmpRotate", "cmpFlip", "cmpFPS", "cmpFormat",
		"interpModel", "interpDedupMode",
		"vocalFormat", "vocalModel", "vocalSegment", "vocalOverlap",
		"vocalBitDepth", "vocalPreset":
		return true
	}
	return false
}

const dropItemH = 30

// dropdownRect 展开层位置：按钮下方，底部不够则向上翻，横向钳制在窗口内。
func (a *App) dropdownRect(winW, contentH int) walk.Rectangle {
	d := &a.dropdown
	w := d.anchor.Width
	if w < 200 {
		w = 200
	}
	h := len(d.options)*dropItemH + 8
	x := d.anchor.X
	if x+w > winW-8 {
		x = winW - 8 - w
	}
	if x < d.anchor.X && d.anchor.X >= navW && !d.inSettings {
		x = d.anchor.X // 参数栏下拉不越红线；宁可右溢出画布也不进导航
		if x+w > winW-8 {
			x = winW - 8 - w
		}
	}
	y := d.anchor.Y + d.anchor.Height + 4
	if y+h > contentH-4 {
		y = d.anchor.Y - h - 4
	}
	if y < 4 {
		y = 4
	}
	return rect(x, y, w, h)
}

func (a *App) openDropdown(id string) {
	b := a.cw.Bounds()
	l := a.computeLayout(b.Width, b.Height)
	var anchor walk.Rectangle
	found := false
	for _, btn := range l.buttons {
		if btn.id == id {
			anchor, found = btn.rect, true
		}
	}
	if !found {
		return
	}
	a.openDropdownAt(id, anchor, b.Width, b.Height-statusH, false, a.invalidate)
	a.cw.SetFocus()
}

// openDropdownAt 在任意画布（主窗/设置弹窗）锚点处展开下拉。
func (a *App) openDropdownAt(id string, anchor walk.Rectangle, winW, contentH int,
	inSettings bool, invalidate func()) {
	if a.dropdown.open && a.dropdown.id == id && a.dropdown.inSettings == inSettings {
		a.closeDropdown()
		return
	}
	opts, cur := a.dropdownOptions(id)
	if len(opts) == 0 {
		return
	}
	a.dropdown = dropdownState{open: true, id: id, anchor: anchor,
		options: opts, current: cur, hover: -1,
		inSettings: inSettings, invalidate: invalidate}
	a.dropdown.rect = a.dropdownRect(winW, contentH)
	if invalidate != nil {
		invalidate()
	}
}

func (a *App) closeDropdown() {
	if !a.dropdown.open {
		return
	}
	inv := a.dropdown.invalidate
	a.dropdown.open = false
	if inv != nil {
		inv()
	} else {
		a.invalidate()
	}
}

// dropdownMouseDown 下拉打开时接管点击：点选项选中，点外部关闭。
func (a *App) dropdownMouseDown(x, y int) bool {
	if !a.dropdown.open {
		return false
	}
	d := &a.dropdown
	r := d.rect
	if x >= r.X && x < r.X+r.Width && y >= r.Y && y < r.Y+r.Height {
		idx := (y - r.Y - 4) / dropItemH
		if idx >= 0 && idx < len(d.options) {
			apply := d.options[idx].apply
			a.closeDropdown()
			if apply != nil {
				apply()
			}
			a.saveSettings()
			if d.invalidate != nil {
				d.invalidate()
			} else {
				a.invalidate()
			}
		}
		return true
	}
	a.closeDropdown()
	return true
}

func (a *App) paintDropdown(c *walk.Canvas, winW, contentH int) {
	if !a.dropdown.open {
		return
	}
	d := &a.dropdown
	d.rect = a.dropdownRect(winW, contentH)
	r := d.rect
	roundRect(c, walk.RGB(0x02, 0x02, 0x03), walk.RGB(0x02, 0x02, 0x03),
		rect(r.X+3, r.Y+4, r.Width, r.Height), 6)
	roundRect(c, colPanel2, colAccent, r, 6)
	for i, opt := range d.options {
		ir := rect(r.X+4, r.Y+4+i*dropItemH, r.Width-8, dropItemH)
		itemBg := colPanel2
		switch {
		case i == d.current:
			itemBg = colAccentTint
			roundRect(c, itemBg, itemBg, ir, 4)
		case i == d.hover:
			itemBg = colBtnHover
			roundRect(c, itemBg, itemBg, ir, 4)
		}
		col := colText
		if i == d.current {
			col = colAccent
			drawText(c, "✓", fontBody, colAccent, rect(ir.X+6, ir.Y, 18, ir.Height), fmtCenter)
		}
		a.drawTextMarquee(c, fmt.Sprintf("drop:%s:%d", d.id, i), opt.label,
			fontBody, col, itemBg, rect(ir.X+26, ir.Y, ir.Width-32, ir.Height), false)
	}
}

// dropdownOptions 各选择型按钮的选项与当前项。
// 标注标准统一：凡有推荐值，选项后加「（推荐）」（与模型「（人声推荐）」
// 同一格式）；按钮上的已选值不带标注，避免截断难看。
func (a *App) dropdownOptions(id string) ([]dropOption, int) {
	mk := func(labels []string, cur int, set func(int)) ([]dropOption, int) {
		opts := make([]dropOption, len(labels))
		for i, lb := range labels {
			i := i
			opts[i] = dropOption{lb, func() { set(i) }}
		}
		return opts, cur
	}
	// onOff 关/开两项，rec 为推荐项下标（0 关 / 1 开）。
	onOff := func(cur bool, rec int, set func(bool)) ([]dropOption, int) {
		c := 0
		if cur {
			c = 1
		}
		labels := []string{"关", "开"}
		labels[rec] += "（推荐）"
		return mk(labels, c, func(i int) { set(i == 1) })
	}
	switch id {
	case "setDefaultPage":
		return mk([]string{"音乐转换（推荐）", "视频解析", "人声分离", "视频压缩", "视频补帧"},
			a.defaultPage, func(i int) { a.defaultPage = i })
	case "setRemoveDone":
		return onOff(a.removeDone, 0, func(b bool) { a.removeDone = b })
	case "setClosePanel":
		cur := 1 // 默认退出软件
		if a.closeToTray {
			cur = 0
		}
		return mk([]string{"最小化到系统托盘", "退出软件（推荐）"}, cur,
			func(i int) { a.closeToTray = i == 0 })
	case "setUpdateCheck":
		return onOff(a.autoCheckUpdate, 1, func(b bool) { a.autoCheckUpdate = b })
	case "setDevice":
		return mk([]string{"自动优先 GPU（推荐）", "强制 GPU (DirectML)", "CPU"},
			a.deviceMode, func(i int) {
				a.deviceMode = i
				a.vocalUseGPU = i != 2 // 与人声分离 GPU 勾选联动
			})
	case "setSmooth":
		return onOff(a.smoothPriority, 0, func(b bool) { a.smoothPriority = b })
	case "setThreads":
		vals := []int{0, 2, 4, 8, 16}
		cur := 0
		for i, v := range vals {
			if v == a.engineThreads {
				cur = i
			}
		}
		return mk([]string{"自动（推荐）", "2 线程", "4 线程", "8 线程", "16 线程"},
			cur, func(i int) { a.engineThreads = vals[i] })
	case "setCooldownWork":
		vals := []int{0, 10, 20, 30, 60}
		cur := 0
		for i, v := range vals {
			if v == a.cooldownWorkMin {
				cur = i
			}
		}
		return mk([]string{"关（推荐）", "连续 10 分钟", "连续 20 分钟", "连续 30 分钟", "连续 60 分钟"},
			cur, func(i int) { a.cooldownWorkMin = vals[i] })
	case "setCooldownRest":
		vals := []int{1, 3, 5, 10}
		cur := 0
		for i, v := range vals {
			if v == a.cooldownRestMin {
				cur = i
			}
		}
		return mk([]string{"1 分钟", "3 分钟（推荐）", "5 分钟", "10 分钟"},
			cur, func(i int) { a.cooldownRestMin = vals[i] })
	case "cmpPreset":
		// 选预设 → 质量滑杆平滑滑到该档锚点；非高质量档 Toast 警告
		return mk([]string{"极致压缩", "均衡", "高质量（推荐）"}, a.compressPreset,
			func(i int) { a.applyCompressPreset(i) })
	case "cmpRotate":
		return mk([]string{"不旋转（推荐）", "旋转 90°", "旋转 180°", "旋转 270°"},
			a.compressRotate, func(i int) { a.compressRotate = i })
	case "cmpFlip":
		return mk([]string{"不翻转（推荐）", "水平翻转", "垂直翻转", "双向翻转"},
			a.compressFlip, func(i int) { a.compressFlip = i })
	case "cmpFPS":
		cur := 0
		for i, v := range compressFPS {
			if v == a.compressFPS {
				cur = i
			}
		}
		return mk([]string{"原帧率（推荐）", "24 FPS", "30 FPS", "60 FPS"},
			cur, func(i int) { a.compressFPS = compressFPS[i] })
	case "cmpFormat":
		labels := make([]string, len(compressFormats))
		for i, f := range compressFormats {
			labels[i] = strings.ToUpper(f)
		}
		labels[0] += "（推荐）" // MP4 兼容性最好，为默认格式
		return mk(labels, a.compressFormat, func(i int) { a.compressFormat = i })
	case "interpModel":
		labels := make([]string, len(interp.Models))
		cur := 0
		for i, m := range interp.Models {
			labels[i] = m.Label
			if i == 0 {
				labels[i] += "（推荐）"
			}
			if m.ID == a.interpModelID {
				cur = i
			}
		}
		return mk(labels, cur, func(i int) { a.interpModelID = interp.Models[i].ID })
	case "interpDedupMode":
		return mk([]string{"智能检测（推荐）", "动漫模式"}, a.interpDedupMode,
			func(i int) { a.interpDedupMode = i })
	case "vocalFormat":
		return mk([]string{"WAV（无损，推荐）", "FLAC（无损）", "MP3（320k）"},
			a.vocalFormat, func(i int) { a.vocalFormat = i })
	case "vocalSegment":
		vals := []int{128, 256, 512}
		cur := 1
		for i, v := range vals {
			if v == a.vocalSegment {
				cur = i
			}
		}
		return mk([]string{"128（省显存）", "256（推荐）", "512（更快）"},
			cur, func(i int) { a.vocalSegment = vals[i] })
	case "vocalOverlap":
		vals := []float64{-1, 0.25, 0.5, 0.75}
		cur := 0
		for i, v := range vals {
			if v == a.vocalOverlap {
				cur = i
			}
		}
		return mk([]string{"Default（推荐）", "0.25", "0.5", "0.75"},
			cur, func(i int) { a.vocalOverlap = vals[i] })
	case "vocalBitDepth":
		vals := []string{"pcm16", "pcm24", "pcm32", "float"}
		cur := 0
		for i, v := range vals {
			if v == a.vocalBitDepth {
				cur = i
			}
		}
		return mk([]string{"PCM_16（推荐）", "PCM_24", "PCM_32", "Float"},
			cur, func(i int) { a.vocalBitDepth = vals[i] })
	case "vocalModel":
		a.refreshVocalModels()
		if len(a.vocalModels) == 0 {
			return []dropOption{{"（models 文件夹里没有 .onnx 模型）", nil}}, 0
		}
		opts := make([]dropOption, len(a.vocalModels))
		cur := 0
		for i, m := range a.vocalModels {
			m := m
			label := m.name
			if m.tag != "" {
				label += "（" + m.tag + "）"
			}
			opts[i] = dropOption{label, func() {
				a.vocalModelPath = m.path
				a.vocalLogf("已选模型：%s", m.name)
			}}
			if m.path == a.vocalModelPath {
				cur = i
			}
		}
		return opts, cur
	case "vocalPreset":
		if len(a.vocalPresets) == 0 {
			return []dropOption{{"（暂无保存的预设）", nil}}, 0
		}
		opts := make([]dropOption, len(a.vocalPresets))
		cur := -1
		for i, pr := range a.vocalPresets {
			pr := pr
			opts[i] = dropOption{pr.Name, func() { a.applyVocalPreset(pr) }}
			if pr.Name == a.vocalPresetName {
				cur = i
			}
		}
		return opts, cur
	}
	return nil, 0
}

// ---------- Toast 轻提示 ----------
// 小弹窗右下浮现、停留、渐变消失，不挡操作不抢焦点。

func (a *App) showToast(msg string) {
	a.toastText = msg
	a.toastStart = time.Now()
	a.invalidate()
}

const (
	toastFadeIn  = 150 * time.Millisecond
	toastHold    = 2200 * time.Millisecond
	toastFadeOut = 450 * time.Millisecond
)

func (a *App) toastAlpha() float64 {
	if a.toastText == "" {
		return 0
	}
	el := time.Since(a.toastStart)
	switch {
	case el < toastFadeIn:
		return float64(el) / float64(toastFadeIn)
	case el < toastFadeIn+toastHold:
		return 1
	case el < toastFadeIn+toastHold+toastFadeOut:
		return 1 - float64(el-toastFadeIn-toastHold)/float64(toastFadeOut)
	default:
		return 0
	}
}

func blendColor(bg, fg walk.Color, t float64) walk.Color {
	if t < 0 {
		t = 0
	}
	if t > 1 {
		t = 1
	}
	mix := func(b, f uint8) uint8 { return uint8(float64(b) + (float64(f)-float64(b))*t) }
	return walk.RGB(mix(uint8(bg), uint8(fg)),
		mix(uint8(bg>>8), uint8(fg>>8)),
		mix(uint8(bg>>16), uint8(fg>>16)))
}

func (a *App) paintToast(c *walk.Canvas, winW, contentH int) {
	alpha := a.toastAlpha()
	if alpha <= 0 {
		a.lastToastRect = walk.Rectangle{}
		return
	}
	maxW := 440
	if winW-36 < maxW {
		maxW = winW - 36
	}
	layout := layoutTooltipText(a.toastText, maxW, 14, 9, 7,
		measureCanvasText(c, fontBody))
	bottom := contentH - 16
	if a.page != pageSettings {
		bottom -= progAreaH // 浮在进度区上方，不遮当前进度
	}
	layout.rect.X = winW - layout.rect.Width - 18
	layout.rect.Y = bottom - layout.rect.Height
	a.lastToastRect = layout.rect
	paintTooltipLayout(c, layout, fontBody,
		blendColor(colBg, colPanel2, alpha),
		blendColor(colBg, colAccent, alpha),
		blendColor(colBg, colText, alpha))
}

// ---------- 统一进度条（红+粉红斜纹流动，完成变绿+勾） ----------
// 平滑生长：百分比数字显示目标值（先变），条身绘制值 progDisp[page]
// 由定时器 ease 追赶目标，不跳变；只重绘进度区防闪烁。

// progTarget 进度条目标值（0..1）：完成=1，失败/空闲=0。
func progTarget(prog float64, state int) float64 {
	switch state {
	case progDone:
		return 1
	case progFailed, progIdle:
		return 0
	}
	if prog < 0 {
		return 0
	}
	if prog > 1 {
		return 1
	}
	return prog
}

// pageProgress 各页当前目标进度与状态（定时器追赶用）。
func (a *App) pageProgress(page int) (float64, int) {
	switch page {
	case pageParse:
		return a.parseProgress, a.parseProgState
	case pageVocal:
		return a.vocalProgress, a.vocalProgState
	case pageCompress:
		return a.compressProgress, a.compressProgState
	case pageInterp:
		return a.interpProgress, a.interpProgState
	case pageConvert:
		return a.progress, a.convertProgState
	}
	return -1, progIdle // 设置页/预留页无进度条
}

// resetProgress 清空/清除已完成后进度条归位空闲（不挂已完成 100%）。
func (a *App) resetProgress(page int) {
	switch page {
	case pageParse:
		a.parseProgress, a.parseProgState = -1, progIdle
	case pageVocal:
		a.vocalProgress, a.vocalProgState = -1, progIdle
	case pageCompress:
		a.compressProgress, a.compressProgState = -1, progIdle
	case pageInterp:
		a.interpProgress, a.interpProgState = -1, progIdle
	default:
		a.progress, a.convertProgState = -1, progIdle
	}
	if page >= 0 && page < len(a.progDisp) {
		a.progDisp[page] = 0
	}
}

// beginProgress 新批次开始：条身从 0 重新生长，不从上批的满格往回缩。
func (a *App) beginProgress(page int) {
	if page >= 0 && page < len(a.progDisp) {
		a.progDisp[page] = 0
	}
}

// progAnimating 任一页条身还在追赶目标值。
func (a *App) progAnimating() bool {
	for page := 0; page < len(a.progDisp); page++ {
		prog, state := a.pageProgress(page)
		diff := progTarget(prog, state) - a.progDisp[page]
		if diff > 0.001 || diff < -0.001 {
			return true
		}
	}
	return false
}

func (a *App) paintProgress(c *walk.Canvas, r walk.Rectangle, prog float64, state, page int) {
	right := "空闲"
	switch state {
	case progRunning:
		if prog >= 0 {
			right = fmt.Sprintf("%d%%", int(progTarget(prog, state)*100+0.5))
		} else {
			right = "处理中…"
		}
	case progDone:
		right = "已完成 100%"
	case progFailed:
		right = "失败"
	case progCancelled:
		right = "已取消"
	}
	drawText(c, "当前进度", fontBody, colSub, rect(r.X, r.Y, 90, 18), fmtLeft)
	rightCol := colText
	if state == progFailed {
		rightCol = colDanger
	} else if state == progDone {
		rightCol = colSuccess
	} else if state == progIdle {
		rightCol = colHint
	}
	drawText(c, right, fontBody, rightCol, rect(r.X+r.Width-130, r.Y, 130, 18),
		walk.TextSingleLine|walk.TextVCenter|walk.TextRight)
	bar := rect(r.X, r.Y+21, r.Width, 16)
	// 圆润抗锯齿：GDI 圆角矩形边缘有像素锯齿，用外圈半透明感的
	// 混合色描边 + 内圈高光分层近似平滑边缘，半径取半高做胶囊形。
	roundRect(c, blendColor(colBg, colBorder, 0.45), blendColor(colBg, colBorder, 0.45), rect(bar.X-1, bar.Y-1, bar.Width+2, bar.Height+2), 9)
	roundRect(c, colPanel2, colBorder, bar, 8)
	disp := 0.0
	if page >= 0 && page < len(a.progDisp) {
		disp = a.progDisp[page]
	}
	fw := float64(bar.Width-2) * disp
	if fw <= 0.5 {
		return
	}
	fill := rect(bar.X+1, bar.Y+1, int(fw+0.5), bar.Height-2)
	done := state == progDone && disp >= 0.999
	baseCol, stripeCol := colPink, colAccent
	if done {
		baseCol, stripeCol = colSuccessDeep, colSuccessDark
	}
	// 填充严格裁剪在框内胶囊里：先裁到框内壁胶囊，再裁到填充自身
	// 胶囊（低百分比时半径随宽度收），底色与斜纹四角都不露出框外。
	inner := rect(bar.X+1, bar.Y+1, bar.Width-2, bar.Height-2)
	restoreInner := clipToCapsule(c, inner, (bar.Height-2)/2)
	// 填充宽度浮点亚像素：条身生长逐帧连续，不整像素跳格
	fillRadius := float64(fill.Height) / 2
	if fw/2 < fillRadius {
		fillRadius = fw / 2
	}
	if !aaRoundRectF(c, baseCol, baseCol, float64(fill.X), float64(fill.Y), fw, float64(fill.Height), fillRadius) {
		roundRect(c, baseCol, baseCol, fill, int(fillRadius))
	}
	// 斜纹：在胶囊裁剪内画 45° 粗线，浮点相位流动；填充右缘
	// 用浮点裁剪收住，斜纹不越过亚像素边缘
	restoreFill := clipTo(c, rect(fill.X, fill.Y, int(fw+0.5), fill.Height))
	phase := a.progPhase
	for phase >= 18 {
		phase -= 18
	}
	for sx := float64(fill.X-fill.Height-18) + phase; sx < float64(fill.X)+fw+float64(fill.Height); sx += 18 {
		aaLines(c, stripeCol, 7, []aaPoint{{float32(sx), float32(fill.Y + fill.Height + 4)}, {float32(sx) + float32(fill.Height+8), float32(fill.Y - 4)}})
	}
	restoreFill()
	restoreInner()
	if done {
		// 成功：整条变绿，中间自绘白色勾（✅ 式），明显可见
		cx, cy := bar.X+bar.Width/2, bar.Y+bar.Height/2
		aaLines(c, colWhite, 3, []aaPoint{{float32(cx - 8), float32(cy)}, {float32(cx - 2), float32(cy + 5)}, {float32(cx + 9), float32(cy - 5)}})
		aaStrokeRoundRect(c, colSuccess, bar, 8, 1)
	} else {
		aaStrokeRoundRect(c, blendColor(colPanel2, colBorder, 0.7), bar, 8, 1)
	}
}

func (a *App) progressBusy() bool {
	return a.converting || a.parsing || a.separating || a.compressing || a.interping
}

// startProgressTicker 约 16ms（60 帧）统一动画时钟：进度条平滑追赶+斜纹流动、
// 质量滑杆归位、marquee 滚动、Toast 渐变；全部只重绘各自小区域。
func (a *App) startProgressTicker() {
	go func() {
		t := time.NewTicker(16 * time.Millisecond)
		defer t.Stop()
		for range t.C {
			if a.mw == nil {
				continue
			}
			qualityAnim := a.qualityDisp != float64(a.compressQuality)
			if !a.progressBusy() && a.toastText == "" && !a.progAnimating() && !a.navAnim.active &&
				!qualityAnim && !a.marqueeActive() && !a.scrollAnimating() && !a.updateBannerAnimating() {
				continue
			}
			a.mw.Synchronize(func() {
				a.stepScrollAnim()   // 60 帧平滑滚动
				a.stepNavAnim()      // 导航切换动效
				a.stepUpdateBanner() // 更新横幅滑入/滑出，内容区随之平滑下移/恢复
				// 进度条追赶：每拍向目标靠近 30%（ease-out），接近时吸附
				anim := false
				for page := 0; page < len(a.progDisp); page++ {
					prog, state := a.pageProgress(page)
					target := progTarget(prog, state)
					diff := target - a.progDisp[page]
					if diff > 0.002 || diff < -0.002 {
						a.progDisp[page] += diff * 0.12 // 60 帧下与原 50ms 节奏等效的 ease-out
						anim = true
					} else if a.progDisp[page] != target {
						a.progDisp[page] = target
						anim = true
					}
				}
				if a.progressBusy() || anim {
					a.progPhase += 0.55 // 斜纹流动（浮点相位亚像素连续，不整像素跳）
					if a.lastProgRect.Width > 0 {
						a.invalidateRect(a.lastProgRect)
					}
				}
				// 质量滑杆平滑归位
				if a.qualityDisp != float64(a.compressQuality) {
					diff := float64(a.compressQuality) - a.qualityDisp
					if diff > 0.5 || diff < -0.5 {
						a.qualityDisp += diff * 0.15
					} else {
						a.qualityDisp = float64(a.compressQuality)
					}
					if a.page == pageCompress && a.lastQualityRect.Width > 0 {
						a.invalidateRect(a.lastQualityRect)
					}
				}
				// marquee：鼠标离开/元素消失则停并恢复省略号
				if a.marquee.key != "" && !a.marquee.done {
					if !a.mouseIn(a.marquee.rect) ||
						time.Since(a.marquee.seen) > 400*time.Millisecond {
						r := a.marquee.rect
						a.marquee = marqueeState{}
						a.invalidateRect(r)
					} else {
						a.invalidateRect(a.marquee.rect)
					}
				}
				if a.toastText != "" {
					if a.toastAlpha() <= 0 {
						a.toastText = ""
						if a.lastToastRect.Width > 0 {
							a.invalidateRect(a.lastToastRect)
						}
					} else if a.lastToastRect.Width > 0 {
						a.invalidateRect(a.lastToastRect)
					} else {
						a.invalidate()
					}
				}
			})
		}
	}()
}

func (a *App) paintList(c *walk.Canvas, l layout) {
	lr := l.listRect
	if len(a.items) == 0 {
		cx, cy := lr.X+lr.Width/2, lr.Y+lr.Height/2
		aaEllipse(c, colAccentTint, colAccentTint, rect(cx-34, cy-70, 68, 68))
		drawText(c, "♪", fontEmpty, colAccent, rect(cx-34, cy-70, 68, 68), fmtCenter)
		drawText(c, "拖入 .ncm 文件", fontEmpty, colText, rect(lr.X, cy+10, lr.Width, 24), fmtCenter)
		drawText(c, "支持批量添加，也可以拖到窗口任意位置", fontDesc, colHint, rect(lr.X, cy+38, lr.Width, 36), fmtWrapC)
		return
	}
	for i, it := range a.items {
		ry := lr.Y + i*(rowH+rowGap) - a.scrollPx
		if ry+rowH < lr.Y || ry > lr.Y+lr.Height {
			continue
		}
		r := rect(lr.X, ry, lr.Width, rowH)
		rowBg := colBg
		if a.selected[i] {
			rowBg = colAccentTint
			roundRect(c, colAccentTint, colAccent, r, 6)
		} else if a.hoverRow == i {
			rowBg = colHover
			roundRect(c, colHover, colHover, r, 6)
		}
		// 封面
		thumb := rect(r.X+9, r.Y+9, 40, 40)
		if it.cover != nil {
			c.DrawImageStretched(it.cover, thumb)
		} else {
			roundRect(c, colAccentTint, colAccentTint, thumb, 4)
			drawText(c, "♪", fontBody, colAccent, thumb, fmtCenter)
		}
		// 标题与副标题（截断时悬停横向滚动）
		tx := r.X + 61
		tw := r.Width - 61 - 92
		a.drawTextMarquee(c, fmt.Sprintf("row:%d:%d:t", pageConvert, i), it.title,
			fontBody, colText, rowBg, rect(tx, r.Y+8, tw, 20), false)
		a.drawTextMarquee(c, fmt.Sprintf("row:%d:%d:s", pageConvert, i), it.sub,
			fontRowSub, colHint, rowBg, rect(tx, r.Y+31, tw, 16), false)
		// 状态
		var st string
		var stCol walk.Color
		switch it.state {
		case stPending:
			st, stCol = "待转换", colHint
		case stConverting:
			st, stCol = "转换中…", colWarn
		case stDone:
			st, stCol = "已完成", colSuccess
		case stFailed:
			st, stCol = "失败", colDanger
		}
		drawText(c, st, fontHint, stCol, rect(r.X+r.Width-84, r.Y, 72, rowH),
			walk.TextSingleLine|walk.TextVCenter|walk.TextRight)
	}
	// 滚动条
	contentH := len(a.items)*(rowH+rowGap) - rowGap
	if contentH > lr.Height {
		thumbH := lr.Height * lr.Height / contentH
		if thumbH < 30 {
			thumbH = 30
		}
		maxScroll := contentH - lr.Height
		thumbY := lr.Y + (lr.Height-thumbH)*a.scrollPx/maxScroll
		roundRect(c, colBorder, colBorder, rect(lr.X+lr.Width-4, thumbY, 4, thumbH), 2)
	}
}

func (a *App) clampParseScroll() {
	max := len(a.parseItems)*(rowH+rowGap) - a.listRect.Height
	if max < 0 {
		max = 0
	}
	if a.parseScroll > max {
		a.parseScroll = max
	}
	if a.parseScroll < 0 {
		a.parseScroll = 0
	}
}

func (a *App) paintParseList(c *walk.Canvas, l layout) {
	lr := l.listRect
	if len(a.parseItems) == 0 {
		cx, cy := lr.X+lr.Width/2, lr.Y+lr.Height/2
		aaEllipse(c, colAccentTint, colAccentTint, rect(cx-34, cy-70, 68, 68))
		drawText(c, "▶", fontEmpty, colAccent, rect(cx-34, cy-70, 68, 68), fmtCenter)
		drawText(c, "粘贴抖音 / X / Instagram 链接", fontEmpty, colText, rect(lr.X, cy+10, lr.Width, 24), fmtCenter)
		drawText(c, "整段分享文案直接粘贴，多行可批量解析下载", fontDesc, colHint, rect(lr.X, cy+38, lr.Width, 36), fmtWrapC)
		return
	}
	for i, it := range a.parseItems {
		ry := lr.Y + i*(rowH+rowGap) - a.parseScroll
		if ry+rowH < lr.Y || ry > lr.Y+lr.Height {
			continue
		}
		r := rect(lr.X, ry, lr.Width, rowH)
		rowBg := colBg
		if a.parseSelected[i] {
			rowBg = colAccentTint
			roundRect(c, colAccentTint, colAccent, r, 6)
		} else if a.hoverRow == i {
			rowBg = colHover
			roundRect(c, colHover, colHover, r, 6)
		}
		thumb := rect(r.X+9, r.Y+9, 40, 40)
		if it.cover != nil {
			c.DrawImageStretched(it.cover, thumb)
		} else {
			roundRect(c, colAccentTint, colAccentTint, thumb, 4)
			glyph := "▶"
			switch it.platform {
			case "抖音":
				glyph = "抖"
			case "X":
				glyph = "X"
			case "Instagram":
				glyph = "IG"
			}
			drawText(c, glyph, fontBody, colAccent, thumb, fmtCenter)
		}
		tx := r.X + 61
		tw := r.Width - 61 - 92
		a.drawTextMarquee(c, fmt.Sprintf("row:%d:%d:t", pageParse, i), it.title,
			fontBody, colText, rowBg, rect(tx, r.Y+8, tw, 20), false)
		a.drawTextMarquee(c, fmt.Sprintf("row:%d:%d:s", pageParse, i), it.sub,
			fontRowSub, colHint, rowBg, rect(tx, r.Y+31, tw, 16), false)
		var st string
		var stCol walk.Color
		switch it.state {
		case stPending:
			st, stCol = "等待中", colHint
		case stConverting:
			if it.progress >= 0 {
				st = fmt.Sprintf("下载中 %d%%", int(it.progress*100))
			} else {
				st = "解析中…"
			}
			stCol = colWarn
		case stDone:
			st, stCol = "已完成", colSuccess
		case stFailed:
			st, stCol = "失败", colDanger
		}
		drawText(c, st, fontHint, stCol, rect(r.X+r.Width-84, r.Y, 72, rowH),
			walk.TextSingleLine|walk.TextVCenter|walk.TextRight)
		// 队列每项不再画小进度条，全软件只留下方统一大进度条
	}
	contentH := len(a.parseItems)*(rowH+rowGap) - rowGap
	if contentH > lr.Height {
		thumbH := lr.Height * lr.Height / contentH
		if thumbH < 30 {
			thumbH = 30
		}
		maxScroll := contentH - lr.Height
		thumbY := lr.Y + (lr.Height-thumbH)*a.parseScroll/maxScroll
		roundRect(c, colBorder, colBorder, rect(lr.X+lr.Width-4, thumbY, 4, thumbH), 2)
	}
}

// ---------- 交互 ----------

func (a *App) rowAt(x, y int) int {
	lr := a.listRect
	if x < lr.X || x >= lr.X+lr.Width || y < lr.Y || y >= lr.Y+lr.Height {
		return -1
	}
	scroll, count := a.scrollPx, len(a.items)
	if a.page == pageParse {
		scroll, count = a.parseScroll, len(a.parseItems)
	} else if a.page == pageVocal {
		scroll, count = a.vocalScroll, len(a.vocalItems)
	} else if a.page == pageCompress {
		scroll, count = a.compressScroll, len(a.compressItems)
	} else if a.page == pageInterp {
		scroll, count = a.interpScroll, len(a.interpItems)
	} else if a.page == pageSettings {
		return -1
	}
	i := (y - lr.Y + scroll) / (rowH + rowGap)
	if i < 0 || i >= count {
		return -1
	}
	// 点在行间空隙上不算
	if (y-lr.Y+scroll)%(rowH+rowGap) >= rowH {
		return -1
	}
	return i
}

func (a *App) onMouseMove(x, y int, _ walk.MouseButton) {
	a.mouseX, a.mouseY, a.mouseSeen = x, y, true
	if a.scrollDragMove(x, y) {
		return
	}
	// marquee 滚满冻结后，鼠标在该文本上动一下即重播
	if a.marquee.done && a.mouseIn(a.marquee.rect) {
		a.marquee.since = time.Now()
		a.marquee.done = false
		a.invalidateRect(a.marquee.rect)
	}
	if a.dropdown.open {
		a.cw.SetCursor(nil)
		d := &a.dropdown
		hover := -1
		r := d.rect
		if x >= r.X && x < r.X+r.Width && y >= r.Y && y < r.Y+r.Height {
			hover = (y - r.Y - 4) / dropItemH
			if hover >= len(d.options) {
				hover = -1
			}
		}
		if hover != d.hover {
			d.hover = hover
			a.invalidateRect(r)
		}
		return
	}
	if a.draggingQuality {
		a.setQualityFromX(x)
		return
	}
	b := a.cw.Bounds()
	l := a.computeLayout(b.Width, b.Height)
	if f, ok := a.editFieldAt(l, x, y); ok && f.enabled {
		a.cw.SetCursor(editIBeamCursor())
	} else {
		a.cw.SetCursor(nil)
	}
	id := ""
	if btn := l.hit(x, y); btn != nil && btn.enabled {
		id = btn.id
	}
	row := a.rowAt(x, y)
	if id != a.hoverID || row != a.hoverRow {
		// 只重绘 hover 变化的按钮/行区域，不再整窗重绘，鼠标移动不闪。
		for _, btn := range l.buttons {
			if btn.id == a.hoverID || btn.id == id {
				a.invalidateRect(btn.rect)
			}
		}
		lr := l.listRect
		scroll := a.scrollPx
		if a.page == pageParse {
			scroll = a.parseScroll
		} else if a.page == pageVocal {
			scroll = a.vocalScroll
		} else if a.page == pageCompress {
			scroll = a.compressScroll
		} else if a.page == pageInterp {
			scroll = a.interpScroll
		}
		for _, i := range []int{a.hoverRow, row} {
			if i >= 0 {
				a.invalidateRect(rect(lr.X, lr.Y+i*(rowH+rowGap)-scroll, lr.Width, rowH))
			}
		}
		a.hoverID = id
		a.hoverRow = row
		return
	}
	// hover 目标没变时，节流重绘鼠标所在横条，让日志/设置提示/元数据等
	// 非按钮非队列行的截断文本也能触发 marquee（80ms 一次，只画一条）。
	if x >= navW && !a.marqueeActive() && time.Since(a.lastStripRepaint) > 80*time.Millisecond {
		a.lastStripRepaint = time.Now()
		a.invalidateRect(rect(navW, y-12, b.Width-navW, 24))
	}
}

func (a *App) onMouseDown(x, y int, button walk.MouseButton) {
	if button&walk.RightButton != 0 {
		// 右键输入框假框：激活原生控件并弹出其右键菜单（粘贴/全选）
		if !a.dropdown.open {
			b := a.cw.Bounds()
			l := a.computeLayout(b.Width, b.Height)
			if f, ok := a.editFieldAt(l, x, y); ok {
				if f.enabled && a.activateEditField(f, x, y, false) {
					showEditContextMenu(f, a.cw.Handle(), x, y)
				}
				return
			}
		}
		return
	}
	if button&walk.LeftButton == 0 {
		return
	}
	a.cw.SetFocus()
	if a.dropdownMouseDown(x, y) {
		return
	}
	b := a.cw.Bounds()
	l := a.computeLayout(b.Width, b.Height)
	if a.scrollDragStart(l, x, y) {
		return
	}
	// 双击日志区弹出日志全文窗口（所有页通用）
	if l.logRect.Height > 0 && x >= l.logRect.X && x < l.logRect.X+l.logRect.Width &&
		y >= l.logRect.Y && y < l.logRect.Y+l.logRect.Height {
		now := time.Now()
		if a.page == a.lastLogClickPage && now.Sub(a.lastLogClickT) < 400*time.Millisecond {
			a.lastLogClickT = time.Time{}
			a.showLogDialog()
		} else {
			a.lastLogClickT, a.lastLogClickPage = now, a.page
		}
		return
	}
	// 点击输入框假框进入编辑（原生控件按点击位置落光标）；
	// 禁用框吞掉点击不穿透到列表行
	if f, ok := a.editFieldAt(l, x, y); ok {
		if f.enabled {
			a.activateEditField(f, x, y, false)
		}
		return
	}
	if btn := l.hit(x, y); btn != nil {
		if btn.id == "cmpQuality" && btn.enabled {
			a.draggingQuality = true
			a.setQualityFromX(x)
			return
		}
		if btn.enabled {
			a.pressedID = btn.id
			a.invalidate()
		}
		return
	}
	if i := a.rowAt(x, y); i >= 0 {
		ctrl := button&walk.MouseButton(0x0008) != 0 // MK_CONTROL
		selected := a.selected
		if a.page == pageParse {
			selected = a.parseSelected
		} else if a.page == pageVocal {
			selected = a.vocalSelected
		} else if a.page == pageCompress {
			selected = a.compressSelected
		} else if a.page == pageInterp {
			selected = a.interpSelected
		}
		if ctrl {
			if selected[i] {
				delete(selected, i)
			} else {
				selected[i] = true
			}
		} else {
			for k := range selected {
				delete(selected, k)
			}
			selected[i] = true
		}
		if a.page == pageCompress {
			a.fillCompressDims(a.compressItems[i])
		}
		// 双击打开所在文件夹
		now := time.Now()
		if i == a.lastClickI && now.Sub(a.lastClickT) < 400*time.Millisecond {
			dir := a.parseOutDir
			if a.page == pageParse {
				if a.parseItems[i].outPath != "" {
					dir = filepath.Dir(a.parseItems[i].outPath)
				}
			} else if a.page == pageVocal {
				dir = a.vocalOutDir
				if a.vocalItems[i].outPath != "" {
					dir = filepath.Dir(a.vocalItems[i].outPath)
				}
			} else if a.page == pageCompress {
				dir = a.compressOutDir
				if a.compressItems[i].outPath != "" {
					dir = filepath.Dir(a.compressItems[i].outPath)
				}
			} else if a.page == pageInterp {
				dir = a.interpOutDir
				if a.interpItems[i].outPath != "" {
					dir = filepath.Dir(a.interpItems[i].outPath)
				}
			} else {
				dir = filepath.Dir(a.items[i].path)
				if a.items[i].state == stDone {
					dir = a.outDir
				}
			}
			exec.Command("explorer", dir).Start()
		}
		a.lastClickT, a.lastClickI = now, i
		a.invalidate()
	}
}

func (a *App) onMouseUp(x, y int, button walk.MouseButton) {
	if a.scrollDragEnd() {
		return
	}
	if a.draggingQuality {
		a.draggingQuality = false
		a.saveSettings()
		return
	}
	if button&walk.LeftButton == 0 || a.pressedID == "" {
		return
	}
	id := a.pressedID
	a.pressedID = ""
	b := a.cw.Bounds()
	l := a.computeLayout(b.Width, b.Height)
	if btn := l.hit(x, y); btn != nil && btn.id == id && btn.enabled {
		a.doAction(id)
	}
	a.invalidate()
}

func (a *App) onKeyDown(key walk.Key) {
	if key == walk.KeyEscape {
		a.closeDropdown()
		return
	}
	if key != walk.KeyDelete {
		return
	}
	if a.page == pageSettings {
		return
	}
	if a.page == pageParse {
		if len(a.parseSelected) > 0 && !a.parsing {
			a.removeParseItems(func(i int, _ *ParseItem) bool { return a.parseSelected[i] })
			if len(a.parseItems) == 0 {
				a.resetProgress(pageParse)
			}
			a.statusBar = "已从列表移除选中项"
		}
		return
	}
	if a.page == pageVocal {
		if len(a.vocalSelected) > 0 && !a.separating {
			a.removeVocalItems(func(i int, _ *VocalItem) bool { return a.vocalSelected[i] })
			if len(a.vocalItems) == 0 {
				a.resetProgress(pageVocal)
			}
			a.statusBar = "已从列表移除选中项"
		}
		return
	}
	if a.page == pageCompress {
		if len(a.compressSelected) > 0 && !a.compressing {
			a.removeCompressItems(func(i int, _ *CompressItem) bool { return a.compressSelected[i] })
			if len(a.compressItems) == 0 {
				a.resetProgress(pageCompress)
			}
			a.statusBar = "已从列表移除选中项"
		}
		return
	}
	if a.page == pageInterp {
		if len(a.interpSelected) > 0 && !a.interping {
			a.removeInterpItems(func(i int, _ *CompressItem) bool { return a.interpSelected[i] })
			if len(a.interpItems) == 0 {
				a.resetProgress(pageInterp)
			}
			a.statusBar = "已从列表移除选中项"
		}
		return
	}
	if len(a.selected) > 0 && !a.converting {
		a.removeItems(func(i int, _ *Item) bool { return a.selected[i] })
		if len(a.items) == 0 {
			a.resetProgress(pageConvert)
		}
		a.statusBar = "已从列表移除选中项"
	}
}

func (a *App) removeParseItems(pred func(i int, it *ParseItem) bool) {
	kept := a.parseItems[:0]
	for i, it := range a.parseItems {
		if pred(i, it) {
			if it.cover != nil {
				it.cover.Dispose()
			}
		} else {
			kept = append(kept, it)
		}
	}
	a.parseItems = kept
	a.parseSelected = map[int]bool{}
	a.clampParseScroll()
	a.invalidate()
}

func (a *App) doAction(id string) {
	if isDropdownID(id) {
		a.openDropdown(id)
		return
	}
	if a.doVocalAction(id) || a.doCompressAction(id) || a.doInterpAction(id) || a.doSettingsAction(id) {
		a.invalidate()
		return
	}
	switch id {
	case "navConvert":
		a.switchPage(pageConvert)
	case "navParse":
		a.switchPage(pageParse)
	case "navVocal":
		a.switchPage(pageVocal)
	case "navCompress":
		a.switchPage(pageCompress)
	case "navInterp":
		a.switchPage(pageInterp)
	case "settings":
		a.showSettingsDialog()
	case "donate":
		a.showDonateDialog()
	case "pasteClip":
		if text, err := walk.Clipboard().Text(); err == nil && strings.TrimSpace(text) != "" {
			existing := ""
			if a.input != nil {
				existing = a.input.Text()
			}
			if strings.TrimSpace(existing) != "" && !strings.HasSuffix(existing, "\n") {
				existing += "\r\n"
			}
			if a.input != nil {
				a.input.SetText(existing + text)
				if f, ok := a.editFieldByID("parseLink"); ok {
					a.activateEditField(f, -1, -1, false) // 显示原生框，光标文末
				}
			}
			a.statusBar = fmt.Sprintf("已粘贴剪贴板内容（%d 字），请在上方输入框确认", len([]rune(text)))
		} else {
			a.statusBar = "剪贴板里没有文字"
		}
	case "clearInput":
		if a.input != nil {
			a.input.SetText("")
			if f, ok := a.editFieldByID("parseLink"); ok {
				a.activateEditField(f, -1, -1, false)
			}
		}
	case "browseParse":
		dlg := new(walk.FileDialog)
		dlg.Title = "选择下载目录"
		if ok, _ := dlg.ShowBrowseFolder(a.mw); ok {
			a.parseOutDir = dlg.FilePath
			if a.parseOutDirEdit != nil {
				a.parseOutDirEdit.SetText(a.parseOutDir)
			}
			a.saveSettings()
			a.parseLogf("下载目录：%s", a.parseOutDir)
		}
	case "tbParseRemove":
		a.removeParseItems(func(i int, _ *ParseItem) bool { return a.parseSelected[i] })
		if len(a.parseItems) == 0 {
			a.resetProgress(pageParse)
		}
		a.statusBar = "已从列表移除选中项（不删除已下载文件）"
	case "tbParseClear":
		a.removeParseItems(func(int, *ParseItem) bool { return true })
		a.resetProgress(pageParse)
		a.statusBar = "列表已清空（不删除已下载文件）"
	case "tbParseClearDone":
		a.removeParseItems(func(_ int, it *ParseItem) bool { return it.state == stDone })
		a.resetProgress(pageParse)
		a.statusBar = "已清除完成项"
	case "runParse":
		a.startParse()
	case "addFiles", "tbAdd":
		dlg := new(walk.FileDialog)
		dlg.Title = "选择网易云 .ncm 文件"
		dlg.Filter = "网易云音乐 (*.ncm)|*.ncm|全部文件 (*.*)|*.*"
		if ok, _ := dlg.ShowOpenMultiple(a.mw); ok {
			a.addPaths(dlg.FilePaths)
		}
	case "addFolder":
		dlg := new(walk.FileDialog)
		dlg.Title = "选择包含 .ncm 的文件夹"
		if ok, _ := dlg.ShowBrowseFolder(a.mw); ok {
			a.addPaths([]string{dlg.FilePath})
		}
	case "browse":
		dlg := new(walk.FileDialog)
		dlg.Title = "选择输出目录"
		if ok, _ := dlg.ShowBrowseFolder(a.mw); ok {
			a.outDir = dlg.FilePath
			if a.outDirEdit != nil {
				a.outDirEdit.SetText(a.outDir)
			}
			a.saveSettings()
			a.logf("输出目录：%s", a.outDir)
		}
	case "toggleCover":
		a.exportCover = !a.exportCover
		a.saveSettings()
	case "toggleRemember":
		a.remember = !a.remember
		a.saveSettings()
	case "tbRemove":
		a.removeItems(func(i int, _ *Item) bool { return a.selected[i] })
		if len(a.items) == 0 {
			a.resetProgress(pageConvert)
		}
		a.statusBar = "已从列表移除选中项（不删除原文件）"
	case "tbClear":
		a.removeItems(func(int, *Item) bool { return true })
		a.resetProgress(pageConvert)
		a.statusBar = "列表已清空（不删除原文件）"
	case "tbClearDone":
		a.removeItems(func(_ int, it *Item) bool { return it.state == stDone })
		a.resetProgress(pageConvert)
		a.statusBar = "已清除完成项"
	case "openOut":
		if dir, ok := a.resolveOutDir(a.page); ok {
			exec.Command("explorer", dir).Start()
		}
	case "help":
		showDarkMsgBox(a.mw, "使用说明",
			"【音乐转换】\n"+
				"1. 把网易云下载的 .ncm 文件拖进窗口任意位置，或点「添加 .ncm 文件」/「添加文件夹」，可批量添加。\n"+
				"2. 输出目录默认是系统桌面，可直接在目录框里粘贴或打字输入路径（带引号、%USERPROFILE% 这类环境变量都能识别），也可以点「浏览…」选择；目录不存在时会询问是否创建。点「开始转换」，整批按顺序转换，单个失败不影响其他文件。\n"+
				"3. 转出的 MP3/FLAC 本身就带封面、歌名和歌手，在资源管理器里直接显示专辑封面。\n"+
				"4. 也可以把 .ncm 直接拖到程序图标上，转换结果生成在原文件旁边。\n\n"+
				"【视频解析】\n"+
				"1. 左侧切到「视频解析」，把抖音 / X / Instagram 的分享链接或整段分享文案粘贴进输入框，多行可批量。\n"+
				"2. 下载目录默认是系统桌面，可直接在目录框里粘贴或打字输入路径，也可以点「浏览…」选择；目录不存在时会询问是否创建。点「解析并下载」。图集会全部下载；抖音实况图默认同时下载一张实况封面图和一段实况视频，同名前缀配对（如 xxx_01.jpg + xxx_01.mp4）。\n"+
				"3. 只支持公开作品；Instagram Stories 和私密账号不支持。\n\n"+
				"【人声分离】\n"+
				"1. 左侧切到「人声分离」，把 MP3/FLAC/WAV/M4A/OGG 音频或 MP4 等视频拖进窗口，或点「添加音频/视频文件」，可批量。\n"+
				"2. 输出目录默认系统桌面（可粘贴/打字输入），可选模型（models 文件夹里的 .onnx 自动列出）、输出格式 WAV/FLAC/MP3、WAV 位深、分段/重叠、只要人声或伴奏、只分离前 30 秒、标准化防爆音，还可保存命名预设；参数栏可滚轮滚动。点「开始分离」生成「歌名_人声」和「歌名_伴奏」。\n"+
				"3. 分离在本机 AI 模型上完成：默认优先用显卡（DirectML，核显也行），不可用自动改 CPU 并在日志说明。CPU 分离一首歌约需歌曲时长的 0.5–1.5 倍，GPU 快很多。\n"+
				"4. 引擎在程序目录 engines 文件夹、模型在 models 文件夹，请勿删除或改名。\n\n"+
				"【视频压缩】\n"+
				"1. 左侧切到「视频压缩」，把视频拖进窗口或点工具栏「添加文件」，可批量队列。左侧预览区显示封面与元数据（大小/格式/时长/尺寸/FPS）。\n"+
				"2. 输出设置：压缩预设、质量滑杆、静音、尺寸宽高（添加视频自动填原尺寸，比例锁定改一算一）、旋转/翻转、FPS、输出格式（MP4/MKV/WebM/MOV）；勾选「输出到原路径」则每个视频输出回源文件目录（_compressed 后缀）。\n"+
				"3. 点「开始压缩」，完成后列表显示压缩前后大小与压缩率。默认优先硬件编码（NVENC/QSV/AMF），不可用自动回退 CPU 并在日志说明。\n\n"+
				"【视频补帧】\n"+
				"1. 左侧切到「视频补帧」，把视频拖进窗口或点工具栏「添加文件」，可批量队列。选补帧模型（RIFE v4.13 推荐 / v4.6）和目标帧率（30/60/120/指定），点「开始补帧」。首次补帧会自动下载引擎与模型（约 17 MB，只抽需要的部分，不下整个官方包），之后离线可用。\n"+
				"2. 转场识别开启时，镜头切换处分段补帧、不跨镜插帧，防鬼影。\n"+
				"3. 「一键去除重复帧」：动画一拍二/一拍三的重复画面先删掉再补帧（智能检测推荐，动漫模式更宽松）；也可以点「单独去重导出」，只删重复帧、按内容帧率导出、时长不变，不需要下载引擎。\n"+
				"4. 补帧在本机显卡（Vulkan，NVIDIA/AMD/Intel 均可）完成，导出优先硬件编码、失败自动回退 CPU 并在日志说明。\n\n"+
				"【设置】\n"+
				"左下角「设置」可调默认打开界面、计算设备（GPU/CPU）、引擎线程、临时缓存目录等，改动即时保存。\n\n"+
				"双击列表行可打开所在文件夹；Delete 键移除选中项。全部在本机处理，不上传文件，解析不经任何服务器。",
			walk.MsgBoxIconInformation)
	case "about":
		showDarkMsgBox(a.mw, "关于",
			appName+" "+appVersion+"（测试版）\n作者：Noneks\n\n音乐转换、视频解析与人声分离全部在本机完成，不上传任何文件，解析不经服务器。\n\n"+
				"第三方组件致谢：人声分离模型 UVR-MDX-NET-Voc_FT（Ultimate Vocal Remover / MDX-Net，MIT）；推理引擎 ONNX Runtime 与 DirectML（Microsoft，MIT）；音视频编解码 FFmpeg（GPLv3 构建，许可全文见 engines/LICENSES）；引擎运行时 Python（PSF）与 NumPy（BSD）；视频补帧引擎 RIFE ncnn Vulkan（nihui/TNTwise，MIT，按需下载到 engines/rife，许可见该目录 NOTICE.txt）。引擎与模型分别放在程序目录的 engines 与 models 文件夹。\n\n"+parseDisclaimer,
			walk.MsgBoxIconInformation)
	case "run":
		a.startConvert()
	}
	a.invalidate()
}

func (a *App) startConvert() {
	var todo []*Item
	for _, it := range a.items {
		if it.state == stPending || it.state == stFailed {
			todo = append(todo, it)
		}
	}
	if len(todo) == 0 {
		a.status = "全部已转换完成"
		a.statusBar = "全部已转换完成"
		a.showToast("全部已转换完成")
		return
	}
	if _, ok := a.resolveOutDir(pageConvert); !ok {
		a.status = "已取消：请先确认输出目录"
		a.statusBar = a.status
		return
	}
	a.converting = true
	a.convertProgState = progRunning
	a.progress = 0
	a.beginProgress(pageConvert)
	a.status = fmt.Sprintf("正在转换 0 / %d…", len(todo))
	a.logf("开始转换 %d 个文件 → %s", len(todo), a.outDir)
	a.invalidate()

	outDir, exportCover := a.outDir, a.exportCover
	go func() {
		okCount, failCount := 0, 0
		for i, it := range todo {
			a.mw.Synchronize(func() {
				it.state = stConverting
				a.status = fmt.Sprintf("正在转换 %d / %d：%s", i+1, len(todo), it.title)
				a.invalidate()
			})
			out, err := core.Convert(it.path, outDir, exportCover)
			a.mw.Synchronize(func() {
				if err != nil {
					it.state = stFailed
					it.errMsg = err.Error()
					failCount++
					a.logf("失败：%s（%s）", filepath.Base(it.path), err.Error())
				} else {
					it.state = stDone
					okCount++
					a.noteSuccess()
					a.logf("完成：%s", filepath.Base(out))
				}
				a.progress = float64(i+1) / float64(len(todo))
				a.invalidate()
			})
		}
		a.mw.Synchronize(func() {
			a.converting = false
			if failCount > 0 && okCount == 0 {
				a.convertProgState = progFailed
				a.progress = 0
			} else {
				a.convertProgState = progDone
			}
			if a.removeDone {
				a.removeItems(func(_ int, it *Item) bool { return it.state == stDone })
			}
			a.status = fmt.Sprintf("全部完成：成功 %d 个，失败 %d 个", okCount, failCount)
			a.statusBar = a.status
			a.logf("全部完成：成功 %d 个，失败 %d 个", okCount, failCount)
			a.invalidate()
			a.maybeShowDonate()
		})
	}()
}

// ---------- 视频解析执行 ----------

func (a *App) startParse() {
	if a.parsing {
		return
	}
	text := ""
	if a.input != nil {
		text = a.input.Text()
	}
	urls := parser.ExtractURLs(text)
	if len(urls) == 0 {
		a.parseStatus = "没有找到链接，请粘贴抖音 / X / Instagram 分享链接"
		a.statusBar = a.parseStatus
		a.showToast("没有找到链接，请先粘贴分享链接")
		a.invalidate()
		return
	}
	if _, ok := a.resolveOutDir(pageParse); !ok {
		a.parseStatus = "已取消：请先确认输出目录"
		a.statusBar = a.parseStatus
		a.invalidate()
		return
	}
	// 新链接入队（与列表已有链接去重），失败项可重试
	var todo []*ParseItem
	for _, raw := range urls {
		var existing *ParseItem
		for _, it := range a.parseItems {
			if it.url == raw {
				existing = it
				break
			}
		}
		if existing != nil {
			if existing.state == stFailed {
				existing.state = stPending
				existing.errMsg = ""
				todo = append(todo, existing)
			}
			continue
		}
		platform := parser.DetectPlatform(raw)
		it := &ParseItem{
			url:      raw,
			title:    raw,
			platform: platform.DisplayName(),
			state:    stPending,
			progress: -1,
		}
		if platform == "" {
			it.sub = "不支持的链接"
		} else {
			it.sub = it.platform + " · 等待解析"
		}
		a.parseItems = append(a.parseItems, it)
		todo = append(todo, it)
	}
	if len(todo) == 0 {
		a.parseStatus = "这些链接都已经下载过了"
		a.statusBar = a.parseStatus
		a.showToast("这些链接都已经下载过了")
		a.invalidate()
		return
	}
	a.parsing = true
	a.parseProgState = progRunning
	a.parseProgress = 0
	a.beginProgress(pageParse)
	a.parseStatus = fmt.Sprintf("正在解析 0 / %d…", len(todo))
	a.parseLogf("开始解析 %d 条链接 → %s", len(todo), a.parseOutDir)
	a.invalidate()

	outDir := a.parseOutDir
	go func() {
		okCount, failCount := 0, 0
		for i, it := range todo {
			a.mw.Synchronize(func() {
				it.state = stConverting
				it.progress = -1
				a.parseStatus = fmt.Sprintf("正在解析 %d / %d…", i+1, len(todo))
				a.invalidate()
			})
			err := a.parseAndDownload(it, outDir, i, len(todo))
			a.mw.Synchronize(func() {
				if err != nil {
					it.state = stFailed
					it.errMsg = err.Error()
					it.sub = err.Error()
					failCount++
					a.parseLogf("失败：%s（%s）", it.url, err.Error())
				} else {
					it.state = stDone
					okCount++
					a.noteSuccess()
					a.parseLogf("完成：%s（%s）", it.title, parser.FormatSize(it.size))
				}
				a.parseProgress = float64(i+1) / float64(len(todo))
				a.invalidate()
			})
		}
		a.mw.Synchronize(func() {
			a.parsing = false
			if failCount > 0 && okCount == 0 {
				a.parseProgState = progFailed
				a.parseProgress = 0
			} else {
				a.parseProgState = progDone
			}
			if a.removeDone {
				a.removeParseItems(func(_ int, it *ParseItem) bool { return it.state == stDone })
			}
			a.parseStatus = fmt.Sprintf("全部完成：成功 %d 条，失败 %d 条", okCount, failCount)
			a.statusBar = a.parseStatus
			a.parseLogf("全部完成：成功 %d 条，失败 %d 条", okCount, failCount)
			a.invalidate()
			a.maybeShowDonate()
		})
	}()
}

// parseAndDownload 解析一条链接并下载全部文件；任一文件失败整条记失败，
// 已下载成功的文件保留。进度按文件数与字节数综合显示。
func (a *App) parseAndDownload(it *ParseItem, outDir string, itemIdx, itemTotal int) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	result, err := parser.Parse(ctx, it.url)
	if err != nil {
		return err
	}
	tasks := parser.PlanDownloads(result)
	if len(tasks) == 0 {
		return fmt.Errorf("没有可下载的文件")
	}
	cover := fetchCoverThumb(result.Cover)
	a.mw.Synchronize(func() {
		it.title = result.Title
		it.platform = result.Platform.DisplayName()
		parts := []string{it.platform}
		if result.Author != "" {
			parts = append(parts, result.Author)
		}
		if result.MediaType == "image" {
			parts = append(parts, fmt.Sprintf("%d 个文件", len(tasks)))
		} else if result.DurationMs > 0 {
			parts = append(parts, fmt.Sprintf("%d 秒", result.DurationMs/1000))
		}
		it.sub = strings.Join(parts, "  ·  ")
		if cover != nil {
			it.cover = cover
		}
		a.invalidate()
	})

	var totalSize int64
	for idx, task := range tasks {
		path, size, err := parser.DownloadTask(ctx, task, outDir, result.Referer(),
			func(done, total int64) {
				frac := 0.0
				if total > 0 {
					frac = float64(done) / float64(total)
				}
				overall := (float64(idx) + frac) / float64(len(tasks))
				a.mw.Synchronize(func() {
					it.progress = overall
					// 大进度条按字节连续推进（队列小条已删，只看大条）
					a.parseProgress = (float64(itemIdx) + overall) / float64(itemTotal)
					a.invalidate()
				})
			})
		if err != nil {
			return fmt.Errorf("%s 下载失败：%w", task.Name, err)
		}
		totalSize += size
		if it.outPath == "" {
			it.outPath = path
		}
	}
	it.size = totalSize
	a.mw.Synchronize(func() {
		it.progress = 1
		it.sub = it.sub + "  ·  " + parser.FormatSize(totalSize)
		a.invalidate()
	})
	return nil
}

// fetchCoverThumb 下载封面做列表缩略图，失败返回 nil（不影响主流程）。
func fetchCoverThumb(coverURL string) *walk.Bitmap {
	if coverURL == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, coverURL, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil
	}
	return makeThumb(data)
}

// ---------- 赞赏作者弹窗 ----------

// 赞赏说明文字与作者提供的图一逐字一致，不要改写。
const (
	donateTitle = "赞赏作者"
	donateBody1 = "赞赏全凭自愿,只是想表达对作者的一份心意与鼓励,与软件本身无关,这并非交易,也没有任何回报承诺。谢谢你愿为这份心意停留。"
	donateBody2 = "若你尚未满 18 岁,可在取得监护人同意后再考虑,感谢理解。"
	donateFoot  = "用手机扫描上图即可"
)

func (a *App) showDonateDialog() {
	img, _, err := image.Decode(bytes.NewReader(zanshangJPEG))
	if err != nil {
		return
	}
	bmp, err := walk.NewBitmapFromImage(img)
	if err != nil {
		return
	}
	defer bmp.Dispose()

	var dlg *walk.Dialog
	var cw *walk.CustomWidget
	hoverClose := false
	closeRect := rect(560-44, 8, 36, 36)

	paint := func(c *walk.Canvas, _ walk.Rectangle) error {
		b := cw.Bounds()
		w, h := b.Width, b.Height
		closeRect = rect(w-44, 8, 36, 36)
		fillRect(c, walk.RGB(0x1B, 0x1E, 0x24), rect(0, 0, w, h))
		// 标题与关闭按钮
		drawText(c, donateTitle, fontLogo, colText, rect(24, 14, w-80, 28), fmtLeft)
		if hoverClose {
			roundRect(c, colBtnHover, colBtnHover, closeRect, 6)
		}
		drawText(c, "×", fontIcon, colSub, closeRect, fmtCenter)
		fillRect(c, colDivider, rect(24, 52, w-48, 1))
		// 说明文字（逐字）
		drawText(c, donateBody1, fontBody, colSub, rect(24, 64, w-48, 52),
			walk.TextWordbreak|walk.TextTop)
		drawText(c, donateBody2, fontBody, colSub, rect(24, 122, w-48, 24),
			walk.TextWordbreak|walk.TextTop)
		// 白色卡片 + 赞赏码
		card := rect((w-360)/2, 176, 360, 392)
		roundRect(c, colWhite, colWhite, card, 6)
		c.DrawImageStretched(bmp, rect(card.X+15, card.Y+15, 330, 330))
		drawText(c, "请作者喝一杯咖啡", fontBody, walk.RGB(0x33, 0x33, 0x33),
			rect(card.X, card.Y+352, card.Width, 24), fmtCenter)
		drawText(c, donateFoot, fontDesc, colHint, rect(0, card.Y+card.Height+14, w, 20), fmtCenter)
		return nil
	}

	dialog := Dialog{
		AssignTo:  &dlg,
		Icon:      dounaiIconProp(),
		Title:     donateTitle,
		FixedSize: true,
		// walk 的 Dialog.Show 在有 Layout 时忽略 Size、按内容 MinSizeHint
		// 收缩窗口（v2.1.6 实机弹窗只有约 150×90 的根因）。
		// 必须用 MinSize/MaxSize 把尺寸显式锁定，手动与自动弹出都生效。
		Size:       Size{Width: 560, Height: 640},
		MinSize:    Size{Width: 560, Height: 640},
		MaxSize:    Size{Width: 560, Height: 640},
		Layout:     VBox{MarginsZero: true, SpacingZero: true},
		Background: SolidColorBrush{Color: walk.RGB(0x1B, 0x1E, 0x24)},
		Children: []Widget{
			CustomWidget{
				AssignTo:            &cw,
				MinSize:             Size{Width: 560, Height: 640},
				PaintMode:           PaintBuffered,
				InvalidatesOnResize: true,
				Paint:               paint,
				OnMouseMove: func(x, y int, _ walk.MouseButton) {
					hover := x >= closeRect.X && x < closeRect.X+closeRect.Width &&
						y >= closeRect.Y && y < closeRect.Y+closeRect.Height
					if hover != hoverClose {
						hoverClose = hover
						win.InvalidateRect(cw.Handle(), nil, false)
					}
				},
				OnMouseDown: func(x, y int, button walk.MouseButton) {
					if button&walk.LeftButton == 0 {
						return
					}
					if x >= closeRect.X && x < closeRect.X+closeRect.Width &&
						y >= closeRect.Y && y < closeRect.Y+closeRect.Height {
						dlg.Close(0)
					}
				},
			},
		},
	}
	if err := dialog.Create(a.mw); err != nil {
		return
	}
	applyDialogChrome(dlg)
	dlg.Run() // 模态，居中于主窗
}

// ---------- 入口 ----------

func main() {
	// 启动/运行期任何 panic 都写崩溃日志并弹窗，绝不闪退无声无息
	defer func() {
		if r := recover(); r != nil {
			reportCrash(nil, "main panic", r)
		}
	}()
	// 拖文件到 exe 图标上：直接转换到原文件旁边（封面嵌进音乐文件）
	if len(os.Args) > 1 {
		for _, p := range os.Args[1:] {
			if strings.HasSuffix(strings.ToLower(p), ".ncm") {
				core.Convert(p, filepath.Dir(p), false)
			}
		}
		return
	}
	// 单实例：已有实例在运行就唤起它的窗口（托盘隐藏/最小化也
	// 恢复置前），本进程退出不新开。上面的 .ncm 参数模式已
	// return，不受拦截；更新重启时旧进程先退出、Mutex 已释放，
	// 新版正常成为首实例（见 single_instance.go）。
	if !acquireSingleInstance() {
		return
	}

	initFonts()
	app := &App{
		selected:         map[int]bool{},
		parseSelected:    map[int]bool{},
		vocalSelected:    map[int]bool{},
		compressSelected: map[int]bool{},
		interpSelected:   map[int]bool{},
		textWidthCache:   map[textMeasureKey]int{},
		scrollTargets:    map[string]float64{},
		scrollPos:        map[string]float64{},
		scrollVel:        map[string]float64{},
		scrollAnimFrom:   map[string]float64{},
		scrollAnimStart:  map[string]time.Time{},
		scrollAnimDur:    map[string]time.Duration{},
		logScrollPx:      map[int]int{},
		logFollow:        map[int]bool{},
		progress:         -1,
		parseProgress:    -1,
		vocalProgress:    -1,
		compressProgress: -1,
		interpProgress:   -1,
		status:           "添加 .ncm 文件后点「开始转换」",
		parseStatus:      "粘贴链接后点「解析并下载」",
		vocalStatus:      "添加音频文件后点「开始分离」",
		compressStatus:   "添加视频文件后点「开始压缩」",
		interpStatus:     "添加视频文件后点「开始补帧」",
		statusBar:        "就绪",
		hoverRow:         -1,
	}
	app.loadSettings()
	if app.defaultPage >= pageConvert && app.defaultPage <= pageInterp {
		app.page = app.defaultPage
	}
	app.logf("就绪。封面会直接嵌进转出的音乐文件。")
	app.parseLogf("就绪。抖音 / X / Instagram 本地解析，不经服务器。")
	app.vocalLogf("就绪。人声分离在本机 AI 模型上完成，不上传文件。")
	app.compressLogf("就绪。视频压缩在本机完成，优先硬件编码。")
	app.interpLogf("就绪。补帧在本机 GPU 完成，不上传。")

	mw := MainWindow{
		AssignTo: &app.mw,
		Icon:     dounaiIconProp(),
		Title:    appName,
		// 关键：walk 的 Create() 末尾默认立刻 Show 窗口，而此时画布还没
		// 首绘（消息循环未启动）、后面还有建输入框/托盘等一串初始化，
		// 用户看到的就是白屏 + 输入框逐个冒出来（v2.2.4 真机闪屏根因）。
		// 先隐藏建窗，全部初始化完再 Show + 同步首绘，首帧即完整界面。
		Visible: false,
		Size:    Size{Width: 1060, Height: 680},
		MinSize: Size{Width: 840, Height: 520},
		// 主窗口恢复 VBox 布局（v2.1.3 已验证可正常启动的结构）。
		// v2.1.4 去掉 Layout 后实机闪退：walk 对无布局容器会在
		// startLayout 里自动补 HBox 并走布局 goroutine，启动路径不可控。
		// 输入框通栏问题改用宿主隔离解决（见下方 Composite 说明）。
		Layout: VBox{MarginsZero: true, SpacingZero: true},
		OnDropFiles: func(paths []string) {
			// 整窗拖放按类型路由：.ncm 进音乐转换，音频进人声分离
			hasNCM, hasAudio, hasVideo := false, false, false
			for _, p := range paths {
				if strings.HasSuffix(strings.ToLower(p), ".ncm") {
					hasNCM = true
				}
				if vocal.IsAudio(p) {
					hasAudio = true
				}
				if compress.IsVideo(p) {
					hasVideo = true
				}
				if info, err := os.Stat(p); err == nil && info.IsDir() {
					hasNCM = true // 文件夹按当前页处理
				}
			}
			switch {
			case app.page == pageVocal && (hasAudio || hasVideo) && !hasNCM && !app.separating:
				app.addVocalPaths(paths)
			case hasVideo && !hasNCM && !hasAudio:
				if app.page == pageInterp {
					if !app.interping {
						app.addInterpPaths(paths)
					}
				} else if !app.compressing {
					app.page = pageCompress
					app.addCompressPaths(paths)
				}
			case hasAudio && !hasNCM:
				if !app.separating {
					app.page = pageVocal
					app.addVocalPaths(paths)
				}
			case hasNCM:
				if !app.converting {
					app.page = pageConvert
					app.addPaths(paths)
				}
			case app.page == pageVocal && !app.separating:
				app.addVocalPaths(paths)
			case app.page == pageCompress && !app.compressing:
				app.addCompressPaths(paths)
			case app.page == pageInterp && !app.interping:
				app.addInterpPaths(paths)
			case !app.converting:
				app.page = pageConvert
				app.addPaths(paths)
			}
			app.invalidate()
		},
		Children: []Widget{
			// 无布局宿主：画布和原生输入框都挂在它下面手动定位。
			// walk 布局引擎遇到 Layout 为 nil 的容器会跳过其整个子树
			// （createLayoutItemForWidget 返回 nil），所以 VBox 只管
			// 宿主本身，绝不会把输入框当布局子项堆到画布下方通栏；
			// 宿主尺寸由 fitCanvas 手动铺满客户区。
			Composite{
				AssignTo: &app.host,
				Children: []Widget{
					// 顶部更新横幅：默认隐藏、零高度不占位；只有发现
					// 新版时才由 fitCanvas 给高度滑入并平滑推内容。
					CustomWidget{
						AssignTo:            &app.updateBanner,
						Visible:             false,
						PaintMode:           PaintBuffered,
						InvalidatesOnResize: true,
						Paint:               app.paintUpdateBanner,
						OnMouseMove:         app.onUpdateBannerMouseMove,
						OnMouseDown:         app.onUpdateBannerMouseDown,
						OnMouseUp:           app.onUpdateBannerMouseUp,
					},
					CustomWidget{
						AssignTo: &app.cw,
						// PaintBuffered：离屏双缓冲 + WM_ERASEBKGND 不擦背景，
						// 消除鼠标移动/滚动时的插黑与全白闪烁。
						// （旧版 DoubleBuffering 只是 WS_EX_COMPOSITED，
						// paintMode 仍是 PaintNormal，每次重绘先白擦一遍。）
						PaintMode:           PaintBuffered,
						InvalidatesOnResize: true,
						Paint:               app.paint,
						OnMouseMove:         app.onMouseMove,
						OnMouseDown:         app.onMouseDown,
						OnMouseUp:           app.onMouseUp,
						OnKeyDown:           app.onKeyDown,
					},
				},
			},
		},
	}
	if err := mw.Create(); err != nil {
		reportCrash(nil, "主窗口创建失败", err)
		return
	}
	// 标题栏深色，与内部黑红 UI 整窗统一（显示前设置）
	applyDarkTitleBar(app.mw.Handle())
	// 主窗口/宿主/画布背景全部设深色：擦除背景时不再闪白。
	app.mw.SetBackground(brush(colBg))
	if app.host != nil {
		app.host.SetBackground(brush(colBg))
		// 宿主不画子控件区域，避免擦背景盖掉原生输入框
		style := win.GetWindowLong(app.host.Handle(), win.GWL_STYLE)
		win.SetWindowLong(app.host.Handle(), win.GWL_STYLE, style|win.WS_CLIPCHILDREN)
	}
	app.cw.SetBackground(brush(colBg))
	if app.updateBanner != nil {
		app.updateBanner.SetBackground(brush(colBg))
		setDarkClassBrush(app.updateBanner.Handle())
		style := win.GetWindowLong(app.updateBanner.Handle(), win.GWL_STYLE)
		win.SetWindowLong(app.updateBanner.Handle(), win.GWL_STYLE, style|win.WS_CLIPSIBLINGS)
	}
	// 窗口类背景画刷也设深色：任何擦除（缩放/恢复/首帧）都擦成
	// 界面底色，绝不闪白。walk 的 SetBackground 只管它自己的
	// WM_ERASEBKGND 处理，类画刷是系统默认擦除路径。
	setDarkClassBrush(app.mw.Handle())
	if app.host != nil {
		setDarkClassBrush(app.host.Handle())
	}
	setDarkClassBrush(app.cw.Handle())
	// 画布裁剪掉兄弟控件（原生输入框）区域：重绘时绝不盖住输入框文字。
	{
		style := win.GetWindowLong(app.cw.Handle(), win.GWL_STYLE)
		win.SetWindowLong(app.cw.Handle(), win.GWL_STYLE, style|win.WS_CLIPSIBLINGS)
	}
	// 原生控件的父容器：优先无布局宿主，宿主异常时退回主窗口
	parent := walk.Container(app.mw)
	if app.host != nil {
		parent = app.host
	}
	// 链接输入框：原生多行文本框，叠在自绘参数栏上，仅解析页可见
	if input, err := walk.NewTextEdit(parent); err == nil {
		app.input = input
		input.SetFont(boldVariant(fontBody))
		styleDarkEdit(input)
		input.SetVisible(false)
		// 粘贴/打字后在状态栏回显字数，用户能确认粘贴成功（只重绘状态栏）。
		input.TextChanged().Attach(func() {
			if app.page != pageParse {
				return
			}
			n := len([]rune(strings.TrimSpace(input.Text())))
			if n == 0 {
				app.statusBar = "链接输入框为空"
			} else {
				app.statusBar = fmt.Sprintf("链接输入框已有 %d 字", n)
			}
			b := app.cw.Bounds()
			app.invalidateRect(rect(navW, b.Height-statusH, b.Width-navW, statusH))
		})
	}
	// 输出目录输入框：原生单行文本框，可粘贴/打字，两页各一个，按页显示
	makeOutDirEdit := func(page int, initial string) *walk.LineEdit {
		ed, err := walk.NewLineEdit(parent)
		if err != nil {
			return nil
		}
		ed.SetFont(boldVariant(fontBody))
		styleDarkEdit(ed)
		ed.SetCueBanner("粘贴或输入目录路径")
		ed.SetText(initial)
		ed.SetVisible(false)
		ed.EditingFinished().Attach(func() { app.commitOutDirEdit(page) })
		return ed
	}
	// 原生控件常态隐藏（画布假框），只在点击/Tab 编辑时出现；
	// Tab 顺序由 editFields 界面顺序决定，与创建顺序无关。
	app.outDirEdit = makeOutDirEdit(pageConvert, app.outDir)
	app.parseOutDirEdit = makeOutDirEdit(pageParse, app.parseOutDir)
	makeDimEdit := func(cue string, isWidth bool) *walk.LineEdit {
		ed, err := walk.NewLineEdit(parent)
		if err != nil {
			return nil
		}
		ed.SetFont(boldVariant(fontBody))
		styleDarkEdit(ed)
		ed.SetCueBanner(cue)
		ed.SetVisible(false)
		ed.EditingFinished().Attach(func() { app.onCompressDimEdited(isWidth) })
		return ed
	}
	app.compressWEdit = makeDimEdit("宽", true)
	app.compressHEdit = makeDimEdit("高", false)
	app.compressOutDirEdit = makeOutDirEdit(pageCompress, app.compressOutDir)
	app.interpOutDirEdit = makeOutDirEdit(pageInterp, app.interpOutDir)
	if ed, err := walk.NewLineEdit(parent); err == nil {
		app.interpFPSEdit = ed
		ed.SetFont(boldVariant(fontBody))
		styleDarkEdit(ed)
		ed.SetCueBanner("60")
		ed.SetText(strconv.Itoa(app.interpCustomFPS))
		ed.SetVisible(false)
		ed.EditingFinished().Attach(func() {
			if v, err := strconv.Atoi(strings.TrimSpace(ed.Text())); err == nil && v >= 1 && v <= 240 {
				app.interpCustomFPS = v
				app.saveSettings()
			}
			app.invalidate()
		})
	}
	app.vocalOutDirEdit = makeOutDirEdit(pageVocal, app.vocalOutDir)
	if ed, err := walk.NewLineEdit(parent); err == nil {
		app.vocalPresetNameEdit = ed
		ed.SetFont(boldVariant(fontBody))
		styleDarkEdit(ed)
		ed.SetCueBanner("预设名，如：我的常用")
		ed.SetText(app.vocalPresetName)
		ed.SetVisible(false)
		ed.EditingFinished().Attach(func() {
			// 回车即保存预设（名字非空时）；回车后失焦那次不重复存
			if app.suppressPresetSave {
				app.suppressPresetSave = false
				return
			}
			if strings.TrimSpace(ed.Text()) != "" {
				app.saveVocalPreset()
				app.invalidate()
			}
		})
	}
	app.cacheDirEdit = makeOutDirEdit(pageSettings, app.cacheDir)
	// 输入框事件统一绑定：失焦立即隐藏回画布假框、回车提交并
	// 结束编辑、Tab/Escape 子类化轮转（隐藏控件对话框管理器
	// 会跳过，顺序靠 editFields）。滚轮转发统一滚动系统，
	// 编辑中滚动时原生框固定在框内跟框走。
	for _, reg := range []struct {
		id string
		ed *walk.LineEdit
	}{
		{"convertOutDir", app.outDirEdit},
		{"parseOutDir", app.parseOutDirEdit},
		{"vocalOutDir", app.vocalOutDirEdit},
		{"vocalPresetName", app.vocalPresetNameEdit},
		{"compressW", app.compressWEdit},
		{"compressH", app.compressHEdit},
		{"compressOutDir", app.compressOutDirEdit},
		{"interpFPS", app.interpFPSEdit},
		{"interpOutDir", app.interpOutDirEdit},
		{"settingsCache", app.cacheDirEdit},
	} {
		if reg.ed == nil {
			continue
		}
		id, ed := reg.id, reg.ed
		ed.FocusedChanged().Attach(func() { app.onEditFocusChanged(id) })
		ed.KeyDown().Attach(func(key walk.Key) { app.onEditKeyDown(id, key, false) })
		installEditKeyHooks(ed.Handle(), editKeyHooks{
			onTab:    func(shift bool) { app.tabEditField(id, shift) },
			onEscape: func() { app.endEditField(id) },
		})
		ed.MouseWheel().Attach(func(x, y int, button walk.MouseButton) {
			app.onMouseWheel(x, y, walk.MouseWheelEventDelta(button))
		})
	}
	if app.input != nil {
		app.input.FocusedChanged().Attach(func() { app.onEditFocusChanged("parseLink") })
		app.input.KeyDown().Attach(func(key walk.Key) { app.onEditKeyDown("parseLink", key, true) })
		installEditKeyHooks(app.input.Handle(), editKeyHooks{
			onTab:    func(shift bool) { app.tabEditField("parseLink", shift) },
			onEscape: func() { app.endEditField("parseLink") },
		})
		// 多行框滚轮保持原生框内滚动，不转发页面
	}
	// 宿主与画布手动铺满客户区，缩放时重算并同步原生控件位置
	fitCanvas := func() {
		if app.fitting {
			return // SetBounds 触发的连锁 SizeChanged 不重入
		}
		app.fitting = true
		defer func() {
			app.fitting = false
			if r := recover(); r != nil {
				reportCrash(app.mw, "fitCanvas panic", r)
			}
		}()
		cb := app.mw.ClientBounds()
		if cb.Width <= 0 || cb.Height <= 0 {
			return
		}
		full := rect(0, 0, cb.Width, cb.Height)
		// 尺寸没变就不 SetBounds：MoveWindow(repaint=true) 会引发连锁重绘闪烁。
		if app.host != nil && app.host.Bounds() != full {
			app.host.SetBounds(full)
		}
		// 更新横幅占顶部一条，主画布整体下移并等高压缩：
		// 内容区平滑让位、不被横幅遮挡，关闭后平滑恢复。
		off := app.updateBannerOffsetPx()
		if off > cb.Height-400 {
			off = cb.Height - 400
		}
		if off < 0 {
			off = 0
		}
		bannerRect := rect(0, 0, cb.Width, off)
		if app.updateBanner != nil {
			if app.updateBanner.Bounds() != bannerRect {
				app.updateBanner.SetBounds(bannerRect)
			}
			// 无新版 off=0：横幅隐藏且零占位，内容顶到窗口顶边，
			// 不预留黑边；有新版才显示并平滑推内容。
			app.updateBanner.SetVisible(off > 0)
			if off > 0 {
				win.InvalidateRect(app.updateBanner.Handle(), nil, false)
			}
		}
		canvasRect := rect(0, off, cb.Width, cb.Height-off)
		if app.cw.Bounds() != canvasRect {
			app.cw.SetBounds(canvasRect)
		}
		l := app.computeLayout(cb.Width, cb.Height-off)
		app.syncEditFields(l)
		app.invalidate()
	}
	app.fitCanvas = fitCanvas
	app.mw.SizeChanged().Attach(fitCanvas)
	fitCanvas()
	app.refreshVocalModels()
	app.startProgressTicker()
	app.cw.MouseWheel().Attach(func(x, y int, button walk.MouseButton) {
		// x,y 是屏幕坐标（WM_MOUSEWHEEL），统一入口内转客户区再分发
		app.onMouseWheel(x, y, walk.MouseWheelEventDelta(button))
	})
	app.setupTray()
	// 单实例唤起监听：再启动一份时由次实例置位事件，这里恢复窗口
	startSingleInstanceWatcher(app)
	app.mw.Closing().Attach(func(canceled *bool, reason walk.CloseReason) {
		if app.closeToTray && !app.forceQuit && app.trayIcon != nil {
			*canceled = true // 只隐藏到托盘，后台任务继续
			app.hideToTray()
			return
		}
		// 真正退出：清理子进程（分离/压缩/补帧引擎）
		if app.vocalCancel != nil {
			app.vocalCancel()
		}
		if app.compressCancel != nil {
			app.compressCancel()
		}
		if app.interpCancel != nil {
			app.interpCancel()
		}
		if app.trayIcon != nil {
			_ = app.trayIcon.SetVisible(false)
			_ = app.trayIcon.Dispose()
			app.trayIcon = nil
		}
	})
	// 窗口图标显式设置：walk 不会自动用 exe 资源图标做标题栏/任务栏
	// 图标，不 SetIcon 就是系统默认通用图标。用内嵌豆奶小人图生成
	// 大小图标（WM_SETICON），任务栏随之正确；exe 文件图标仍由
	// rsrc.syso 资源提供（资源管理器里显示）。
	if icon := dounaiIcon(); icon != nil {
		_ = app.mw.SetIcon(icon)
	}
	// 预加载 Logo 位图与粗体变体，首帧绘制不做解码/建字体。
	_ = logoBmp()
	for _, f := range []*walk.Font{fontLogo, fontNav, fontSection, fontBody,
		fontHint, fontDesc, fontRowSub, fontEmpty, fontIcon, fontLog,
		fontTitle, fontStage} {
		_ = boldVariant(f)
	}
	// 全部初始化完成才显示，并同步完成首帧绘制（画布+原生控件一起），
	// 不给白屏/逐帧冒出的机会。
	markSingleInstanceReady(app.mw.Handle())
	app.mw.Show()
	win.RedrawWindow(app.mw.Handle(), nil, 0,
		win.RDW_INVALIDATE|win.RDW_ALLCHILDREN|win.RDW_UPDATENOW|win.RDW_NOERASE)
	app.cw.SetFocus()
	if app.autoCheckUpdate {
		// 启动自动检查：延后几秒不抢首帧，有新版顶部横幅提示，失败不打扰。
		go func() {
			time.Sleep(3 * time.Second)
			app.checkForUpdate(false)
		}()
	}
	app.mw.Run()
}
