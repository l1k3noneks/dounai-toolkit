//go:build windows

package main

// 单实例：已启动再启动不新开窗口，自动把已有窗口搬到最上层
// （托盘隐藏/最小化都恢复显示并置前）。
//
// 做法：命名 Mutex 判重（Local\ 按登录会话隔离，不同用户/RDP
// 会话互不影响）+ 命名自动重置事件通知首实例自己恢复窗口
// （走 restoreFromTray，walk 状态一致）+ FindWindow 按标题直达
// 兜底（首实例忙/卡住没处理事件时，次实例直接 ShowWindow 置前）。
//
// 更新自动替换重启兼容：替换脚本（update_download.go）等旧进程
// PID 消失后才 start 新版，此时 Mutex 已随旧进程释放，新版直接
// 成为首实例。若新版抢先启动而旧窗口已销毁（关机清理中），次
// 实例不立刻退出，而是等 Mutex 释放后接管成为首实例（见
// acquireSingleInstance 的等待接管循环），不会被误杀。
// .ncm 拖放转换参数模式在 main 入口更早就已 return，不进这里。

import (
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

const (
	// 唯一名带版本后缀：将来若改协议可换名，避免新旧版互相误判。
	singleInstanceMutexName = `Local\DounaiToolkit.SingleInstance.Mutex.v1`
	singleInstanceEventName = `Local\DounaiToolkit.SingleInstance.ShowWindow.v1`
	// 主窗口就绪标记（SetProp）：区分「首实例还在初始化、窗口
	// 故意隐藏」与「托盘隐藏」。前者次实例只发事件就退出，绝不
	// 直达 ShowWindow 把半成品界面提前露出来（首帧闪屏防护）。
	singleInstanceReadyProp = "DounaiToolkit.SingleInstance.Ready.v1"
)

var (
	// 首实例持有到进程退出，绝不提前关闭：句柄一关 Mutex 就
	// 消失，单实例失效。进程退出时系统自动回收。
	singleInstanceMutex windows.Handle
	singleInstanceEvent windows.Handle
	// 主窗口初始化完成、即将首次 Show 时置 true；此前收到的
	// 唤起事件忽略（窗口马上自己显示）。
	singleInstanceReady atomic.Bool

	user32AllowSetForegroundWindow = syscall.NewLazyDLL("user32.dll").
					NewProc("AllowSetForegroundWindow")
	user32SetProp = syscall.NewLazyDLL("user32.dll").NewProc("SetPropW")
	user32GetProp = syscall.NewLazyDLL("user32.dll").NewProc("GetPropW")
)

// createInstanceMutex 尝试创建单实例 Mutex（不占有所有权，只作
// 存在标记：Go goroutine 可能换 OS 线程，占有者线程退出会让
// Mutex 变 abandoned 被误判释放）。已存在时句柄有效、
// err=ERROR_ALREADY_EXISTS。
func createInstanceMutex() (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(singleInstanceMutexName)
	if err != nil {
		return 0, err
	}
	return windows.CreateMutex(nil, false, name)
}

// adoptFirstInstance 成为首实例：留住 Mutex 句柄并建唤起事件。
// 事件建失败不拦启动（次实例还有 FindWindow 直达兜底）。
func adoptFirstInstance(mutex windows.Handle) {
	singleInstanceMutex = mutex
	if name, err := windows.UTF16PtrFromString(singleInstanceEventName); err == nil {
		if ev, _ := windows.CreateEvent(nil, 0, 0, name); ev != 0 {
			singleInstanceEvent = ev
		}
	}
}

// acquireSingleInstance 入口最早期（GUI 模式）调用。返回 true =
// 本进程是首实例，继续启动；false = 已有实例在运行，已通知它
// 恢复窗口，本进程直接退出。
func acquireSingleInstance() bool {
	mutex, err := createInstanceMutex()
	if mutex != 0 && err == nil {
		adoptFirstInstance(mutex)
		return true
	}
	if mutex != 0 && err == windows.ERROR_ALREADY_EXISTS {
		if hwnd := findMainWindow(); hwnd != 0 {
			notifyExistingInstance(hwnd)
			_ = windows.CloseHandle(mutex)
			appendRunLog("单实例", "检测到已运行实例，已唤起已有窗口，本次启动退出")
			return false
		}
		// Mutex 在但窗口不在：首实例要么还在启动（窗口未建），
		// 要么正在退出/更新重启间隙（窗口已销毁、进程未退完）。
		// 轮询等待：窗口出现就唤起它退出；Mutex 释放就接管成
		// 为首实例（更新脚本先启动新版、旧版还在退出时靠这个
		// 放行，不误杀）。等待期间必须先关掉自己这份 Mutex
		// 句柄，否则对象被我们留住、永远等不到释放。
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			_ = windows.CloseHandle(mutex)
			mutex = 0
			time.Sleep(100 * time.Millisecond)
			if hwnd := findMainWindow(); hwnd != 0 {
				notifyExistingInstance(hwnd)
				appendRunLog("单实例", "检测到已运行实例，已唤起已有窗口，本次启动退出")
				return false
			}
			mutex, err = createInstanceMutex()
			if mutex != 0 && err == nil {
				adoptFirstInstance(mutex)
				appendRunLog("单实例", "旧实例已退出，本进程接管为首实例")
				return true
			}
			if mutex == 0 {
				break // 创建出错（如权限），走下方兜底
			}
		}
		if mutex != 0 {
			_ = windows.CloseHandle(mutex)
		}
		if hwnd := findMainWindow(); hwnd != 0 {
			notifyExistingInstance(hwnd)
			return false
		}
		appendRunLog("单实例", "已有实例但窗口迟迟未出现，本次启动退出")
		return false
	}
	// Mutex 创建失败：多半是已有实例以更高权限运行（提权版占
	// 着名字，非提权版 CreateMutex 拿不到句柄）。找得到窗口就
	// 按重复实例处理；找不到才放行，绝不因单实例机制本身让
	// 软件打不开。
	if err == windows.ERROR_ACCESS_DENIED {
		if hwnd := findMainWindow(); hwnd != 0 {
			notifyExistingInstance(hwnd)
			appendRunLog("单实例", "检测到已运行实例（权限不同），已唤起已有窗口，本次启动退出")
			return false
		}
	}
	appendRunLog("单实例", "单实例检测失败，放行启动")
	return true
}

// findMainWindow 按标题找已有主窗口（托盘隐藏/最小化时窗口仍
// 存在，FindWindow 照样找得到）。标题与 main 里 MainWindow 的
// Title 同为 appName，且有 Mutex 佐证确有本软件实例在运行。
func findMainWindow() win.HWND {
	title, err := syscall.UTF16PtrFromString(appName)
	if err != nil {
		return 0
	}
	return win.FindWindow(nil, title)
}

// signalShowEvent 置位唤起事件，通知首实例恢复窗口。首实例刚
// 建 Mutex 还没建事件的极短窗口期里 OpenEvent 会失败，重试几
// 次；最终失败也无妨，还有直达兜底。
func signalShowEvent() bool {
	name, err := windows.UTF16PtrFromString(singleInstanceEventName)
	if err != nil {
		return false
	}
	for i := 0; i < 10; i++ {
		if ev, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, name); err == nil {
			_ = windows.SetEvent(ev)
			_ = windows.CloseHandle(ev)
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// mainWindowReady 首实例主窗口是否已初始化完成（SetProp 标记）。
func mainWindowReady(hwnd win.HWND) bool {
	prop, err := syscall.UTF16PtrFromString(singleInstanceReadyProp)
	if err != nil {
		return true // 查不了就按就绪处理，走直达兜底
	}
	r, _, _ := user32GetProp.Call(uintptr(hwnd), uintptr(unsafe.Pointer(prop)))
	return r != 0
}

// notifyExistingInstance 通知首实例把窗口搬到最上层：先授权它
// 置前（AllowSetForegroundWindow，绕开 Windows 前台限制）并置
// 位唤起事件让它自己恢复；短等后若仍未可见/未到前台（首实
// 例忙或卡住），次实例直接 ShowWindow+置前兜底。
func notifyExistingInstance(hwnd win.HWND) {
	var pid uint32
	win.GetWindowThreadProcessId(hwnd, &pid)
	if pid != 0 {
		// 本进程由用户双击启动、带前台权限，转授给首实例，
		// 它 SetForegroundWindow 才不会被系统降级成任务栏闪烁。
		user32AllowSetForegroundWindow.Call(uintptr(pid))
	}
	signalShowEvent()
	if !mainWindowReady(hwnd) {
		// 首实例还在初始化、窗口故意隐藏：它马上自己 Show，
		// 直达 ShowWindow 只会提前露出半成品界面。
		return
	}
	deadline := time.Now().Add(600 * time.Millisecond)
	for time.Now().Before(deadline) {
		if win.IsWindowVisible(hwnd) && !win.IsIconic(hwnd) &&
			win.GetForegroundWindow() == hwnd {
			return // 首实例已自己恢复并置前
		}
		time.Sleep(50 * time.Millisecond)
	}
	bringWindowToFront(hwnd)
}

// bringWindowToFront 把窗口恢复显示并搬到最上层：最小化才
// SW_RESTORE（最大化时 SW_RESTORE 会把窗口缩回普通大小，故
// 非最小化一律 SW_SHOW，托盘隐藏/最大化都原样显示）。
func bringWindowToFront(hwnd win.HWND) {
	if hwnd == 0 {
		return
	}
	if win.IsIconic(hwnd) {
		win.ShowWindow(hwnd, win.SW_RESTORE)
	} else {
		win.ShowWindow(hwnd, win.SW_SHOW)
	}
	win.BringWindowToTop(hwnd)
	win.SetForegroundWindow(hwnd)
	if win.GetForegroundWindow() != hwnd {
		// 前台限制挡下时用置顶切换强行抬到最上层再取消置顶，
		// 不留常驻置顶。
		const flags = win.SWP_NOMOVE | win.SWP_NOSIZE | win.SWP_SHOWWINDOW
		win.SetWindowPos(hwnd, win.HWND_TOPMOST, 0, 0, 0, 0, flags)
		win.SetWindowPos(hwnd, win.HWND_NOTOPMOST, 0, 0, 0, 0, flags)
		win.SetForegroundWindow(hwnd)
	}
}

// markSingleInstanceReady 主窗口初始化完成、首次 Show 前调用：
// 置就绪标记，此后次实例的唤起才真正恢复窗口。
func markSingleInstanceReady(hwnd win.HWND) {
	singleInstanceReady.Store(true)
	if hwnd != 0 {
		if prop, err := syscall.UTF16PtrFromString(singleInstanceReadyProp); err == nil {
			user32SetProp.Call(uintptr(hwnd), uintptr(unsafe.Pointer(prop)), 1)
		}
	}
}

// startSingleInstanceWatcher 首实例监听唤起事件：次实例启动时
// 在 UI 线程恢复窗口（托盘隐藏/最小化都走 restoreFromTray）。
// 主窗口创建后、Run 前调用；事件先于监听被置位也不会丢（自
// 动重置事件保持置位直到被等待消费）。
func startSingleInstanceWatcher(app *App) {
	if singleInstanceEvent == 0 || app == nil {
		return
	}
	go func() {
		for {
			ev, err := windows.WaitForSingleObject(singleInstanceEvent, windows.INFINITE)
			if err != nil || ev != windows.WAIT_OBJECT_0 {
				return
			}
			if !singleInstanceReady.Load() || app.mw == nil {
				continue // 还在初始化，窗口马上自己显示
			}
			app.mw.Synchronize(func() {
				if !app.forceQuit {
					app.restoreFromTray()
				}
			})
		}
	}()
}
