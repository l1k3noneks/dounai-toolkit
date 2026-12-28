package parser

// 抖音解析：移植 TS 版四条策略——web-detail（主）、mobile-feed、
// mobile-ssr、page-meta（og 标签兜底）。TS 版是 600ms 交错并发 + 图集
// 合并；这里简化为前三条并发、首个视频结果胜出、图集等齐后合并取最全，
// 三条全失败才走 page-meta。接口、请求头、候选 URL 与 TS 版保持一致。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

var douyinHostSuffixes = []string{"douyin.com", "iesdouyin.com"}
var douyinParserHostSuffixes = []string{"douyin.com", "iesdouyin.com", "amemv.com", "snssdk.com"}

var douyinIDPatterns = []*regexp.Regexp{
	regexp.MustCompile(`/share/(?:video|note|slides)/(\d{1,64})(?:/|\.html|$)`),
	regexp.MustCompile(`/(?:video|note|slides)/(\d{1,64})(?:/|\.html|$)`),
	regexp.MustCompile(`/aweme/detail/(\d{1,64})(?:/|\.html|$)`),
}

// extractDouyinVideoID 从 URL 路径或查询参数里取作品 ID（同 TS 版 douyin-id.ts）。
func extractDouyinVideoID(u *url.URL) string {
	for _, p := range douyinIDPatterns {
		if m := p.FindStringSubmatch(u.Path); m != nil {
			return m[1]
		}
	}
	q := u.Query()
	for _, name := range []string{"modal_id", "aweme_id", "video_id"} {
		for _, v := range q[name] {
			if isAllDigits(v) && len(v) <= 64 {
				return v
			}
		}
	}
	return ""
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// resolveDouyinURL 展开短链拿到带作品 ID 的 URL（同 TS 版 resolveSupportedUrl 抖音分支）。
func resolveDouyinURL(ctx context.Context, input *url.URL) (*url.URL, error) {
	current := input
	for hop := 0; hop < 10; hop++ {
		if !isHostInSuffixes(current.Hostname(), douyinHostSuffixes) {
			return nil, errors.New("目前支持抖音、X 与 Instagram 公开作品，请粘贴分享链接")
		}
		if extractDouyinVideoID(current) != "" {
			return current, nil
		}
		req, cancel, err := newRequest(ctx, current.String(), map[string]string{
			"User-Agent":      mobileUA,
			"Accept":          "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
			"Accept-Language": "zh-CN,zh;q=0.9",
		}, 8*time.Second)
		if err != nil {
			return nil, err
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			cancel()
			return nil, errors.New("展开分享链接失败，请稍后重试")
		}
		resp.Body = &cancelBody{ReadCloser: resp.Body, cancel: cancel}
		if !isRedirectStatus(resp.StatusCode) {
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				body, _ := readBodyText(resp)
				if id := currentPageVideoID(body); id != "" {
					return url.Parse("https://www.iesdouyin.com/share/video/" + id)
				}
			} else {
				resp.Body.Close()
			}
			return current, nil
		}
		location := resp.Header.Get("Location")
		resp.Body.Close()
		if location == "" {
			return current, nil
		}
		next, err := current.Parse(location)
		if err != nil {
			return nil, errors.New("展开分享链接失败，请稍后重试")
		}
		if next.Scheme == "http" {
			next.Scheme = "https"
		}
		current = next
	}
	return nil, errors.New("分享链接重定向次数过多")
}

type douyinOutcome struct {
	result         *Result
	imagesComplete bool
	err            error
}

func parseDouyin(ctx context.Context, input *url.URL) (*Result, error) {
	resolved, err := resolveDouyinURL(ctx, input)
	if err != nil {
		return nil, err
	}
	videoID := extractDouyinVideoID(resolved)
	if videoID == "" {
		return nil, errors.New("没有从链接中识别到抖音视频 ID")
	}

	strategies := []func(context.Context) douyinOutcome{
		func(c context.Context) douyinOutcome { return douyinWebDetail(c, videoID, resolved) },
		func(c context.Context) douyinOutcome { return douyinMobileFeed(c, videoID, resolved) },
		func(c context.Context) douyinOutcome { return douyinMobileSSR(c, videoID, resolved) },
	}
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ch := make(chan douyinOutcome, len(strategies))
	for _, s := range strategies {
		go func(fn func(context.Context) douyinOutcome) { ch <- fn(sctx) }(s)
	}

	var best *Result
	bestComplete := false
	var failures []string
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	remaining := len(strategies)
loop:
	for remaining > 0 {
		select {
		case out := <-ch:
			remaining--
			if out.err != nil || out.result == nil {
				if out.err != nil {
					failures = append(failures, out.err.Error())
				}
				continue
			}
			r := out.result
			if r.MediaType == "video" {
				return r, nil
			}
			// 图集：完整且全无水印直接胜出；否则先留着，等其他策略补全合并。
			if out.imagesComplete && allWatermarkFree(r.Images) {
				return r, nil
			}
			if best == nil {
				best, bestComplete = r, out.imagesComplete
			} else {
				best.Images = mergeImageAssets(best.Images, r.Images)
				if out.imagesComplete && len(r.Images) >= len(best.Images) {
					bestComplete = true
				}
				if best.Title == "" || best.Title == "抖音图文" {
					best.Title = r.Title
				}
				if best.Author == "" {
					best.Author = r.Author
				}
			}
			_ = bestComplete
		case <-deadline.C:
			break loop
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if best != nil && len(best.Images) > 0 {
		return best, nil
	}
	// page-meta 兜底：只认 og 标签里的视频地址。
	if r, err := douyinPageMeta(ctx, resolved, videoID); err == nil {
		return r, nil
	} else {
		failures = append(failures, err.Error())
	}
	return nil, fmt.Errorf("抖音解析失败：%s", strings.Join(failures, " | "))
}

func allWatermarkFree(images []ImageAsset) bool {
	if len(images) == 0 {
		return false
	}
	for _, im := range images {
		if im.URL == "" || !im.WatermarkFree {
			return false
		}
		if im.declaredLive && im.LivePhotoURL == "" {
			return false
		}
	}
	return true
}

func webDetailHeaders() map[string]string {
	return map[string]string{
		"Accept":          "application/json, text/plain, */*",
		"Accept-Language": "zh-CN,zh;q=0.9,en;q=0.8",
		"User-Agent":      "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36",
		"Origin":          "https://open.douyin.com",
		"Referer":         "https://open.douyin.com/",
	}
}

func pageHeaders() map[string]string {
	return map[string]string{
		"User-Agent":      mobileUA,
		"Accept":          "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
		"Accept-Language": "zh-CN,zh;q=0.9",
		"Referer":         "https://www.douyin.com/",
	}
}

// douyinWebDetail 主策略：www.douyin.com aweme detail 接口，最多 3 次尝试。
func douyinWebDetail(ctx context.Context, videoID string, source *url.URL) douyinOutcome {
	endpoint := "https://www.douyin.com/aweme/v1/web/aweme/detail/?aweme_id=" +
		url.QueryEscape(videoID) + "&aid=6383"
	lastErr := "Web Detail 未返回有效作品数据"
	for attempt := 0; attempt < 3; attempt++ {
		if ctx.Err() != nil {
			return douyinOutcome{err: ctx.Err()}
		}
		resp, _, err := fetchManual(ctx, endpoint, webDetailHeaders(), douyinHostSuffixes, 8*time.Second)
		if err != nil {
			lastErr = err.Error()
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			resp.Body.Close()
			lastErr = fmt.Sprintf("HTTP %d", resp.StatusCode)
			continue
		}
		text, err := readBodyText(resp)
		if err != nil || strings.TrimSpace(text) == "" {
			lastErr = "接口返回空响应"
			continue
		}
		data, err := decodeJSON(text)
		if err != nil {
			lastErr = err.Error()
			continue
		}
		item := findMediaItem(data, videoID)
		if item == nil {
			lastErr = "响应中没有目标作品数据"
			continue
		}
		result, complete, err := mapItemToResult(item, source, videoID)
		if err != nil {
			lastErr = err.Error()
			continue
		}
		return douyinOutcome{result: result, imagesComplete: complete}
	}
	return douyinOutcome{err: fmt.Errorf("Web Detail 解析失败：%s", lastErr)}
}

// douyinMobileFeed 移动端 feed 接口，四个节点依次尝试。
func douyinMobileFeed(ctx context.Context, videoID string, source *url.URL) douyinOutcome {
	endpoints := []string{
		"https://api5-normal-c-hl.amemv.com/aweme/v1/feed/?aweme_id=" + url.QueryEscape(videoID) + "&aid=6383",
		"https://api5-normal-c-hl.amemv.com/aweme/v1/feed/?aweme_id=" + url.QueryEscape(videoID) + "&aid=1128",
		"https://aweme.snssdk.com/aweme/v1/feed/?aweme_id=" + url.QueryEscape(videoID) + "&aid=6383",
		"https://aweme.snssdk.com/aweme/v1/feed/?aweme_id=" + url.QueryEscape(videoID) + "&aid=1128",
	}
	for _, endpoint := range endpoints {
		if ctx.Err() != nil {
			return douyinOutcome{err: ctx.Err()}
		}
		resp, _, err := fetchManual(ctx, endpoint, map[string]string{
			"User-Agent": mobileUA,
			"Accept":     "application/json, text/plain, */*",
		}, douyinParserHostSuffixes, 8*time.Second)
		if err != nil {
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			resp.Body.Close()
			continue
		}
		text, err := readBodyText(resp)
		if err != nil || strings.TrimSpace(text) == "" {
			continue
		}
		data, err := decodeJSON(text)
		if err != nil {
			continue
		}
		item := findMediaItem(data, videoID)
		if item == nil {
			continue
		}
		result, complete, err := mapItemToResult(item, source, videoID)
		if err != nil {
			continue
		}
		return douyinOutcome{result: result, imagesComplete: complete}
	}
	return douyinOutcome{err: errors.New("移动端视频详情接口未返回有效数据")}
}

// douyinMobileSSR 移动分享页 SSR：页面内嵌 _ROUTER_DATA 里找作品。
func douyinMobileSSR(ctx context.Context, videoID string, source *url.URL) douyinOutcome {
	candidates := []string{
		source.String(),
		"https://www.iesdouyin.com/share/video/" + videoID + "/",
		"https://www.iesdouyin.com/share/video/" + videoID + "/?app=aweme",
		"https://www.iesdouyin.com/share/video/" + videoID + "/?from_ssr=1",
		"https://www.iesdouyin.com/share/note/" + videoID + "/",
		"https://www.iesdouyin.com/share/slides/" + videoID + "/",
		"https://m.douyin.com/share/note/" + videoID,
	}
	lastErr := "未知原因"
	for _, candidate := range candidates {
		if ctx.Err() != nil {
			return douyinOutcome{err: ctx.Err()}
		}
		resp, _, err := fetchManual(ctx, candidate, pageHeaders(), douyinHostSuffixes, 10*time.Second)
		if err != nil {
			lastErr = err.Error()
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			resp.Body.Close()
			lastErr = fmt.Sprintf("HTTP %d", resp.StatusCode)
			continue
		}
		body, err := readBodyText(resp)
		if err != nil {
			lastErr = err.Error()
			continue
		}
		if len(body) < 1000 {
			lastErr = fmt.Sprintf("页面内容过少（%d 字节）", len(body))
			continue
		}
		routerData := extractRouterData(body)
		if routerData == nil {
			lastErr = "页面中未找到 _ROUTER_DATA"
			continue
		}
		item := findMediaItem(routerData, videoID)
		if item == nil {
			if reason := findFilterReason(routerData); reason != "" {
				lastErr = reason
			} else {
				lastErr = "_ROUTER_DATA 中未找到目标作品"
			}
			continue
		}
		result, complete, err := mapItemToResult(item, source, videoID)
		if err != nil {
			lastErr = err.Error()
			continue
		}
		return douyinOutcome{result: result, imagesComplete: complete}
	}
	return douyinOutcome{err: fmt.Errorf("移动端 SSR 解析失败：%s", lastErr)}
}

// douyinPageMeta 兜底：当前页面 og 标签（先校验页面确实是目标作品）。
func douyinPageMeta(ctx context.Context, source *url.URL, videoID string) (*Result, error) {
	resp, finalURL, err := fetchManual(ctx, source.String(), pageHeaders(), douyinHostSuffixes, 8*time.Second)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		resp.Body.Close()
		return nil, fmt.Errorf("抖音视频页面请求失败（HTTP %d）", resp.StatusCode)
	}
	body, err := readBodyText(resp)
	if err != nil {
		return nil, err
	}
	if !pageMatchesExpectedVideo(finalURL, body, videoID) {
		return nil, errors.New("当前页面返回的视频 ID 与目标视频不一致")
	}
	meta := extractMetaMap(body)
	videoURL := ""
	for _, key := range []string{"og:video:secure_url", "og:video", "twitter:player:stream"} {
		if v := normalizeMetaURL(meta[key]); v != "" {
			videoURL = v
			break
		}
	}
	if videoURL == "" {
		return nil, errors.New("视频页面存在，但页面中没有可用的视频媒体地址")
	}
	title := collapseWhitespace(meta["og:title"])
	if title == "" {
		title = "抖音视频"
	}
	return &Result{
		Platform:  PlatformDouyin,
		MediaType: "video",
		ID:        videoID,
		SourceURL: source.String(),
		Title:     title,
		Author:    collapseWhitespace(meta["author"]),
		Cover:     normalizeMetaURL(meta["og:image"]),
		VideoURL:  videoURL,
	}, nil
}

func normalizeMetaURL(value string) string {
	if value == "" {
		return ""
	}
	v := strings.TrimSpace(normalizeURL(value))
	if isSafeHTTPURL(v, false) {
		return v
	}
	return ""
}

// ---------- 通用 JSON 工具（对应 TS 版 items.ts / text.ts） ----------

func decodeJSON(text string) (interface{}, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var v interface{}
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

func asMap(v interface{}) map[string]interface{} {
	if m, ok := v.(map[string]interface{}); ok {
		return m
	}
	return nil
}

func asList(v interface{}) []interface{} {
	if l, ok := v.([]interface{}); ok {
		return l
	}
	return nil
}

func normalizeAwemeID(v interface{}) string {
	switch t := v.(type) {
	case string:
		if isAllDigits(t) && len(t) <= 64 {
			return t
		}
	case json.Number:
		s := t.String()
		if isAllDigits(s) {
			// 超出安全整数范围的数字 ID 不可信（同 TS 版 Number.isSafeInteger 约束）
			if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 && n <= 9007199254740991 {
				return s
			}
		}
	case float64:
		if t > 0 && t == float64(int64(t)) && t <= 9007199254740991 {
			return strconv.FormatInt(int64(t), 10)
		}
	}
	return ""
}

func isMediaItem(v interface{}) bool {
	m := asMap(v)
	if m == nil || normalizeAwemeID(m["aweme_id"]) == "" {
		return false
	}
	if asMap(m["video"]) != nil {
		return true
	}
	if len(asList(m["images"])) > 0 || len(asList(m["image_list"])) > 0 {
		return true
	}
	if info := asMap(m["image_post_info"]); info != nil {
		if len(asList(info["images"])) > 0 || len(asList(info["image_list"])) > 0 {
			return true
		}
	}
	return false
}

// findMediaItem 广度优先在任意嵌套结构里找 aweme_id 匹配的作品对象。
func findMediaItem(input interface{}, expectedID string) map[string]interface{} {
	queue := []interface{}{input}
	steps := 0
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		steps++
		if steps > 500000 {
			return nil
		}
		if list := asList(current); list != nil {
			for _, value := range list {
				queue = append(queue, value)
				if isMediaItem(value) && normalizeAwemeID(asMap(value)["aweme_id"]) == expectedID {
					return asMap(value)
				}
			}
			continue
		}
		m := asMap(current)
		if m == nil {
			continue
		}
		for _, key := range []string{"item_list", "aweme_list"} {
			for _, value := range asList(m[key]) {
				if isMediaItem(value) && normalizeAwemeID(asMap(value)["aweme_id"]) == expectedID {
					return asMap(value)
				}
			}
		}
		if isMediaItem(m) && normalizeAwemeID(m["aweme_id"]) == expectedID {
			return m
		}
		for _, value := range m {
			queue = append(queue, value)
		}
	}
	return nil
}

func findFilterReason(input interface{}) string {
	queue := []interface{}{input}
	steps := 0
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		steps++
		if steps > 500000 {
			return ""
		}
		if list := asList(current); list != nil {
			queue = append(queue, list...)
			continue
		}
		m := asMap(current)
		if m == nil {
			continue
		}
		for _, key := range []string{"detail_msg", "notice", "filter_detail"} {
			if s, ok := m[key].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		for _, value := range m {
			queue = append(queue, value)
		}
	}
	return ""
}

func readText(v interface{}) string {
	if s, ok := v.(string); ok {
		return collapseWhitespace(html.UnescapeString(s))
	}
	return ""
}

func readNumber(v interface{}) float64 {
	switch t := v.(type) {
	case json.Number:
		f, _ := t.Float64()
		if f > 0 {
			return f
		}
	case float64:
		if t > 0 {
			return t
		}
	case string:
		if f, err := strconv.ParseFloat(t, 64); err == nil && f > 0 {
			return f
		}
	}
	return 0
}

// normalizeURL 还原上游常见的转义（同 TS 版 normalizeUrl）。
func normalizeURL(value string) string {
	v := html.UnescapeString(value)
	v = strings.ReplaceAll(v, `\u002F`, "/")
	v = strings.ReplaceAll(v, `\u002f`, "/")
	v = strings.ReplaceAll(v, `\u0026`, "&")
	v = strings.ReplaceAll(v, `\/`, "/")
	return v
}

// extractFirstURL 递归提取第一个可用 URL，优先 HTTPS（同 TS 版）。
func extractFirstURL(input interface{}, accepts func(string) bool, depth int) string {
	if depth > 16 {
		return ""
	}
	switch t := input.(type) {
	case string:
		v := strings.TrimSpace(normalizeURL(t))
		if isSafeHTTPURL(v, false) && (accepts == nil || accepts(v)) {
			return v
		}
	case []interface{}:
		fallback := ""
		for _, value := range t {
			u := extractFirstURL(value, accepts, depth+1)
			if u != "" && isSafeHTTPURL(u, true) {
				return u
			}
			if fallback == "" {
				fallback = u
			}
		}
		return fallback
	case map[string]interface{}:
		fallback := ""
		for _, key := range []string{"url_list", "urlList", "url", "src"} {
			value, ok := t[key]
			if !ok {
				continue
			}
			u := extractFirstURL(value, accepts, depth+1)
			if u != "" && isSafeHTTPURL(u, true) {
				return u
			}
			if fallback == "" {
				fallback = u
			}
		}
		return fallback
	}
	return ""
}

func extractHTTPSURLs(input interface{}, limit int) []string {
	seen := map[string]bool{}
	var out []string
	var collect func(v interface{}, depth int)
	collect = func(v interface{}, depth int) {
		if len(out) >= limit || depth > 16 {
			return
		}
		switch t := v.(type) {
		case string:
			u := strings.TrimSpace(normalizeURL(t))
			if isSafeHTTPURL(u, true) && !seen[u] {
				seen[u] = true
				out = append(out, u)
			}
		case []interface{}:
			for _, item := range t {
				collect(item, depth+1)
			}
		case map[string]interface{}:
			for _, key := range []string{"url_list", "urlList", "url", "src"} {
				if value, ok := t[key]; ok {
					collect(value, depth+1)
				}
			}
		}
	}
	collect(input, 0)
	return out
}

// toPlayableURL 去水印：/playwm/ → /play/，剥掉 watermark 查询参数。
func toPlayableURL(raw string) string {
	hash := ""
	if i := strings.Index(raw, "#"); i >= 0 {
		hash = raw[i:]
		raw = raw[:i]
	}
	base, query := raw, ""
	if i := strings.Index(raw, "?"); i >= 0 {
		base, query = raw[:i], raw[i+1:]
	}
	base = strings.Replace(base, "/playwm/", "/play/", 1)
	if query == "" {
		return base + hash
	}
	parts := strings.Split(query, "&")
	var kept []string
	hasWatermark := false
	for _, p := range parts {
		if p == "watermark" || strings.HasPrefix(p, "watermark=") {
			hasWatermark = true
			continue
		}
		kept = append(kept, p)
	}
	if !hasWatermark {
		return base + "?" + query + hash
	}
	if len(kept) == 0 {
		return base + hash
	}
	return base + "?" + strings.Join(kept, "&") + hash
}

// ---------- 视频流选择（streams.ts） ----------

type streamCandidate struct {
	url          string
	alternatives []string
	pixels       float64
	bitRate      float64
	fileSize     float64
}

func toStreamCandidate(input interface{}) *streamCandidate {
	entry := asMap(input)
	if entry == nil {
		return nil
	}
	playAddr := asMap(entry["play_addr"])
	u := extractFirstURL(entry["play_addr"], nil, 0)
	if u == "" {
		return nil
	}
	var alts []string
	for _, cand := range extractHTTPSURLs(entry["play_addr"], 3) {
		if cand != u && len(alts) < 2 {
			alts = append(alts, cand)
		}
	}
	width := readNumber(getField(playAddr, "width"))
	if width == 0 {
		width = readNumber(entry["width"])
	}
	height := readNumber(getField(playAddr, "height"))
	if height == 0 {
		height = readNumber(entry["height"])
	}
	bitRate := firstPositive(
		readNumber(entry["bit_rate"]), readNumber(entry["bitRate"]),
		readNumber(getField(playAddr, "bit_rate")), readNumber(getField(playAddr, "bitRate")),
	)
	fileSize := firstPositive(
		readNumber(getField(playAddr, "data_size")), readNumber(getField(playAddr, "file_size")),
		readNumber(getField(playAddr, "size")), readNumber(entry["data_size"]),
		readNumber(entry["file_size"]), readNumber(entry["size"]),
	)
	pixels := 0.0
	if width > 0 && height > 0 {
		pixels = width * height
	}
	return &streamCandidate{url: u, alternatives: alts, pixels: pixels, bitRate: bitRate, fileSize: fileSize}
}

func getField(m map[string]interface{}, key string) interface{} {
	if m == nil {
		return nil
	}
	return m[key]
}

func firstPositive(values ...float64) float64 {
	for _, v := range values {
		if v > 0 {
			return v
		}
	}
	return 0
}

func selectBestBitRateStream(input interface{}) *streamCandidate {
	list := asList(input)
	if len(list) == 0 {
		return nil
	}
	var candidates []*streamCandidate
	for _, entry := range list {
		if c := toStreamCandidate(entry); c != nil {
			candidates = append(candidates, c)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.pixels != b.pixels {
			return a.pixels > b.pixels
		}
		if a.bitRate != b.bitRate {
			return a.bitRate > b.bitRate
		}
		if a.fileSize != b.fileSize {
			return a.fileSize > b.fileSize
		}
		return isSafeHTTPURL(a.url, true) && !isSafeHTTPURL(b.url, true)
	})
	return candidates[0]
}

// ---------- 图集提取（images.ts 简化版：保留来源排名与实况配对） ----------

var imageSources = []struct {
	key           string
	rank          int
	watermarkFree bool
}{
	{"watermark_free_download_url_list", 0, true},
	{"watermarkFreeDownloadUrlList", 0, true},
	{"origin_image", 1, true},
	{"originImage", 1, true},
	{"display_image", 2, true},
	{"displayImage", 2, true},
	{"url_list", 3, false},
	{"urlList", 3, false},
	{"image_url", 4, false},
	{"image", 4, false},
	{"origin_url", 4, false},
	{"download_url", 10, false},
	{"download_addr", 11, false},
	{"download_url_list", 12, false},
}

func isWatermarkedMediaURL(raw string) bool {
	lower := strings.ToLower(raw)
	for _, hint := range []string{"tplv-dy-water", "dy-water", "owner_watermark", "watermark_image", "watermark=1", "playwm"} {
		if strings.Contains(lower, hint) {
			return true
		}
	}
	return false
}

func extractAllURLs(input interface{}, depth int) []string {
	if depth > 16 {
		return nil
	}
	switch t := input.(type) {
	case string:
		v := strings.TrimSpace(normalizeURL(t))
		if isSafeHTTPURL(v, false) {
			return []string{v}
		}
	case []interface{}:
		var out []string
		for _, item := range t {
			out = append(out, extractAllURLs(item, depth+1)...)
			if len(out) >= 64 {
				return out[:64]
			}
		}
		return out
	case map[string]interface{}:
		var fallback []string
		for _, key := range []string{"url_list", "urlList", "url", "src"} {
			value, ok := t[key]
			if !ok {
				continue
			}
			urls := extractAllURLs(value, depth+1)
			for _, u := range urls {
				if isSafeHTTPURL(u, true) {
					return append(fallback, urls...)
				}
			}
			if len(fallback) == 0 {
				fallback = urls
			}
		}
		return fallback
	}
	return nil
}

func selectBestImageURL(image map[string]interface{}) (string, bool) {
	type cand struct {
		url           string
		rank          int
		watermarkFree bool
		secure        bool
		webp          bool
	}
	var candidates []cand
	for _, src := range imageSources {
		value, ok := image[src.key]
		if !ok {
			continue
		}
		for _, u := range extractAllURLs(value, 0) {
			path := u
			if parsed, err := url.Parse(u); err == nil {
				path = parsed.Path
			}
			candidates = append(candidates, cand{
				url:           u,
				rank:          src.rank,
				watermarkFree: src.watermarkFree && !isWatermarkedMediaURL(u),
				secure:        isSafeHTTPURL(u, true),
				webp:          strings.Contains(strings.ToLower(path), ".webp"),
			})
		}
	}
	if len(candidates) == 0 {
		return "", false
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.watermarkFree != b.watermarkFree {
			return a.watermarkFree
		}
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		if a.secure != b.secure {
			return a.secure
		}
		return !a.webp && b.webp
	})
	return candidates[0].url, candidates[0].watermarkFree
}

func extractURI(input interface{}) string {
	m := asMap(input)
	if m == nil {
		return ""
	}
	if s, ok := m["uri"].(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func buildLivePhotoPlayURL(videoID string) string {
	return "https://www.iesdouyin.com/aweme/v1/play/?video_id=" +
		url.QueryEscape(videoID) + "&ratio=1080p&line=0&is_play_url=1&source=PackSourceEnum_PUBLISH"
}

func extractLivePhotoURL(image map[string]interface{}) string {
	var video map[string]interface{}
	if v := asMap(image["video"]); v != nil {
		video = v
	} else if image["video_play_addr"] != nil {
		video = map[string]interface{}{"play_addr": image["video_play_addr"]}
	} else if image["video_download_addr"] != nil {
		video = map[string]interface{}{"download_addr": image["video_download_addr"]}
	}
	if video == nil {
		return ""
	}
	notMP3 := func(u string) bool {
		parsed, err := url.Parse(u)
		return err == nil && !strings.HasSuffix(strings.ToLower(parsed.Path), ".mp3")
	}
	for _, key := range []string{"play_addr", "play_addr_h264", "play_addr_lowbr", "download_addr"} {
		address := video[key]
		uri := extractURI(address)
		uriIsURL := strings.HasPrefix(strings.ToLower(uri), "http://") || strings.HasPrefix(strings.ToLower(uri), "https://")
		if uri != "" && !uriIsURL && !strings.Contains(strings.ToLower(uri), "mp3") {
			return buildLivePhotoPlayURL(uri)
		}
		var direct string
		if uriIsURL {
			direct = extractFirstURL([]interface{}{uri, address}, notMP3, 0)
		} else {
			direct = extractFirstURL(address, notMP3, 0)
		}
		if direct != "" {
			return direct
		}
	}
	vid, _ := video["vid"].(string)
	vid = strings.TrimSpace(vid)
	if strings.HasPrefix(strings.ToLower(vid), "http") {
		return extractFirstURL(vid, notMP3, 0)
	}
	if vid != "" && !strings.Contains(strings.ToLower(vid), "mp3") {
		return buildLivePhotoPlayURL(vid)
	}
	return ""
}

// extractImageLists 从多个候选列表里选最全的一份并合并补全，返回图片与完整性。
func extractImageLists(inputs []interface{}) ([]ImageAsset, bool) {
	var lists [][]ImageAsset
	unknown := 0
	for _, input := range inputs {
		list := asList(input)
		if list == nil {
			continue
		}
		var assets []ImageAsset
		for _, entry := range list {
			obj := asMap(entry)
			if obj == nil {
				unknown++
				continue
			}
			bestURL, watermarkFree := selectBestImageURL(obj)
			imgURL := ""
			if isSafeHTTPURL(strings.TrimSpace(bestURL), false) {
				imgURL = strings.TrimSpace(bestURL)
			}
			liveURL := ""
			if raw := extractLivePhotoURL(obj); raw != "" {
				if playable := toPlayableURL(strings.TrimSpace(raw)); isSafeHTTPURL(playable, false) {
					liveURL = playable
				}
			}
			asset := ImageAsset{
				URL:           imgURL,
				LivePhotoURL:  liveURL,
				WatermarkFree: watermarkFree,
				uri:           extractURI(obj),
				declaredLive:  obj["video"] != nil || obj["video_play_addr"] != nil || obj["video_download_addr"] != nil,
			}
			if asset.uri == "" && asset.URL == "" && asset.LivePhotoURL == "" {
				unknown++
				continue
			}
			assets = append(assets, asset)
		}
		if len(assets) > 0 {
			lists = append(lists, assets)
		}
	}
	if len(lists) == 0 {
		return nil, false
	}
	// 可用资源最多的列表定顺序，其余按身份合并补全。
	sort.SliceStable(lists, func(i, j int) bool {
		return usableCount(lists[i]) > usableCount(lists[j])
	})
	merged := lists[0]
	for _, other := range lists[1:] {
		merged = mergeImageAssets(merged, other)
	}
	// 只保留真正可下载的槽位。
	var visible []ImageAsset
	for _, a := range merged {
		if a.URL != "" || a.LivePhotoURL != "" {
			visible = append(visible, a)
		}
	}
	complete := unknown == 0 && len(visible) > 0
	for _, a := range visible {
		if a.URL == "" || (a.declaredLive && a.LivePhotoURL == "") {
			complete = false
		}
	}
	return visible, complete
}

func usableCount(assets []ImageAsset) int {
	n := 0
	for _, a := range assets {
		if a.URL != "" || a.LivePhotoURL != "" {
			n++
		}
	}
	return n
}

func assetKeys(a ImageAsset) []string {
	var keys []string
	if a.uri != "" {
		keys = append(keys, "uri:"+a.uri)
	}
	if a.URL != "" {
		keys = append(keys, "image:"+strings.Replace(a.URL, "http://", "https://", 1))
	}
	if a.LivePhotoURL != "" {
		keys = append(keys, "live:"+strings.Replace(a.LivePhotoURL, "http://", "https://", 1))
	}
	return keys
}

// mergeImageAssets 以 first 的顺序为准，按 uri/URL 身份合并 second 的补充资源。
func mergeImageAssets(first, second []ImageAsset) []ImageAsset {
	out := append([]ImageAsset{}, first...)
	indexByKey := map[string]int{}
	for i, a := range out {
		for _, k := range assetKeys(a) {
			indexByKey[k] = i
		}
	}
	for _, incoming := range second {
		matched := -1
		for _, k := range assetKeys(incoming) {
			if idx, ok := indexByKey[k]; ok {
				matched = idx
				break
			}
		}
		if matched < 0 {
			if len(out) >= 500 {
				continue
			}
			out = append(out, incoming)
			for _, k := range assetKeys(incoming) {
				indexByKey[k] = len(out) - 1
			}
			continue
		}
		existing := &out[matched]
		preferIncoming := existing.URL == "" ||
			(incoming.URL != "" && !existing.WatermarkFree && incoming.WatermarkFree) ||
			(incoming.URL != "" && existing.WatermarkFree == incoming.WatermarkFree &&
				!isSafeHTTPURL(existing.URL, true) && isSafeHTTPURL(incoming.URL, true))
		if preferIncoming {
			existing.URL = incoming.URL
			existing.WatermarkFree = incoming.WatermarkFree
		}
		if existing.LivePhotoURL == "" {
			existing.LivePhotoURL = incoming.LivePhotoURL
		}
		if existing.uri == "" {
			existing.uri = incoming.uri
		}
		existing.declaredLive = existing.declaredLive || incoming.declaredLive
		for _, k := range assetKeys(*existing) {
			indexByKey[k] = matched
		}
	}
	return out
}

// ---------- 作品对象 → Result（map-item.ts） ----------

func mapItemToResult(item map[string]interface{}, source *url.URL, fallbackID string) (*Result, bool, error) {
	itemID := normalizeAwemeID(item["aweme_id"])
	if itemID != "" && itemID != fallbackID {
		return nil, false, errors.New("解析结果作品 ID 与目标作品不一致")
	}
	if itemID == "" {
		itemID = fallbackID
	}
	info := asMap(item["image_post_info"])
	images, imagesComplete := extractImageLists([]interface{}{
		getField(info, "images"),
		getField(info, "image_list"),
		item["images"],
		item["image_list"],
	})
	video := asMap(item["video"])
	author := ""
	if a := asMap(item["author"]); a != nil {
		author = readText(a["nickname"])
	}
	music := asMap(item["music"])
	musicURL := ""
	if music != nil {
		if u := extractFirstURL(music["play_url"], nil, 0); isSafeHTTPURL(u, false) {
			musicURL = u
		}
	}
	musicTitle := ""
	if music != nil {
		musicTitle = readText(music["title"])
	}
	cover := ""
	if len(images) > 0 && images[0].URL != "" {
		cover = images[0].URL
	} else if video != nil {
		for _, key := range []string{"origin_cover", "cover", "dynamic_cover"} {
			if u := extractFirstURL(video[key], nil, 0); isSafeHTTPURL(u, false) {
				cover = u
				break
			}
		}
	}

	if len(images) > 0 {
		title := readText(item["desc"])
		if title == "" {
			title = "抖音图文"
		}
		return &Result{
			Platform:   PlatformDouyin,
			MediaType:  "image",
			ID:         itemID,
			SourceURL:  source.String(),
			Title:      title,
			Author:     author,
			Cover:      cover,
			Images:     images,
			MusicURL:   musicURL,
			MusicTitle: musicTitle,
		}, imagesComplete, nil
	}

	var selected *streamCandidate
	if video != nil {
		selected = selectBestBitRateStream(video["bit_rate"])
		if selected == nil {
			for _, key := range []string{"play_addr", "play_addr_h264", "download_addr"} {
				if c := toStreamCandidate(map[string]interface{}{"play_addr": video[key]}); c != nil {
					selected = c
					break
				}
			}
		}
	}
	rawURL := ""
	if selected != nil {
		rawURL = strings.TrimSpace(selected.url)
	}
	playable := ""
	if rawURL != "" {
		playable = toPlayableURL(rawURL)
	}
	if !isSafeHTTPURL(playable, false) {
		return nil, false, errors.New("已获取作品信息，但没有找到视频播放地址或图文资源")
	}
	var alternatives []string
	if playable == rawURL {
		alternatives = selected.alternatives
	}
	duration := readNumber(item["duration"])
	if duration == 0 && video != nil {
		duration = readNumber(video["duration"])
	}
	title := readText(item["desc"])
	if title == "" {
		title = "抖音视频"
	}
	return &Result{
		Platform:     PlatformDouyin,
		MediaType:    "video",
		ID:           itemID,
		SourceURL:    source.String(),
		Title:        title,
		Author:       author,
		Cover:        cover,
		DurationMs:   int64(duration),
		VideoURL:     playable,
		Alternatives: alternatives,
		MusicURL:     musicURL,
		MusicTitle:   musicTitle,
	}, true, nil
}

// ---------- 页面解析（page.ts 简化版） ----------

var (
	scriptBlockPattern = regexp.MustCompile(`(?is)<!--.*?-->|<script\b[^>]*>(.*?)</script\s*>`)
	metaTagPattern     = regexp.MustCompile(`(?is)<meta\b[^>]*>`)
	linkTagPattern     = regexp.MustCompile(`(?is)<link\b[^>]*>`)
	attrPattern        = regexp.MustCompile(`([^\s"'<>/=]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>` + "`" + `]+)))?`)
	routerMarker       = regexp.MustCompile(`window\s*\.\s*_ROUTER_DATA\s*=\s*`)
)

// extractRouterData 提取页面内嵌的 window._ROUTER_DATA JSON。
func extractRouterData(pageHTML string) interface{} {
	for _, block := range scriptBlockPattern.FindAllStringSubmatch(pageHTML, -1) {
		script := block[1]
		if script == "" || !strings.Contains(script, "_ROUTER_DATA") {
			continue
		}
		loc := routerMarker.FindStringIndex(script)
		if loc == nil {
			continue
		}
		jsonText := extractJSONObject(script, loc[1])
		if jsonText == "" {
			continue
		}
		if data, err := decodeJSON(jsonText); err == nil {
			return data
		}
	}
	return nil
}

func extractJSONObject(text string, start int) string {
	objectStart := -1
	for i := start; i < len(text); i++ {
		if text[i] == '{' {
			objectStart = i
			break
		}
		if text[i] != ' ' && text[i] != '\t' && text[i] != '\n' && text[i] != '\r' {
			return ""
		}
	}
	if objectStart < 0 {
		return ""
	}
	depth := 0
	inString := false
	escaped := false
	for i := objectStart; i < len(text); i++ {
		c := text[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' && inString {
			escaped = true
			continue
		}
		if c == '"' {
			inString = !inString
			continue
		}
		if inString {
			continue
		}
		if c == '{' {
			depth++
		} else if c == '}' {
			depth--
			if depth == 0 {
				return text[objectStart : i+1]
			}
		}
	}
	return ""
}

func tagAttribute(tag, name string) string {
	// 去掉标签名
	if i := strings.IndexAny(tag, " \t\r\n>"); i >= 0 {
		tag = tag[i:]
	}
	for _, m := range attrPattern.FindAllStringSubmatch(tag, -1) {
		if strings.EqualFold(m[1], name) {
			for _, v := range m[2:] {
				if v != "" {
					return html.UnescapeString(v)
				}
			}
			return ""
		}
	}
	return ""
}

func withoutScripts(pageHTML string) string {
	return scriptBlockPattern.ReplaceAllString(pageHTML, "")
}

// extractMetaMap 提取 meta 标签的 property/name → content（首个为准）。
func extractMetaMap(pageHTML string) map[string]string {
	meta := map[string]string{}
	for _, tag := range metaTagPattern.FindAllString(withoutScripts(pageHTML), -1) {
		content := tagAttribute(tag, "content")
		if content == "" {
			continue
		}
		for _, attr := range []string{"property", "name"} {
			name := strings.ToLower(tagAttribute(tag, attr))
			if name != "" {
				if _, exists := meta[name]; !exists {
					meta[name] = content
				}
			}
		}
	}
	return meta
}

func pageURLID(value string) string {
	if strings.TrimSpace(value) == "" {
		return ""
	}
	u, err := url.Parse(value)
	if err != nil {
		// 相对地址按抖音域名补全
		u, err = url.Parse("https://www.douyin.com" + value)
		if err != nil {
			return ""
		}
	}
	if !isHostInSuffixes(u.Hostname(), douyinHostSuffixes) {
		return ""
	}
	return extractDouyinVideoID(u)
}

// currentPageVideoID 从页面元信息里确认当前作品 ID（og:url / canonical /
// _ROUTER_DATA 当前详情），多个不一致时返回空，避免认错推荐作品。
func currentPageVideoID(pageHTML string) string {
	ids := map[string]bool{}
	meta := extractMetaMap(pageHTML)
	if id := pageURLID(meta["og:url"]); id != "" {
		ids[id] = true
	}
	for _, tag := range linkTagPattern.FindAllString(withoutScripts(pageHTML), -1) {
		if strings.Contains(strings.ToLower(tagAttribute(tag, "rel")), "canonical") {
			if id := pageURLID(tagAttribute(tag, "href")); id != "" {
				ids[id] = true
			}
		}
	}
	if data := extractRouterData(pageHTML); data != nil {
		for _, id := range currentRouterIDs(data) {
			ids[id] = true
		}
	}
	if len(ids) == 1 {
		for id := range ids {
			return id
		}
	}
	return ""
}

func currentRouterIDs(input interface{}) []string {
	var ids []string
	pending := []interface{}{input}
	visited := map[uintptr]bool{}
	_ = visited
	steps := 0
	for len(pending) > 0 {
		steps++
		if steps > 10000 {
			break
		}
		current := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		m := asMap(current)
		if m == nil {
			continue
		}
		for _, field := range []string{"aweme_id", "itemId"} {
			if id := normalizeAwemeID(m[field]); id != "" {
				ids = append(ids, id)
			}
		}
		for _, field := range []string{"aweme_detail", "awemeDetail", "awemeInfo", "itemInfo", "itemStruct", "data"} {
			pending = append(pending, m[field])
		}
		for _, field := range []string{"videoInfoRes", "noteInfoRes", "slidesInfoRes"} {
			detail := asMap(m[field])
			if detail == nil {
				continue
			}
			pending = append(pending, detail)
			if list := asList(detail["item_list"]); len(list) > 0 {
				pending = append(pending, list[0])
			}
		}
		if loader := asMap(m["loaderData"]); loader != nil {
			for route, value := range loader {
				lower := strings.ToLower(route)
				if strings.HasPrefix(lower, "video") || strings.HasPrefix(lower, "note") || strings.HasPrefix(lower, "slides") {
					pending = append(pending, value)
				}
			}
		}
	}
	return ids
}

func pageMatchesExpectedVideo(finalURL, pageHTML, expectedID string) bool {
	if finalURL != "" {
		if u, err := url.Parse(finalURL); err == nil {
			if id := extractDouyinVideoID(u); id != "" && id != expectedID {
				return false
			} else if id == expectedID {
				// URL 对上了还要防页面内容是别的作品
				if pageID := currentPageVideoID(pageHTML); pageID != "" && pageID != expectedID {
					return false
				}
				return true
			}
		}
	}
	return currentPageVideoID(pageHTML) == expectedID
}
