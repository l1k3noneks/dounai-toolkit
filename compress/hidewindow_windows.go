package compress

import (
	"os/exec"
	"syscall"
)

// hideWindow 隐藏 ffmpeg 子进程控制台窗口（与页面层 engineCmd 一致）。
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
}
