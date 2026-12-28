package main

// 检查更新：每次启动自动检查（设置可关）+ 设置窗手动检查。
// 发现新版在窗口顶部滑入黑红横幅（学 ALH Pro 顶部横幅结构，
// 不抄代码/文案）：新版本号（当前版本）+ 更新/bug 修复摘要，
// 右侧「立即更新」打开下载链接，最右叉号关闭（本次启动不再弹；
// 手动检查可再显示）。横幅占位时主画布整体平滑下移让位，
// 关闭后平滑恢复，不遮挡任何按钮。
// 更新清单优先 Gitee 国内直连（不开 VPN 也能更新），
// Cloudflare Worker 兜底（代码见 update-worker/），
// 形如 {"version":"v2.2.6","notes":"...","download_url":"https://...","sha256":"..."}。
// 网络失败：自动检查不打扰；手动检查明说失败。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lxn/walk"
	"github.com/lxn/win"

	"ncmconverter/fastdl"
)

// 更新清单源：Gitee 仓库 raw 直连优先（国内不开 VPN 可达），
// Cloudflare Worker 兜底。清单 download_url 同样指向 Gitee 小包。
const (
	updateManifestGiteeURL      = "https://gitee.com/Noneks217/dounai-toolkit-update/raw/master/update.json"
	updateManifestCloudflareURL = "https://dounai-toolkit-update.ea7heimao.workers.dev/"
)

// updateManifestSources 按优先级排列的清单源（Gitee 在前）。
var updateManifestSources = []string{updateManifestGiteeURL, updateManifestCloudflareURL}

type updateManifest struct {
	Version     string `json:"version"`
	Notes       string `json:"notes"`
	DownloadURL string `json:"download_url"`
	// DownloadParts Gitee 分片小包（单文件上传受限，1MB/片）；
	// 非空时逐片下载拼接，SHA256 校验整包。
	DownloadParts []string `json:"download_parts,omitempty"`
	SHA256        string   `json:"sha256"`
}

// parseVersion 解析 v2.2.4 / 2.2.4.1 形式的版本号为数字段；解析不了返回 nil。
func parseVersion(v string) []int {
	v = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(v), "v"))
	if v == "" {
		return nil
	}
	parts := strings.Split(v, ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		// 段尾可能带 -beta 之类后缀，只取前导数字
		n := 0
		for n < len(p) && p[n] >= '0' && p[n] <= '9' {
			n++
		}
		if n == 0 {
			return nil
		}
		num, err := strconv.Atoi(p[:n])
		if err != nil {
			return nil
		}
		out = append(out, num)
	}
	return out
}

// compareVersion 比较两版本号：a>b 返回 1，a<b 返回 -1，相等 0；
// 任一解析不了返回 0（不误报更新）。
func compareVersion(a, b string) int {
	pa, pb := parseVersion(a), parseVersion(b)
	if pa == nil || pb == nil {
		return 0
	}
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			if x > y {
				return 1
			}
			return -1
		}
	}
	return 0
}

// updateFetchTimeout 单次请求超时：workers.dev 国内直连慢，
// 旧版 8 秒真机超时，放宽到 15 秒。
const updateFetchTimeout = 15 * time.Second

// updateHTTPClient proxy 非 nil 走该代理；proxy 为 nil 且
// direct=true 时强制直连（Gitee 国内源不依赖代理）；
// direct=false 时尊重环境变量代理。
func updateHTTPClient(proxy *url.URL) *http.Client {
	return updateHTTPClientMode(proxy, false)
}

func updateHTTPClientMode(proxy *url.URL, direct bool) *http.Client {
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment, // 先尊重 HTTP_PROXY/HTTPS_PROXY
		DialContext: (&net.Dialer{
			Timeout: 6 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   6 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
	}
	if proxy != nil {
		tr.Proxy = http.ProxyURL(proxy)
	} else if direct {
		tr.Proxy = nil // 强制直连，不走任何代理
	}
	return &http.Client{Timeout: updateFetchTimeout, Transport: tr}
}

func fetchUpdateManifestOnce(client *http.Client) (*updateManifest, error) {
	return fetchUpdateManifestFrom(client, updateManifestSources[0])
}

func fetchUpdateManifestFrom(client *http.Client, manifestURL string) (*updateManifest, error) {
	req, err := http.NewRequest(http.MethodGet, manifestURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", appName+"/"+appVersion)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("更新服务器返回 %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return nil, err
	}
	var m updateManifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("更新清单解析失败：%w", err)
	}
	if parseVersion(m.Version) == nil {
		return nil, fmt.Errorf("更新清单版本号无效：%q", m.Version)
	}
	return &m, nil
}

// detectUpdateProxy 并行验证候选代理（环境变量→Windows 系统代理→
// Clash 7897 等常见端口）能否 CONNECT 到更新服务器，返回第一个可用。
func detectUpdateProxy() string {
	candidates := fastdl.ProxyCandidates()
	if len(candidates) == 0 {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	type result struct {
		idx int
		ok  bool
	}
	results := make(chan result, len(candidates))
	for i, c := range candidates {
		go func(i int, c string) {
			results <- result{i, fastdl.VerifyProxyHost(ctx, c,
				"dounai-toolkit-update.ea7heimao.workers.dev") == nil}
		}(i, c)
	}
	ok := make([]bool, len(candidates))
	for range candidates {
		r := <-results
		ok[r.idx] = r.ok
	}
	for i, c := range candidates {
		if ok[i] {
			return c
		}
	}
	return ""
}

// fetchUpdateManifest 优先 Gitee 国内直连（强制直连、不依赖
// VPN/代理），失败换 Cloudflare 清单，再失败走本地代理重试
// 两个源。全部失败才报错，错误提示说人话。
func fetchUpdateManifest() (*updateManifest, error) {
	var lastErr error
	// 1) Gitee 直连（国内可达，不开 VPN）
	if m, err := fetchUpdateManifestFrom(updateHTTPClientMode(nil, true),
		updateManifestGiteeURL); err == nil {
		return m, nil
	} else {
		lastErr = err
	}
	// 2) Cloudflare 兜底（环境变量代理自动生效）
	if m, err := fetchUpdateManifestFrom(updateHTTPClient(nil),
		updateManifestCloudflareURL); err == nil {
		return m, nil
	} else {
		lastErr = err
	}
	// 3) 本地代理重试两个源
	if proxy := detectUpdateProxy(); proxy != "" {
		if u, perr := url.Parse("http://" + proxy); perr == nil {
			for _, src := range updateManifestSources {
				if m, err := fetchUpdateManifestFrom(updateHTTPClient(u), src); err == nil {
					return m, nil
				} else {
					lastErr = err
				}
			}
			return nil, fmt.Errorf("更新服务器连不上：Gitee 直连和 Cloudflare 都没成功，走本地代理（%s）也没成功。"+
				"请确认网络正常后重试。\n（技术细节：%v）", proxy, lastErr)
		}
	}
	return nil, fmt.Errorf("更新服务器连不上（已试 Gitee 国内直连与 Cloudflare，均未成功）。"+
		"请确认网络正常后重试。\n（技术细节：%v）", lastErr)
}

// 设置窗「检查更新」按钮左侧的绿色状态字文案。
const updateStatusLatest = "当前已是最新版本"

func updateStatusForManifest(m *updateManifest) string {
	if m != nil && compareVersion(m.Version, appVersion) > 0 {
		return "检测到新版本 " + m.Version
	}
	return updateStatusLatest
}

// setUpdateStatus 更新设置窗绿色状态字并重绘设置窗与主画布。
func (a *App) setUpdateStatus(s string) {
	a.update.status = s
	if a.settingsDlg != nil {
		a.settingsDlg.invalidate()
	}
	a.invalidate()
}

// checkForUpdate 后台检查更新。manual=true 为用户手动点：失败弹窗
// 明说，无新版在设置窗按钮左侧显示绿色「当前已是最新版本」
// （不再弹窗），有新版显示顶部横幅+绿色「检测到新版本 vX」
// （即使本次启动刚关过也再显示）；manual=false 为启动自动检查：
// 只有有新版才滑入横幅，其余不打扰，且本次启动已关闭过的
// 同一版本不再弹；结果同样记到绿色状态字，进设置窗即可见。
func (a *App) checkForUpdate(manual bool) {
	if a.update.checking {
		return // 已在检查中，防重复点击叠弹窗/叠状态
	}
	a.update.checking = true
	a.setUpdateStatus("") // 检查中先清旧结果，不显示过期状态
	go func() {
		m, err := fetchUpdateManifest()
		a.mw.Synchronize(func() {
			a.update.checking = false
			if err != nil {
				a.setUpdateStatus("")
				if manual {
					showDarkMsgBox(a.settingsOwner(), "检查更新失败",
						err.Error(),
						walk.MsgBoxIconWarning)
				}
				return
			}
			a.setUpdateStatus(updateStatusForManifest(m))
			if compareVersion(m.Version, appVersion) > 0 {
				a.showUpdateBanner(m, manual)
				if manual && a.settingsDlg != nil {
					// 设置窗内手动检查：直接给「立即下载」按钮，
					// 下载百分比显示在设置窗按钮与顶部横幅上。
					msg := fmt.Sprintf("发现新版本 %s（当前 %s）。\n\n%s",
						m.Version, appVersion, m.Notes)
					if showDarkChoice(a.settingsOwner(), "检查更新", msg,
						"立即下载", "稍后") {
						a.startUpdateDownload(m)
					}
				}
				return
			}
			// 无新版：绿色状态字已显示「当前已是最新版本」，不再弹窗。
		})
	}()
}

// ---------- 顶部更新横幅 ----------

const (
	updateBannerH      = 54 // 横幅占位总高（主画布下移量）
	updateBannerAnimMs = 320
)

// updateBannerState 横幅状态：offset 为当前占位高（浮点，动画逐帧
// 推进），target 为目标占位高；dismissedVersion 为本次启动已关闭
// 的版本，自动检查不再弹同一版本。
type updateBannerState struct {
	manifest         *updateManifest
	offset           float64
	target           float64
	animFrom         float64
	animStart        time.Time
	dismissedVersion string
	status           string // 设置窗检查更新按钮左侧绿色状态字
	checking         bool   // 检查进行中，防重复触发
	hover            string
	pressed          string
}

// updateBannerOffsetPx 当前横幅占位高（整数像素，fitCanvas 用）。
func (a *App) updateBannerOffsetPx() int {
	return int(a.update.offset + 0.5)
}

// hostRect 把主画布坐标换成宿主坐标（原生输入框定位用）：
// 横幅出现时主画布下移，输入框跟着一起下移，不被横幅遮挡。
func (a *App) hostRect(r walk.Rectangle) walk.Rectangle {
	r.Y += a.updateBannerOffsetPx()
	return r
}

func (a *App) updateBannerAnimating() bool {
	return a.update.offset != a.update.target
}

// showUpdateBanner 显示/刷新横幅并平滑滑入。manual=false 且本次
// 启动已关闭同一版本时不弹。
// updateBannerSuppressed 关闭后本次启动自动检查不再弹同一版本；
// 手动检查不受抑制。
func (a *App) updateBannerSuppressed(m *updateManifest, manual bool) bool {
	return !manual && m != nil && a.update.dismissedVersion == m.Version
}

func (a *App) showUpdateBanner(m *updateManifest, manual bool) {
	if m == nil {
		return
	}
	a.setUpdateStatus(updateStatusForManifest(m))
	if a.updateBannerSuppressed(m, manual) {
		return
	}
	a.update.manifest = m
	if manual {
		a.update.dismissedVersion = ""
	}
	a.startUpdateBannerAnim(updateBannerH)
}

// dismissUpdateBanner 关闭横幅：记住版本（本次启动自动检查不再弹），
// 平滑滑出、内容区恢复。
func (a *App) dismissUpdateBanner() {
	if a.update.manifest != nil {
		a.update.dismissedVersion = a.update.manifest.Version
	}
	a.update.hover, a.update.pressed = "", ""
	a.startUpdateBannerAnim(0)
}

func (a *App) startUpdateBannerAnim(target float64) {
	if a.update.target == target && a.update.offset == target {
		if a.fitCanvas != nil {
			a.fitCanvas()
		}
		return
	}
	a.update.animFrom = a.update.offset
	a.update.target = target
	a.update.animStart = time.Now()
	if a.fitCanvas != nil {
		a.fitCanvas()
	}
}

// updateBannerOffsetAt 给定动画进度算占位高：smootherStep 平滑
// 滑入/滑出，起步收尾速度都趋近 0，不一抽一抽。
func updateBannerOffsetAt(from, target, t float64) float64 {
	return from + (target-from)*smootherStep(t)
}

// stepUpdateBanner 60 帧时钟每拍推进横幅动画并让主画布跟随下移/恢复。
func (a *App) stepUpdateBanner() {
	if !a.updateBannerAnimating() {
		return
	}
	t := float64(time.Since(a.update.animStart)) / float64(updateBannerAnimMs*time.Millisecond)
	if t >= 1 {
		a.update.offset = a.update.target
	} else {
		a.update.offset = updateBannerOffsetAt(a.update.animFrom, a.update.target, t)
	}
	if a.fitCanvas != nil {
		a.fitCanvas()
	}
	if a.updateBanner != nil {
		win.InvalidateRect(a.updateBanner.Handle(), nil, false)
	}
}

// updateBannerText 横幅文案：新版本号（当前版本）+ 更新/bug 修复摘要。
func updateBannerText(m *updateManifest) string {
	if m == nil {
		return ""
	}
	notes := strings.Join(strings.Fields(m.Notes), " ")
	if notes == "" {
		notes = "建议更新以获得新功能与问题修复，更新不会丢失已有设置。"
	}
	return fmt.Sprintf("发现新版本 %s（当前 %s）— %s", m.Version, appVersion, notes)
}

// updateBannerGeom 横幅内几何：文字区、「立即更新」按钮、最右叉号。
// 叉号在最右侧，立即更新紧挨其左，文字区不与按钮重叠。
func updateBannerGeom(w, h int) (text, updateBtn, closeBtn walk.Rectangle) {
	bar := rect(8, 7, w-16, h-14)
	if bar.Width < 0 {
		bar.Width = 0
	}
	if bar.Height < 0 {
		bar.Height = 0
	}
	closeBtn = rect(bar.X+bar.Width-40, bar.Y+6, 32, bar.Height-12)
	updateBtn = rect(closeBtn.X-92, bar.Y+6, 84, bar.Height-12)
	text = rect(bar.X+44, bar.Y, updateBtn.X-bar.X-56, bar.Height)
	if text.Width < 0 {
		text.Width = 0
	}
	return text, updateBtn, closeBtn
}

func (a *App) paintUpdateBanner(c *walk.Canvas, _ walk.Rectangle) error {
	if a.updateBanner == nil {
		return nil
	}
	b := a.updateBanner.Bounds()
	w, h := b.Width, b.Height
	fillRect(c, colBg, rect(0, 0, w, h))
	if h <= 8 || a.update.manifest == nil {
		return nil
	}
	bar := rect(8, 7, w-16, h-14)
	// 黑红横幅：深红底 + 亮红描边，圆润抗锯齿
	roundRect(c, colAccentTint, colAccent, bar, 7)
	aaStrokeRoundRect(c, blendCol(colAccent, colAccentTint, 0.55),
		rect(bar.X+1, bar.Y+1, bar.Width-2, bar.Height-2), 6, 1)
	// 左侧小图标：红圆 + 白色上箭头（细线抗锯齿）
	cx, cy := float32(bar.X+22), float32(bar.Y+bar.Height/2)
	aaEllipse(c, colAccent, colAccent, rect(bar.X+11, bar.Y+bar.Height/2-11, 22, 22))
	aaLines(c, colWhite, 1.8, []aaPoint{{cx, cy + 5}, {cx, cy - 5}})
	aaLines(c, colWhite, 1.8, []aaPoint{{cx - 4, cy - 1}, {cx, cy - 5}, {cx + 4, cy - 1}})

	textRect, updateBtn, closeBtn := updateBannerGeom(w, h)
	drawText(c, updateBannerText(a.update.manifest), fontBody, colText, textRect, fmtLeft)

	// 「立即更新」按钮（叉号左边）
	fill, border := colAccent, colAccent
	if a.update.pressed == "update" {
		fill, border = colAccentPress, colAccentPress
	} else if a.update.hover == "update" {
		fill, border = colAccentHover, colAccentHover
	}
	roundRect(c, fill, border, updateBtn, 6)
	drawText(c, a.updateDownloadLabel("立即更新"), fontBody, colWhite, updateBtn, fmtCenter)

	// 最右叉号关闭
	if a.update.hover == "close" || a.update.pressed == "close" {
		roundRect(c, colBtnHover, colBtnHover, closeBtn, 6)
	}
	ccx := float32(closeBtn.X + closeBtn.Width/2)
	ccy := float32(closeBtn.Y + closeBtn.Height/2)
	aaLines(c, colSub, 1.7, []aaPoint{{ccx - 5, ccy - 5}, {ccx + 5, ccy + 5}})
	aaLines(c, colSub, 1.7, []aaPoint{{ccx + 5, ccy - 5}, {ccx - 5, ccy + 5}})
	return nil
}

func (a *App) updateBannerHit(x, y int) string {
	if a.updateBanner == nil || a.update.manifest == nil {
		return ""
	}
	b := a.updateBanner.Bounds()
	_, updateBtn, closeBtn := updateBannerGeom(b.Width, b.Height)
	in := func(r walk.Rectangle) bool {
		return x >= r.X && x < r.X+r.Width && y >= r.Y && y < r.Y+r.Height
	}
	if in(closeBtn) {
		return "close"
	}
	if in(updateBtn) {
		return "update"
	}
	return ""
}

func (a *App) invalidateUpdateBanner() {
	if a.updateBanner != nil {
		win.InvalidateRect(a.updateBanner.Handle(), nil, false)
	}
}

func (a *App) onUpdateBannerMouseMove(x, y int, _ walk.MouseButton) {
	if id := a.updateBannerHit(x, y); id != a.update.hover {
		a.update.hover = id
		a.invalidateUpdateBanner()
	}
}

func (a *App) onUpdateBannerMouseDown(x, y int, button walk.MouseButton) {
	if button&walk.LeftButton == 0 {
		return
	}
	a.update.pressed = a.updateBannerHit(x, y)
	a.invalidateUpdateBanner()
}

func (a *App) onUpdateBannerMouseUp(x, y int, button walk.MouseButton) {
	pressed := a.update.pressed
	a.update.pressed = ""
	a.invalidateUpdateBanner()
	if button&walk.LeftButton == 0 || pressed == "" || pressed != a.updateBannerHit(x, y) {
		return
	}
	switch pressed {
	case "close":
		a.dismissUpdateBanner()
	case "update":
		// 软件内直接下载（百分比显示在按钮上），无法直下才退回浏览器
		a.startUpdateDownload(a.update.manifest)
	}
}
