//go:build !windows

package fastdl

// systemProxyServers 非 Windows 无系统代理注册表，返回空
// （环境变量与常见端口探测在 proxy.go 里照常进行）。
func systemProxyServers() []string { return nil }
