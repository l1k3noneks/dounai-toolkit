// Package parser 本地解析抖音 / X / Instagram 公开作品链接。
//
// 逻辑移植自用户已上线验证的 TypeScript 版 Video Parser
// （video-parser-fork/backend/src/parsers/），保留主策略与关键回退，
// 不接任何自建服务器，全部在本机直接请求各平台公开接口。
package parser

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Platform 平台标识。
type Platform string

const (
	PlatformDouyin    Platform = "douyin"
	PlatformX         Platform = "x"
	PlatformInstagram Platform = "instagram"
)

// DisplayName 平台中文名。
func (p Platform) DisplayName() string {
	switch p {
	case PlatformDouyin:
		return "抖音"
	case PlatformX:
		return "X"
	case PlatformInstagram:
		return "Instagram"
	}
	return string(p)
}

// ImageAsset 图集中的一张图；LivePhotoURL 非空表示这是实况照片的配对视频。
// Kind 为 "video" 时表示混合轮播里的视频项（URL 本身是 mp4）。
type ImageAsset struct {
	URL           string
	LivePhotoURL  string
	WatermarkFree bool
	Kind          string // "" 或 "image" 为图片，"video" 为视频

	uri          string // 抖音内部身份标识，仅合并去重用
	declaredLive bool   // 上游声明了实况视频（用于完整性判断）
}

// Result 一次解析的结果。MediaType 为 "video" 时用 VideoURL；
// 为 "image" 时用 Images（单图、图集、实况、混合轮播都走这里）。
type Result struct {
	Platform     Platform
	MediaType    string // "video" | "image"
	ID           string
	SourceURL    string
	Title        string
	Author       string
	Cover        string
	DurationMs   int64
	VideoURL     string
	Alternatives []string // 同一画质流的备用地址
	Images       []ImageAsset
	MusicURL     string
	MusicTitle   string
}

// Referer 下载该平台媒体时建议带的 Referer。
func (r *Result) Referer() string {
	switch r.Platform {
	case PlatformDouyin:
		return "https://www.douyin.com/"
	case PlatformX:
		return "https://x.com/"
	case PlatformInstagram:
		return "https://www.instagram.com/"
	}
	return ""
}

const mobileUA = "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1"

var urlPattern = regexp.MustCompile(`(?i)https?://[^\s<>"']+`)

const trailingPunctuation = "，。；！？、）】》」』),.;!?"

// ExtractURLs 从整段分享文案里提取全部链接（去重、保序），
// 尾部中文标点会被剥掉。与 TS 版 extractUrl 的清洗规则一致，
// 只是这里支持多行批量提取多条。
func ExtractURLs(input string) []string {
	matches := urlPattern.FindAllString(input, -1)
	seen := map[string]bool{}
	var out []string
	for _, m := range matches {
		cleaned := strings.TrimRight(m, trailingPunctuation)
		if cleaned == "" || seen[cleaned] {
			continue
		}
		if _, err := url.Parse(cleaned); err != nil {
			continue
		}
		seen[cleaned] = true
		out = append(out, cleaned)
	}
	return out
}

// DetectPlatform 只看链接形态判断平台，不发请求。识别不了返回 ""。
func DetectPlatform(raw string) Platform {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if extractXStatusID(u) != "" {
		return PlatformX
	}
	if isRecognizedInstagramURL(u) {
		return PlatformInstagram
	}
	if isHostInSuffixes(u.Hostname(), douyinHostSuffixes) {
		return PlatformDouyin
	}
	return ""
}

// Parse 解析一条链接。raw 可以是纯链接（分享文案请先用 ExtractURLs 提取）。
func Parse(ctx context.Context, raw string) (*Result, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return nil, errors.New("链接格式不正确")
	}
	if u.Scheme == "http" {
		u.Scheme = "https"
	}
	if u.Scheme != "https" {
		return nil, errors.New("仅支持 HTTPS 链接")
	}
	switch {
	case extractXStatusID(u) != "":
		return parseX(ctx, u)
	case isRecognizedInstagramURL(u):
		return parseInstagram(ctx, u)
	case isHostInSuffixes(u.Hostname(), douyinHostSuffixes):
		return parseDouyin(ctx, u)
	default:
		return nil, errors.New("目前支持抖音、X 与 Instagram 公开作品，请粘贴分享链接")
	}
}

func isHostInSuffixes(hostname string, suffixes []string) bool {
	host := strings.ToLower(hostname)
	for _, s := range suffixes {
		if host == s || strings.HasSuffix(host, "."+s) {
			return true
		}
	}
	return false
}

// isSafeHTTPURL 校验绝对 http(s) URL：有主机名、无凭据、无空白控制字符。
func isSafeHTTPURL(value string, httpsOnly bool) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r <= 0x20 || r == 0x7f {
			return false
		}
	}
	u, err := url.Parse(value)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return false
	}
	if httpsOnly {
		return u.Scheme == "https"
	}
	return u.Scheme == "https" || u.Scheme == "http"
}

// httpClient 不自动跟随重定向，跳转由各解析器手动控制（要校验域名）。
var httpClient = &http.Client{
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func newRequest(ctx context.Context, rawURL string, headers map[string]string, timeout time.Duration) (*http.Request, context.CancelFunc, error) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req, cancel, nil
}

// fetchManual 手动跟随重定向（最多 6 跳），每一跳都校验域名在允许后缀内。
// 返回最终响应（调用方负责关闭 Body）与最终 URL。
func fetchManual(ctx context.Context, initial string, headers map[string]string, allowedSuffixes []string, timeout time.Duration) (*http.Response, string, error) {
	current := initial
	for hop := 0; hop <= 6; hop++ {
		u, err := url.Parse(current)
		if err != nil {
			return nil, "", fmt.Errorf("上游地址格式无效")
		}
		if u.Scheme == "http" {
			u.Scheme = "https"
			current = u.String()
		}
		if u.Scheme != "https" || u.User != nil || !isHostInSuffixes(u.Hostname(), allowedSuffixes) {
			return nil, "", fmt.Errorf("上游重定向地址不在允许的域名中")
		}
		req, cancel, err := newRequest(ctx, current, headers, timeout)
		if err != nil {
			return nil, "", err
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			cancel()
			return nil, "", err
		}
		// 注意：cancel 必须在 Body 读完后调用，这里把 cancel 挂到 Body 上。
		resp.Body = &cancelBody{ReadCloser: resp.Body, cancel: cancel}
		if !isRedirectStatus(resp.StatusCode) {
			return resp, current, nil
		}
		location := resp.Header.Get("Location")
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if location == "" {
			return nil, "", fmt.Errorf("上游重定向缺少目标地址")
		}
		next, err := u.Parse(location)
		if err != nil {
			return nil, "", fmt.Errorf("上游重定向地址格式无效")
		}
		current = next.String()
	}
	return nil, "", fmt.Errorf("上游重定向次数过多")
}

type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

func isRedirectStatus(code int) bool {
	switch code {
	case 301, 302, 303, 307, 308:
		return true
	}
	return false
}

const maxUpstreamBody = 8 << 20 // 8 MiB，与 TS 版上游正文上限同量级

func readBodyText(resp *http.Response) (string, error) {
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxUpstreamBody+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxUpstreamBody {
		return "", fmt.Errorf("上游响应过大")
	}
	return string(data), nil
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}
