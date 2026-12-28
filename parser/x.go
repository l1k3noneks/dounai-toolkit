package parser

// X 解析：移植 TS 版 x.ts——fxtwitter 主路（取最高码率 mp4），
// vxtwitter 回退。只支持公开帖子。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var xHostSuffixes = []string{"x.com", "twitter.com"}
var xStatusPath = regexp.MustCompile(`^/(?:[A-Za-z0-9_]{1,15}|i)/status(?:es)?/(\d{1,25})(?:/.*)?$`)

func extractXStatusID(u *url.URL) string {
	if !isHostInSuffixes(u.Hostname(), xHostSuffixes) {
		return ""
	}
	m := xStatusPath.FindStringSubmatch(u.Path)
	if m == nil {
		return ""
	}
	return m[1]
}

// 接口地址做成变量，方便测试时指向本地假服务。
var (
	fxTwitterBase = "https://api.fxtwitter.com"
	vxTwitterBase = "https://api.vxtwitter.com"
)

func fetchJSON(ctx context.Context, rawURL string, out interface{}) error {
	req, cancel, err := newRequest(ctx, rawURL, map[string]string{
		"Accept":     "application/json",
		"User-Agent": "video-parser/1.0",
	}, 15*time.Second)
	if err != nil {
		return err
	}
	defer cancel()
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return fmt.Errorf("upstream %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxUpstreamBody)).Decode(out)
}

func truncateTitle(text, fallback string) string {
	cleaned := collapseWhitespace(text)
	if cleaned == "" {
		return fallback
	}
	return truncateRunes(cleaned, 120)
}

type fxFormat struct {
	URL       string  `json:"url"`
	Bitrate   float64 `json:"bitrate"`
	Container string  `json:"container"`
}
type fxMedia struct {
	Type         string     `json:"type"`
	URL          string     `json:"url"`
	ThumbnailURL string     `json:"thumbnail_url"`
	Duration     float64    `json:"duration"`
	Formats      []fxFormat `json:"formats"`
}
type fxTweet struct {
	Text   string `json:"text"`
	Author *struct {
		Name       string `json:"name"`
		ScreenName string `json:"screen_name"`
	} `json:"author"`
	Media *struct {
		Videos []fxMedia `json:"videos"`
		Photos []fxMedia `json:"photos"`
		All    []fxMedia `json:"all"`
	} `json:"media"`
}

func bestMP4(media fxMedia) string {
	bestURL := ""
	bestBitrate := -1.0
	for _, f := range media.Formats {
		if f.Container == "mp4" && f.URL != "" && f.Bitrate > bestBitrate {
			bestURL, bestBitrate = f.URL, f.Bitrate
		}
	}
	if bestURL != "" {
		return bestURL
	}
	if strings.Contains(media.URL, ".mp4") {
		return media.URL
	}
	return ""
}

var errXNoMedia = errors.New("这条 X 帖子没有可下载的视频或图片")

func parseX(ctx context.Context, source *url.URL) (*Result, error) {
	statusID := extractXStatusID(source)
	if statusID == "" {
		return nil, errors.New("没有从链接中识别到 X 帖子 ID")
	}
	result, err := parseXViaFx(ctx, statusID, source)
	if err == nil {
		return result, nil
	}
	if errors.Is(err, errXNoMedia) {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return parseXViaVx(ctx, statusID, source)
}

func parseXViaFx(ctx context.Context, statusID string, source *url.URL) (*Result, error) {
	var data struct {
		Code  int      `json:"code"`
		Tweet *fxTweet `json:"tweet"`
	}
	if err := fetchJSON(ctx, fxTwitterBase+"/status/"+statusID, &data); err != nil {
		return nil, err
	}
	tweet := data.Tweet
	if tweet == nil {
		return nil, errors.New("fx empty")
	}
	author := ""
	if tweet.Author != nil {
		author = tweet.Author.Name
		if author != "" && tweet.Author.ScreenName != "" {
			author += " (@" + tweet.Author.ScreenName + ")"
		} else if author == "" {
			author = tweet.Author.ScreenName
		}
	}
	base := &Result{
		Platform:  PlatformX,
		ID:        statusID,
		SourceURL: source.String(),
		Title:     truncateTitle(tweet.Text, "X 帖子 "+statusID),
		Author:    author,
	}
	if tweet.Media != nil {
		videos := tweet.Media.Videos
		if len(videos) == 0 {
			videos = tweet.Media.All
		}
		for _, media := range videos {
			if media.Type != "video" && media.Type != "gif" {
				continue
			}
			if videoURL := bestMP4(media); videoURL != "" {
				base.MediaType = "video"
				base.VideoURL = videoURL
				base.Cover = media.ThumbnailURL
				if media.Duration > 0 {
					base.DurationMs = int64(media.Duration * 1000)
				}
				return base, nil
			}
			break
		}
		photos := tweet.Media.Photos
		if len(photos) == 0 {
			photos = tweet.Media.All
		}
		for _, media := range photos {
			if media.Type == "photo" && media.URL != "" {
				base.Images = append(base.Images, ImageAsset{URL: media.URL, WatermarkFree: true})
			}
		}
		if len(base.Images) > 0 {
			base.MediaType = "image"
			base.Cover = base.Images[0].URL
			return base, nil
		}
	}
	return nil, errXNoMedia
}

type vxMedia struct {
	Type           string `json:"type"`
	URL            string `json:"url"`
	ThumbnailURL   string `json:"thumbnail_url"`
	DurationMillis int64  `json:"duration_millis"`
}
type vxTweet struct {
	Text           string    `json:"text"`
	UserName       string    `json:"user_name"`
	UserScreenName string    `json:"user_screen_name"`
	MediaExtended  []vxMedia `json:"media_extended"`
}

func parseXViaVx(ctx context.Context, statusID string, source *url.URL) (*Result, error) {
	var tweet vxTweet
	if err := fetchJSON(ctx, vxTwitterBase+"/Twitter/status/"+statusID, &tweet); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("X 解析失败，帖子可能不存在、已删除或为私密账号")
	}
	author := tweet.UserName
	if author != "" && tweet.UserScreenName != "" {
		author += " (@" + tweet.UserScreenName + ")"
	} else if author == "" {
		author = tweet.UserScreenName
	}
	base := &Result{
		Platform:  PlatformX,
		ID:        statusID,
		SourceURL: source.String(),
		Title:     truncateTitle(tweet.Text, "X 帖子 "+statusID),
		Author:    author,
	}
	for _, media := range tweet.MediaExtended {
		if (media.Type == "video" || media.Type == "gif") && media.URL != "" {
			base.MediaType = "video"
			base.VideoURL = media.URL
			base.Cover = media.ThumbnailURL
			base.DurationMs = media.DurationMillis
			return base, nil
		}
	}
	for _, media := range tweet.MediaExtended {
		if media.Type == "image" && media.URL != "" {
			base.Images = append(base.Images, ImageAsset{URL: media.URL, WatermarkFree: true})
		}
	}
	if len(base.Images) > 0 {
		base.MediaType = "image"
		base.Cover = base.Images[0].URL
		return base, nil
	}
	return nil, errXNoMedia
}
