//go:build !windows

package compress

import "os/exec"

// hideWindow 非 Windows 平台无控制台窗口问题，空操作（便于 Linux 侧测试）。
func hideWindow(cmd *exec.Cmd) {}
