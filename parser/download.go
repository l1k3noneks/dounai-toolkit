package parser

// 下载计划与文件下载：命名清洗移植 shared/filename.ts 的规则。

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var illegalFilenameChars = regexp.MustCompile("[<>:\\\"/\\\\|?*\\x00-\\x1F\\x7F-\\x9F\u200E\u200F\u202A-\u202E\u2066-\u2069]")
var windowsReservedName = regexp.MustCompile(`(?i)^(CON|PRN|AUX|NUL|COM[1-9]|LPT[1-9])$`)

// SanitizeFilenamePart 清理文件名片段：去非法字符、压缩空白、限长（按 rune）。
func SanitizeFilenamePart(value string, maxRunes int) string {
	cleaned := illegalFilenameChars.ReplaceAllString(value, "")
	cleaned = collapseWhitespace(cleaned)
	r := []rune(cleaned)
	if len(r) > maxRunes {
		r = r[:maxRunes]
	}
	return strings.TrimRight(string(r), ". ")
}

// sanitizeStem 生成可用的文件名前缀，空时回退到平台+ID。
func sanitizeStem(result *Result) string {
	stem := SanitizeFilenamePart(result.Title, 60)
	if stem == "" {
		stem = result.Platform.DisplayName() + "_" + result.ID
	}
	if windowsReservedName.MatchString(stem) {
		stem = "_" + stem
	}
	return stem
}

// FileTask 一个待下载文件。
type FileTask struct {
	URL          string
	Alternatives []string
	Name         string // 目标文件名（含扩展名）
	Kind         string // video | image | live（实况配对视频）
}

// extFromURL 从 URL 路径猜扩展名，猜不到用 fallback。
func extFromURL(rawURL, fallback string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fallback
	}
	ext := strings.ToLower(filepath.Ext(u.Path))
	switch ext {
	case ".mp4", ".mov", ".jpg", ".jpeg", ".png", ".webp", ".gif", ".mp3", ".m4a":
		if ext == ".jpeg" {
			return ".jpg"
		}
		return ext
	}
	return fallback
}

// PlanDownloads 把解析结果展开成下载任务列表：
// 视频一个文件；图集逐张编号；实况照片图片与视频同名前缀成对保存。
func PlanDownloads(result *Result) []FileTask {
	stem := sanitizeStem(result)
	if result.MediaType == "video" {
		return []FileTask{{
			URL:          result.VideoURL,
			Alternatives: result.Alternatives,
			Name:         stem + extFromURL(result.VideoURL, ".mp4"),
			Kind:         "video",
		}}
	}
	var tasks []FileTask
	multi := len(result.Images) > 1
	for i, image := range result.Images {
		base := stem
		if multi {
			base = fmt.Sprintf("%s_%02d", stem, i+1)
		}
		if image.Kind == "video" {
			tasks = append(tasks, FileTask{
				URL:  image.URL,
				Name: base + extFromURL(image.URL, ".mp4"),
				Kind: "video",
			})
			continue
		}
		if image.URL != "" {
			tasks = append(tasks, FileTask{
				URL:  image.URL,
				Name: base + extFromURL(image.URL, ".jpg"),
				Kind: "image",
			})
		}
		if image.LivePhotoURL != "" {
			// 实况配对视频与图片同名前缀：xxx_01.jpg + xxx_01.mp4
			tasks = append(tasks, FileTask{
				URL:  image.LivePhotoURL,
				Name: base + ".mp4",
				Kind: "live",
			})
		}
	}
	return tasks
}

// uniquePath 重名时加 (1)、(2)… 序号。
func uniquePath(dir, name string) string {
	path := filepath.Join(dir, name)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return path
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 1; ; i++ {
		candidate := filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			return candidate
		}
	}
}

// ProgressFunc 下载进度回调：done 已下载字节，total 总字节（未知为 -1）。
type ProgressFunc func(done, total int64)

// DownloadTask 下载单个文件到目录，失败时依次尝试备用地址。
// 先写 .part 临时文件，成功后改名，避免留下半截文件冒充成品。
func DownloadTask(ctx context.Context, task FileTask, dir, referer string, progress ProgressFunc) (string, int64, error) {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", 0, err
	}
	urls := append([]string{task.URL}, task.Alternatives...)
	var lastErr error
	for _, rawURL := range urls {
		path, size, err := downloadOne(ctx, rawURL, dir, task.Name, referer, progress)
		if err == nil {
			return path, size, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return "", 0, ctx.Err()
		}
	}
	return "", 0, lastErr
}

func downloadOne(ctx context.Context, rawURL, dir, name, referer string, progress ProgressFunc) (string, int64, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("User-Agent", mobileUA)
	req.Header.Set("Accept", "*/*")
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
	// 下载走默认客户端：跟随 CDN 重定向（uuinstagram / iesdouyin play 等）。
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("下载请求失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return "", 0, fmt.Errorf("下载失败（HTTP %d），链接可能已过期", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); strings.Contains(ct, "text/html") {
		return "", 0, fmt.Errorf("下载到的不是媒体文件（服务器返回了网页），链接可能已过期")
	}
	dest := uniquePath(dir, name)
	part := dest + ".part"
	file, err := os.Create(part)
	if err != nil {
		return "", 0, err
	}
	total := resp.ContentLength
	var done int64
	buf := make([]byte, 64<<10)
	lastReport := time.Time{}
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, err := file.Write(buf[:n]); err != nil {
				file.Close()
				os.Remove(part)
				return "", 0, err
			}
			done += int64(n)
			if progress != nil && time.Since(lastReport) > 120*time.Millisecond {
				progress(done, total)
				lastReport = time.Now()
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			file.Close()
			os.Remove(part)
			return "", 0, fmt.Errorf("下载中断：%w", readErr)
		}
	}
	if err := file.Close(); err != nil {
		os.Remove(part)
		return "", 0, err
	}
	if done == 0 {
		os.Remove(part)
		return "", 0, fmt.Errorf("下载到的文件为空")
	}
	if progress != nil {
		progress(done, total)
	}
	if err := os.Rename(part, dest); err != nil {
		os.Remove(part)
		return "", 0, err
	}
	return dest, done, nil
}

// FormatSize 人类可读文件大小。
func FormatSize(bytes int64) string {
	switch {
	case bytes < 1024:
		return fmt.Sprintf("%d B", bytes)
	case bytes < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(bytes)/1024)
	case bytes < 1024*1024*1024:
		return fmt.Sprintf("%.1f MB", float64(bytes)/(1024*1024))
	default:
		return fmt.Sprintf("%.2f GB", float64(bytes)/(1024*1024*1024))
	}
}
