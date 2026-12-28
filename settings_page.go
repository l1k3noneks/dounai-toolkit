package main

// 设置项定义与动作：参考 ALH Pro 设置结构（只学结构，不抄代码素材），
// 取与本软件相关的子集，在居中设置弹窗（settings_dialog.go）中呈现。
// 黑红 UI 统一，改动即时保存到 settings.json。

import (
	"archive/zip"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/lxn/walk"
	"golang.org/x/sys/windows/registry"
)

// settingRow 一行设置：section 非空为分区标题；否则 label + 右侧按钮。
type settingRow struct {
	section string
	label   string
	hint    string
	status  string // 按钮左侧绿色状态字（如检查更新结果），空则不占位
	btnID   string
	btnText string
}

func (a *App) settingRows() []settingRow {
	pageNames := []string{"音乐转换", "视频解析", "人声分离", "视频压缩", "视频补帧"}
	pageName := pageNames[0]
	if a.defaultPage >= 0 && a.defaultPage < len(pageNames) {
		pageName = pageNames[a.defaultPage]
	}
	deviceNames := []string{"自动优先 GPU", "强制 GPU (DirectML)", "CPU"}
	deviceName := deviceNames[0]
	if a.deviceMode >= 0 && a.deviceMode < len(deviceNames) {
		deviceName = deviceNames[a.deviceMode]
	}
	threadsText := "自动"
	if a.engineThreads > 0 {
		threadsText = fmt.Sprintf("%d 线程", a.engineThreads)
	}
	cooldownText := "关"
	if a.cooldownWorkMin > 0 {
		cooldownText = fmt.Sprintf("连续 %d 分钟", a.cooldownWorkMin)
	}
	onOff := func(b bool) string {
		if b {
			return "开"
		}
		return "关"
	}
	return []settingRow{
		{section: "启动与界面"},
		{label: "默认打开界面", hint: "下次启动时打开", btnID: "setDefaultPage", btnText: pageName},
		{label: "处理完成后从列表移除", hint: "只移出队列，不删文件", btnID: "setRemoveDone", btnText: onOff(a.removeDone)},
		{label: "关闭主面板", hint: "点右上角 × 时：最小化到托盘后台继续，或直接退出", btnID: "setClosePanel", btnText: closePanelText(a.closeToTray)},
		{section: "计算设备"},
		{label: "计算设备", hint: deviceHint(a), btnID: "setDevice", btnText: deviceName},
		{label: "检测到的显卡", hint: a.gpuText(), btnID: "setRecheckGPU", btnText: "重新检查显卡"},
		{section: "硬件保护"},
		{label: "系统流畅优先", hint: "降低处理进程优先级，不抢前台", btnID: "setSmooth", btnText: onOff(a.smoothPriority)},
		{label: "引擎线程量", hint: "CPU 推理线程数", btnID: "setThreads", btnText: threadsText},
		{label: "长时间处理自动休息降温", hint: "连续处理达设定时长后暂停", btnID: "setCooldownWork", btnText: cooldownText},
		{label: "休息时长", hint: "降温暂停分钟数", btnID: "setCooldownRest", btnText: fmt.Sprintf("%d 分钟", a.cooldownRestMin)},
		{section: "临时缓存"},
		{label: "临时缓存目录", hint: "分离中间文件存放处，可粘贴或打字输入", btnID: "browseCache", btnText: "浏览…"},
		{section: "软件更新"},
		{label: "启动时检查更新", hint: "有新版顶部横幅提示，检查失败不打扰", btnID: "setUpdateCheck", btnText: onOff(a.autoCheckUpdate)},
		{label: "检查更新", hint: "当前版本 " + appVersion, status: a.update.status, btnID: "checkUpdateNow", btnText: a.updateDownloadLabel("检查更新")},
		{section: "日志与排查"},
		{label: "日志目录", hint: "运行日志 dounai-toolkit.log 在程序目录，可直接发给作者排查", btnID: "openLogDir", btnText: "打开日志目录"},
		{label: "诊断包", hint: "打包日志、版本与设备信息到桌面", btnID: "exportDiag", btnText: "导出诊断包"},
	}
}

// deviceHint 计算设备行提示：说明当前模式实际会用什么。
func deviceHint(a *App) string {
	switch a.deviceMode {
	case 2:
		return "已选 CPU：分离与压缩都只用 CPU"
	case 1:
		return "已选强制 GPU (DirectML)，不可用时报错/回退并在日志说明"
	default:
		if len(a.gpuNames) > 0 {
			return "自动优先 GPU：已检测到 " + a.gpuNames[0] + "，不可用自动回退 CPU"
		}
		return "自动优先 GPU (DirectML)，不可用自动回退 CPU"
	}
}

func (a *App) gpuText() string {
	if a.gpuNames == nil {
		return "点右侧按钮检测"
	}
	if len(a.gpuNames) == 0 {
		return "未检测到显卡（将使用 CPU）"
	}
	return strings.Join(a.gpuNames, " / ")
}

const (
	setRowH     = 32
	setSectionH = 22
	// 缓存行：标签+提示+输入框三层，行高单独给足。旧版行高只有 40，
	// 输入框与标签同 y 重叠，标签文字从框左边露出成像素污染。
	setCacheRowH  = 74
	setCacheEditY = 36 // 输入框相对行顶的偏移（标签 18 + 提示 14 + 间距）
)

const (
	setBtnW      = 220 // 设置行右侧按钮宽
	setStatusW   = 176 // 按钮左侧绿色状态字预留宽（够「检测到新版本 v2.2.29」）
	setStatusGap = 16  // 状态字与按钮、与左侧标签/提示之间的间隔
	setLabelMinW = 96  // 状态字占位后左侧标签/提示的最小宽
)

// settingStatusRect 按钮左侧绿色状态字矩形：右边缘与按钮左边缘
// 恒留 setStatusGap，窄宽时先收状态字宽、保左侧标签最小宽，
// 绝不与按钮或标签/提示重叠。status 为空返回零宽矩形不占位。
func settingStatusRect(x, cw, y int, row settingRow) walk.Rectangle {
	if row.status == "" {
		return walk.Rectangle{}
	}
	w := setStatusW
	if maxW := cw - setBtnW - setStatusGap*2 - setLabelMinW; w > maxW {
		w = maxW
	}
	if w < 0 {
		w = 0
	}
	return rect(x+cw-setBtnW-setStatusGap-w, y+2, w, 28)
}

// settingLabelW 设置行左侧标签/提示可用宽：有状态字时扣掉
// 状态字预留区与间隔，文字在剩余区内绘制/换行，不压状态字。
func settingLabelW(cw int, row settingRow) int {
	w := cw - setBtnW - setStatusGap
	if row.status != "" {
		w -= settingStatusRect(0, cw, 0, row).Width + setStatusGap
	}
	if w < 0 {
		w = 0
	}
	return w
}

// settingRowH 设置行高：描述文字按可用宽换行，行高随之增高、
// 后续行下推绑定（窗口收拢时描述下行显示不截断）。
func settingRowH(row settingRow, cw int) int {
	if row.section != "" {
		return setSectionH
	}
	if row.btnID == "browseCache" {
		return 17 + descTextH(row.hint, cw) + 4 + 30 + 8
	}
	h := 17 + descTextH(row.hint, settingLabelW(cw, row)) + 2
	if h < setRowH {
		h = setRowH
	}
	return h
}

// settingsContentH 设置页内容总高（标题+全部行），滚动钳制用。
func (a *App) settingsContentH() int {
	y := 46
	for _, row := range a.settingRows() {
		if row.section != "" {
			y += setSectionH
		} else {
			y += settingRowH(row, 504) // 设置窗内容宽
		}
	}
	return y + 16
}

// layoutSettings 设置页布局：内容区在红线右侧，行按钮右对齐，缓存目录框占一行。
// 内容超高时可滚（统一滚动系统），标题固定；与视口相交的行生成
// 按钮，部分滚出的裁剪+边缘渐变遮住再消失。
func (a *App) layoutSettings(l layout, contentH int) layout {
	x := navW + 28
	w := l.w - x - 28
	maxScroll := a.settingsContentH() - contentH
	if maxScroll < 0 {
		maxScroll = 0
	}
	a.settingsScroll = clampScrollVal(a.settingsScroll, maxScroll)
	y := 46 - a.settingsScroll
	for _, row := range a.settingRows() {
		if row.section != "" {
			y += setSectionH
			continue
		}
		if row.btnID == "browseCache" {
			editY := 17 + descTextH(row.hint, w) + 4
			if y+editY+30 > 40 && y+editY < contentH {
				l.cacheRect = rect(x, y+editY, w-92, 30)
				l.buttons = append(l.buttons, button{row.btnID, rect(x+w-84, y+editY, 84, 30), row.btnText, btnNormal, true, false})
			}
			y += settingRowH(row, w)
			continue
		}
		if y+30 > 40 && y+2 < contentH {
			l.buttons = append(l.buttons, button{row.btnID, rect(x+w-220, y+2, 220, 28), row.btnText, btnNormal, true, false})
		}
		y += settingRowH(row, w)
	}
	l.listRect = rect(x, 0, w, 0) // 设置页无列表
	return l
}

// paintSettings 绘制设置页（分区标题、行标签与提示；按钮由 paint 统一画）。
func (a *App) paintSettings(c *walk.Canvas, l layout, w, contentH int) {
	// 参数栏底色只到红线，设置页内容区用背景色整页
	fillRect(c, colBg, rect(navW, 0, w-navW, contentH))
	x := navW + 28
	cw := w - x - 28
	restore := clipTo(c, rect(navW, 40, w-navW, contentH-40))
	a.withScrollFrac(c, "settings", a.settingsScroll, func() {
		a.paintSettingsRows(c, x, cw)
	})
	restore()
	// 标题固定在顶部，盖住滚上来的行
	fillRect(c, colBg, rect(navW, 0, w-navW, 40))
	drawText(c, "设置", fontLogo, colText, rect(x, 12, 200, 26), fmtLeft)
}

func (a *App) paintSettingsRows(c *walk.Canvas, x, cw int) {
	y := 46 - a.settingsScroll
	for _, row := range a.settingRows() {
		if row.section != "" {
			drawText(c, row.section, fontSection, colAccent, rect(x, y+2, cw, 16), fmtLeft)
			fillRect(c, colDivider, rect(x, y+setSectionH-3, cw, 1))
			y += setSectionH
			continue
		}
		labelW := settingLabelW(cw, row)
		if row.btnID == "browseCache" {
			labelW = cw
			a.drawTextMarquee(c, "set:"+row.btnID+":label", row.label, fontBody,
				colText, colBg, rect(x, y, labelW, 18), false)
			drawDesc(c, row.hint, fontDesc, colHint, rect(x, y+17, labelW, descTextH(row.hint, labelW)))
			y += settingRowH(row, cw)
			continue
		}
		a.drawTextMarquee(c, "set:"+row.btnID+":label", row.label, fontBody,
			colText, colBg, rect(x, y+1, labelW, 16), false)
		drawDesc(c, row.hint, fontDesc, colHint, rect(x, y+17, labelW, descTextH(row.hint, labelW)))
		if sr := settingStatusRect(x, cw, y, row); sr.Width > 0 {
			drawText(c, row.status, fontBody, colSuccess, sr, fmtCenter)
		}
		y += settingRowH(row, cw)
	}
}

func (a *App) doSettingsAction(id string) bool {
	switch id {
	case "setDefaultPage", "setRemoveDone", "setClosePanel", "setDevice", "setSmooth",
		"setThreads", "setCooldownWork", "setCooldownRest", "setUpdateCheck":
		// 选择型设置统一走自绘下拉（doAction 拦截），这里不轮换。
		return true
	case "checkUpdateNow":
		a.checkForUpdate(true)
		return true
	case "setRecheckGPU":
		a.gpuNames = detectGPUs()
		a.statusBar = "显卡检测：" + a.gpuText()
	case "browseCache":
		dlg := new(walk.FileDialog)
		dlg.Title = "选择临时缓存目录"
		if ok, _ := dlg.ShowBrowseFolder(a.mw); ok {
			a.cacheDir = dlg.FilePath
			if a.cacheDirEdit != nil {
				a.cacheDirEdit.SetText(a.cacheDir)
			}
			if a.settingsDlg != nil && a.settingsDlg.cacheEdit != nil {
				a.settingsDlg.cacheEdit.SetText(a.cacheDir)
			}
		}
	case "openLogDir":
		exec.Command("explorer", exeDir()).Start()
		return true
	case "exportDiag":
		path, err := a.exportDiagnostics()
		if err != nil {
			showDarkMsgBox(a.settingsOwner(), "导出诊断包失败", err.Error(), walk.MsgBoxIconError)
		} else {
			a.statusBar = "诊断包已导出到桌面：" + filepath.Base(path)
			showDarkMsgBox(a.settingsOwner(), "诊断包已导出",
				"已保存到桌面：\n"+path+"\n\n把这个 zip 发给作者即可排查问题。",
				walk.MsgBoxIconInformation)
		}
		return true
	default:
		return false
	}
	a.saveSettings()
	return true
}

// detectGPUs 从注册表枚举显示适配器名称（DriverDesc）。
func detectGPUs() []string {
	var names []string
	root, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`SYSTEM\CurrentControlSet\Control\Video`, registry.READ)
	if err != nil {
		return names
	}
	defer root.Close()
	subs, err := root.ReadSubKeyNames(-1)
	if err != nil {
		return names
	}
	seen := map[string]bool{}
	for _, sub := range subs {
		for _, idx := range []string{"0000", "0001", "0002", "0003"} {
			k, err := registry.OpenKey(registry.LOCAL_MACHINE,
				`SYSTEM\CurrentControlSet\Control\Video\`+sub+`\`+idx, registry.QUERY_VALUE)
			if err != nil {
				continue
			}
			desc, _, err := k.GetStringValue("DriverDesc")
			k.Close()
			if err != nil || desc == "" || seen[desc] {
				continue
			}
			if strings.Contains(desc, "Microsoft Basic") || strings.Contains(desc, "Remote Display") {
				continue
			}
			seen[desc] = true
			names = append(names, desc)
		}
	}
	return names
}

// exportDiagnostics 打包诊断 zip 到桌面：版本、设备、设置、日志、引擎清单。
func (a *App) exportDiagnostics() (string, error) {
	if a.gpuNames == nil {
		a.gpuNames = detectGPUs()
	}
	ep, missing := locateEngines()
	var b strings.Builder
	fmt.Fprintf(&b, "豆奶Toolkit %s 诊断信息\n生成时间：%s\n", appVersion, time.Now().Format("2006-01-02 15:04:05"))
	fmt.Fprintf(&b, "系统：%s/%s，CPU 线程数 %d\n", runtime.GOOS, runtime.GOARCH, runtime.NumCPU())
	fmt.Fprintf(&b, "显卡：%s\n", a.gpuText())
	fmt.Fprintf(&b, "计算设备设置：%d（0自动GPU 1强制GPU 2CPU），引擎线程 %d，流畅优先 %v\n",
		a.deviceMode, a.engineThreads, a.smoothPriority)
	fmt.Fprintf(&b, "程序目录：%s\n缓存目录：%s\n", exeDir(), a.cacheDir)
	for _, f := range []string{ep.python, ep.script, ep.ffmpeg, ep.ffprobe, ep.model} {
		if info, err := os.Stat(f); err == nil {
			fmt.Fprintf(&b, "引擎文件 OK：%s（%.1f MB）\n", f, float64(info.Size())/1048576)
		} else {
			fmt.Fprintf(&b, "引擎文件缺失：%s\n", f)
		}
	}
	if len(missing) > 0 {
		fmt.Fprintf(&b, "缺失清单：%s\n", strings.Join(missing, "；"))
	}
	out := filepath.Join(desktopDir(),
		"豆奶Toolkit诊断包-"+time.Now().Format("20060102-150405")+".zip")
	zf, err := os.Create(out)
	if err != nil {
		return "", err
	}
	defer zf.Close()
	zw := zip.NewWriter(zf)
	defer zw.Close()
	add := func(name string, data []byte) {
		w, err := zw.Create(name)
		if err == nil {
			w.Write(data)
		}
	}
	add("诊断信息.txt", []byte(b.String()))
	if data, err := os.ReadFile(settingsPath()); err == nil {
		add("settings.json", data)
	}
	if data, err := os.ReadFile(crashLogPath()); err == nil {
		add("dounai-toolkit-crash.log", data)
	}
	// 各页界面日志全带上。
	sections := []struct {
		name  string
		lines []string
	}{
		{"音乐转换", a.logLines}, {"视频解析", a.parseLogLines},
		{"人声分离", a.vocalLogLines}, {"视频压缩", a.compressLogLines},
		{"视频补帧", a.interpLogLines},
	}
	var lb strings.Builder
	for _, sec := range sections {
		fmt.Fprintf(&lb, "===== %s =====\n%s\n\n", sec.name, strings.Join(sec.lines, "\n"))
	}
	add("运行日志.txt", []byte(lb.String()))
	if data, err := os.ReadFile(runLogPath()); err == nil {
		add("dounai-toolkit.log", data)
	}
	return out, nil
}
