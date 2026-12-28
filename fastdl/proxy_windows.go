//go:build windows

package fastdl

import (
	"strings"

	"golang.org/x/sys/windows/registry"
)

// systemProxyServers 读 Windows 系统代理（Internet Settings）：
// ProxyEnable=1 时 ProxyServer 形如 "127.0.0.1:7897" 或
// "http=127.0.0.1:7897;https=127.0.0.1:7897"。
func systemProxyServers() []string {
	k, err := registry.OpenKey(registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Internet Settings`,
		registry.QUERY_VALUE)
	if err != nil {
		return nil
	}
	defer k.Close()
	enable, _, err := k.GetIntegerValue("ProxyEnable")
	if err != nil || enable == 0 {
		return nil
	}
	server, _, err := k.GetStringValue("ProxyServer")
	if err != nil || server == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(server, ";") {
		part = strings.TrimSpace(part)
		if i := strings.Index(part, "="); i >= 0 {
			part = strings.TrimSpace(part[i+1:])
		}
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}
