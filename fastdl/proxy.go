package fastdl

// 本地代理探测（原 share/tunnel.go 的逻辑搬到这里共用）：
// 环境变量 → Windows 系统代理 → Clash 等常见端口，候选必须用
// HTTP CONNECT 真连到目标 host 才算可用，避免把别的本地服务
// 当代理。检查更新（update.go）与隧道（share）仍走同一套。

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"time"
)

// commonProxyPorts 常见本地代理端口（Clash 7897/7890、v2rayN 10809、
// sing-box/通用 1080、Nekoray 2080 等）。
var commonProxyPorts = []int{7897, 7890, 10809, 1080, 2080, 10808, 8888, 20171, 33210, 6152}

// ProxyCandidates 收集候选代理：环境变量 → 系统代理（Windows 注册表，
// 见 proxy_windows.go）→ 常见本地端口。返回 host:port 列表（去重保序）。
func ProxyCandidates() []string {
	seen := map[string]bool{}
	var out []string
	add := func(hostport string) {
		hostport = strings.TrimSpace(hostport)
		if hostport == "" || seen[hostport] {
			return
		}
		if _, _, err := net.SplitHostPort(hostport); err != nil {
			return
		}
		seen[hostport] = true
		out = append(out, hostport)
	}
	for _, key := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		if v := os.Getenv(key); v != "" {
			if u, err := url.Parse(v); err == nil && u.Host != "" {
				add(u.Host)
			} else {
				add(v)
			}
		}
	}
	for _, p := range systemProxyServers() {
		add(p)
	}
	for _, port := range commonProxyPorts {
		add(fmt.Sprintf("127.0.0.1:%d", port))
	}
	return out
}

// VerifyProxyHost 用 HTTP CONNECT 验证代理真能连到 targetHost:443。
func VerifyProxyHost(ctx context.Context, hostport, targetHost string) error {
	d := net.Dialer{Timeout: 2 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", hostport)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	req := "CONNECT " + targetHost + ":443 HTTP/1.1\r\nHost: " + targetHost + ":443\r\n\r\n"
	if _, err := io.WriteString(conn, req); err != nil {
		return err
	}
	br := bufio.NewReader(conn)
	status, err := br.ReadString('\n')
	if err != nil {
		return err
	}
	if !strings.Contains(status, " 200") {
		return fmt.Errorf("CONNECT 被拒：%s", strings.TrimSpace(status))
	}
	return nil
}

// DetectProxy 并行验证全部候选，返回能 CONNECT 到 targetHost 的
// 代理（host:port），没有返回 ""。优先高优先级候选，但只给它
// 300ms 宽限：环境变量/系统代理已失效时不能让它堵住后面能用的
// Clash 端口几秒钟（组件下载开下前白等、甚至错过代理车道）。
func DetectProxy(ctx context.Context, targetHost string) string {
	candidates := ProxyCandidates()
	if len(candidates) == 0 || targetHost == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 3500*time.Millisecond)
	defer cancel()
	type result struct {
		idx int
		ok  bool
	}
	results := make(chan result, len(candidates))
	for i, c := range candidates {
		go func(i int, c string) {
			results <- result{i, VerifyProxyHost(ctx, c, targetHost) == nil}
		}(i, c)
	}
	resolved := make([]bool, len(candidates))
	ok := make([]bool, len(candidates))
	start := time.Now()
	remaining := len(candidates)
	for remaining > 0 {
		var grace <-chan time.Time
		// 已有可用候选但更高优先级还没出结果：最多再等 300ms。
		for i := range candidates {
			if ok[i] {
				grace = time.After(300 * time.Millisecond)
				break
			}
		}
		select {
		case r := <-results:
			remaining--
			resolved[r.idx] = true
			ok[r.idx] = r.ok
			for i, c := range candidates {
				if !resolved[i] {
					break
				}
				if ok[i] {
					return c
				}
			}
			if time.Since(start) > 300*time.Millisecond {
				for i, c := range candidates {
					if ok[i] {
						return c
					}
				}
			}
		case <-grace:
			for i, c := range candidates {
				if ok[i] {
					return c
				}
			}
		}
	}
	return ""
}
