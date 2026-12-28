package parser

// Instagram 解析：移植 TS 版 instagram.ts——embeds.now 主路提取全部媒体，
// uuinstagram（InstaFix）逐个枚举回退。只支持公开帖子/Reels，
// Stories 与私密账号明确报错。

import (
	"context"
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

var instagramHostSuffixes = []string{"instagram.com", "instagr.am"}

const igCode = `[A-Za-z0-9_-]{5,30}`

var (
	igPostPath     = regexp.MustCompile(`^/(p|reel|reels|tv)/(` + igCode + `)(?:/.*)?$`)
	igUserPostPath = regexp.MustCompile(`^/[A-Za-z0-9._]{1,30}/(p|reel|reels|tv)/(` + igCode + `)(?:/.*)?$`)
	igSharePath    = regexp.MustCompile(`^/share/(?:(p|reel|reels|tv)/)?(` + igCode + `)(?:/.*)?$`)
	igStoriesPath  = regexp.MustCompile(`^/stories(?:/.*)?$`)
)

var igReservedFirstSegments = map[string]bool{
	"share": true, "stories": true, "p": true, "reel": true, "reels": true,
	"tv": true, "explore": true, "accounts": true, "direct": true,
}

const discordBotUA = "Mozilla/5.0 (compatible; Discordbot/2.0; +https://discordapp.com)"
const maxCarouselItems = 20

type instagramRef struct {
	kind string // p | reel | tv
	code string
}

func isInstagramHost(u *url.URL) bool {
	return isHostInSuffixes(u.Hostname(), instagramHostSuffixes)
}

func normalizeIGKind(kind string) string {
	if kind == "reels" {
		return "reel"
	}
	return kind
}

func extractInstagramPost(u *url.URL) *instagramRef {
	if !isInstagramHost(u) {
		return nil
	}
	if m := igPostPath.FindStringSubmatch(u.Path); m != nil {
		return &instagramRef{kind: normalizeIGKind(m[1]), code: m[2]}
	}
	first := ""
	if parts := strings.Split(u.Path, "/"); len(parts) > 1 {
		first = strings.ToLower(parts[1])
	}
	if !igReservedFirstSegments[first] {
		if m := igUserPostPath.FindStringSubmatch(u.Path); m != nil {
			return &instagramRef{kind: normalizeIGKind(m[1]), code: m[2]}
		}
	}
	return nil
}

func isInstagramStories(u *url.URL) bool {
	return isInstagramHost(u) && igStoriesPath.MatchString(u.Path)
}

func isInstagramShare(u *url.URL) bool {
	return isInstagramHost(u) && igSharePath.MatchString(u.Path)
}

func isRecognizedInstagramURL(u *url.URL) bool {
	return extractInstagramPost(u) != nil || isInstagramShare(u) || isInstagramStories(u)
}

func canonicalInstagramURL(ref *instagramRef) string {
	return "https://www.instagram.com/" + ref.kind + "/" + ref.code + "/"
}

type igMedia struct {
	index int
	kind  string // video | image
	url   string
}

func igToResult(ref *instagramRef, media []igMedia, title, author, cover string) *Result {
	if title == "" {
		title = "Instagram 帖子 " + ref.code
	}
	base := &Result{
		Platform:  PlatformInstagram,
		ID:        ref.code,
		SourceURL: canonicalInstagramURL(ref),
		Title:     title,
		Author:    author,
		Cover:     cover,
	}
	if len(media) == 1 && media[0].kind == "video" {
		base.MediaType = "video"
		base.VideoURL = media[0].url
		return base
	}
	base.MediaType = "image"
	for _, item := range media {
		base.Images = append(base.Images, ImageAsset{
			URL:           item.url,
			WatermarkFree: true,
			Kind:          item.kind,
		})
		if base.Cover == "" && item.kind == "image" {
			base.Cover = item.url
		}
	}
	return base
}

func parseInstagram(ctx context.Context, source *url.URL) (*Result, error) {
	if isInstagramStories(source) {
		return nil, errors.New("暂不支持 Instagram Stories，请粘贴帖子或 Reels 链接")
	}
	ref := extractInstagramPost(source)
	if ref == nil {
		resolved, err := resolveInstagramShare(ctx, source)
		if err != nil {
			return nil, err
		}
		ref = resolved
	}
	if ref == nil {
		return nil, errors.New("没有从链接中识别到 Instagram 帖子")
	}
	result, err := parseIGViaEmbedsNow(ctx, ref)
	if err == nil {
		return result, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return parseIGViaUu(ctx, ref)
}

// resolveInstagramShare share 短链跟随跳转（仅限 Instagram 域名）拿帖子 code。
func resolveInstagramShare(ctx context.Context, shareURL *url.URL) (*instagramRef, error) {
	current := shareURL
	for hop := 0; hop < 5; hop++ {
		req, cancel, err := newRequest(ctx, current.String(), map[string]string{
			"User-Agent": mobileUA,
			"Accept":     "text/html",
		}, 8*time.Second)
		if err != nil {
			return nil, nil
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			cancel()
			return nil, nil
		}
		resp.Body = &cancelBody{ReadCloser: resp.Body, cancel: cancel}
		location := resp.Header.Get("Location")
		status := resp.StatusCode
		resp.Body.Close()
		if location == "" || !isRedirectStatus(status) {
			return nil, nil
		}
		next, err := current.Parse(location)
		if err != nil {
			return nil, nil
		}
		if next.Scheme == "http" {
			next.Scheme = "https"
		}
		if !isInstagramHost(next) {
			return nil, nil
		}
		if isInstagramStories(next) {
			return nil, errors.New("暂不支持 Instagram Stories，请粘贴帖子或 Reels 链接")
		}
		if ref := extractInstagramPost(next); ref != nil {
			return ref, nil
		}
		current = next
	}
	return nil, nil
}

// 服务地址做成变量，方便测试指向本地假服务。
var (
	embedsNowBase   = "https://embeds.now"
	uuInstagramBase = "https://www.uuinstagram.com"
)

func metaContent(pageHTML, property string) string {
	patterns := []*regexp.Regexp{
		regexp.MustCompile(`(?i)<meta[^>]+property=["']` + regexp.QuoteMeta(property) + `["'][^>]+content=["']([^"']*)["']`),
		regexp.MustCompile(`(?i)<meta[^>]+content=["']([^"']*)["'][^>]+property=["']` + regexp.QuoteMeta(property) + `["']`),
	}
	for _, p := range patterns {
		if m := p.FindStringSubmatch(pageHTML); m != nil && m[1] != "" {
			return html.UnescapeString(m[1])
		}
	}
	return ""
}

// extractEmbedsNowMedia 从 embeds.now 的 embed 页提取全部媒体，按序号排序去重。
func extractEmbedsNowMedia(pageHTML, code string) []igMedia {
	pattern := regexp.MustCompile(`(?i)https://embeds\.now/media/ig/` + regexp.QuoteMeta(code) + `/(\d+)\.(mp4|jpg|jpeg|png|webp)`)
	byIndex := map[int]igMedia{}
	for _, m := range pattern.FindAllStringSubmatch(pageHTML, -1) {
		index, _ := strconv.Atoi(m[1])
		if _, exists := byIndex[index]; exists {
			continue
		}
		kind := "image"
		if strings.EqualFold(m[2], "mp4") {
			kind = "video"
		}
		byIndex[index] = igMedia{index: index, kind: kind, url: m[0]}
	}
	var out []igMedia
	for _, item := range byIndex {
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].index < out[j].index })
	return out
}

func parseIGViaEmbedsNow(ctx context.Context, ref *instagramRef) (*Result, error) {
	embedURL := fmt.Sprintf("%s/instagram.com/%s/%s/", embedsNowBase, ref.kind, ref.code)
	req, cancel, err := newRequest(ctx, embedURL, map[string]string{
		"User-Agent": discordBotUA,
		"Accept":     "text/html",
	}, 12*time.Second)
	if err != nil {
		return nil, err
	}
	defer cancel()
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		resp.Body.Close()
		return nil, fmt.Errorf("embeds.now upstream %d", resp.StatusCode)
	}
	body, err := readBodyText(resp)
	if err != nil {
		return nil, err
	}
	media := extractEmbedsNowMedia(body, ref.code)
	if len(media) == 0 {
		return nil, errors.New("embeds.now 未返回媒体")
	}
	author := metaContent(body, "og:title")
	if !strings.HasPrefix(author, "@") {
		author = ""
	}
	title := truncateRunes(collapseWhitespace(metaContent(body, "og:description")), 120)
	cover := metaContent(body, "og:image")
	if !strings.HasPrefix(cover, "https://") {
		cover = ""
	}
	return igToResult(ref, media, title, author, cover), nil
}

// parseIGViaUu 备路 uuinstagram：/images/{code}/N 逐个枚举全部媒体，
// 越界返回非重定向即停。返回 uu 的媒体 URL 本身，下载时跟随跳转到 CDN。
func parseIGViaUu(ctx context.Context, ref *instagramRef) (*Result, error) {
	var media []igMedia
	for index := 1; index <= maxCarouselItems; index++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		probeURL := fmt.Sprintf("%s/images/%s/%d", uuInstagramBase, ref.code, index)
		req, cancel, err := newRequest(ctx, probeURL, map[string]string{
			"User-Agent": discordBotUA,
			"Range":      "bytes=0-0",
		}, 8*time.Second)
		if err != nil {
			break
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			cancel()
			break
		}
		location := resp.Header.Get("Location")
		status := resp.StatusCode
		resp.Body.Close()
		cancel()
		if !isRedirectStatus(status) || location == "" {
			break
		}
		target, err := url.Parse(location)
		if err != nil {
			if base, berr := url.Parse(probeURL); berr == nil {
				target, err = base.Parse(location)
			}
			if err != nil {
				break
			}
		}
		isVideo := strings.HasSuffix(strings.ToLower(target.Path), ".mp4")
		item := igMedia{index: index, kind: "image", url: probeURL}
		if isVideo {
			item.kind = "video"
			item.url = fmt.Sprintf("%s/videos/%s/%d", uuInstagramBase, ref.code, index)
		}
		media = append(media, item)
	}
	if len(media) == 0 {
		return nil, errors.New("Instagram 解析失败，帖子可能为私密账号、已删除，或解析服务暂时不可用")
	}
	return igToResult(ref, media, "", "", ""), nil
}
