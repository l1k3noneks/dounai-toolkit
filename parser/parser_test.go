package parser

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestExtractURLs(t *testing.T) {
	input := "复制打开抖音，看看【某人的作品】 https://v.douyin.com/iAbCdEf/ 好看！\n" +
		"还有这个 https://x.com/NASA/status/2118378879052120359 和 https://www.instagram.com/reel/DggJ6HXJodo/?igsh=abc。"
	urls := ExtractURLs(input)
	if len(urls) != 3 {
		t.Fatalf("期望 3 条，得到 %d: %v", len(urls), urls)
	}
	if urls[0] != "https://v.douyin.com/iAbCdEf/" {
		t.Errorf("抖音短链清洗错误: %s", urls[0])
	}
	if strings.HasSuffix(urls[2], "。") {
		t.Errorf("尾部中文句号未剥掉: %s", urls[2])
	}
	// 去重
	if got := ExtractURLs(urls[0] + " " + urls[0]); len(got) != 1 {
		t.Errorf("去重失败: %v", got)
	}
}

func TestDetectPlatform(t *testing.T) {
	cases := map[string]Platform{
		"https://v.douyin.com/abc/":                        PlatformDouyin,
		"https://www.douyin.com/video/7685989846276676267": PlatformDouyin,
		"https://x.com/NASA/status/2118378879052120359":    PlatformX,
		"https://twitter.com/i/status/123456789":           PlatformX,
		"https://www.instagram.com/reel/DggJ6HXJodo/":      PlatformInstagram,
		"https://www.instagram.com/p/DgqSvVqn29N/":         PlatformInstagram,
		"https://www.instagram.com/stories/someone/123/":   PlatformInstagram,
		"https://www.youtube.com/watch?v=abc":              "",
		"https://x.com/NASA":                               "",
	}
	for raw, want := range cases {
		if got := DetectPlatform(raw); got != want {
			t.Errorf("DetectPlatform(%s) = %q, want %q", raw, got, want)
		}
	}
}

func TestExtractDouyinVideoID(t *testing.T) {
	cases := map[string]string{
		"https://www.douyin.com/video/7685989846276676267":          "7685989846276676267",
		"https://www.iesdouyin.com/share/note/1234567890123456789/": "1234567890123456789",
		"https://www.douyin.com/?modal_id=999888777":                "999888777",
		"https://v.douyin.com/abc/":                                 "",
	}
	for raw, want := range cases {
		u, _ := url.Parse(raw)
		if got := extractDouyinVideoID(u); got != want {
			t.Errorf("extractDouyinVideoID(%s) = %q, want %q", raw, got, want)
		}
	}
}

func TestToPlayableURL(t *testing.T) {
	in := "https://aweme.snssdk.com/aweme/v1/playwm/?video_id=abc&watermark=1&line=0"
	want := "https://aweme.snssdk.com/aweme/v1/play/?video_id=abc&line=0"
	if got := toPlayableURL(in); got != want {
		t.Errorf("toPlayableURL = %s, want %s", got, want)
	}
}

func TestSanitizeAndPlan(t *testing.T) {
	result := &Result{
		Platform:  PlatformDouyin,
		MediaType: "image",
		ID:        "123",
		Title:     `标题<>:"/\|?* 测试`,
		Images: []ImageAsset{
			{URL: "https://cdn.example.com/a.jpg", LivePhotoURL: "https://cdn.example.com/a.mp4"},
			{URL: "https://cdn.example.com/b.webp"},
		},
	}
	tasks := PlanDownloads(result)
	if len(tasks) != 3 {
		t.Fatalf("期望 3 个任务（图+实况+图），得到 %d: %+v", len(tasks), tasks)
	}
	if tasks[0].Name != "标题 测试_01.jpg" || tasks[1].Name != "标题 测试_01.mp4" {
		t.Errorf("实况配对命名错误: %s / %s", tasks[0].Name, tasks[1].Name)
	}
	if tasks[2].Name != "标题 测试_02.webp" {
		t.Errorf("第二张命名错误: %s", tasks[2].Name)
	}
}

// TestPlanSingleLivePhoto 单张抖音实况图默认下载封面图+实况视频，同名前缀配对，无开关关闭。
func TestPlanSingleLivePhoto(t *testing.T) {
	result := &Result{
		Platform:  PlatformDouyin,
		MediaType: "image",
		ID:        "999",
		Title:     "实况测试",
		Images: []ImageAsset{
			{URL: "https://cdn.example.com/cover.jpg", LivePhotoURL: "https://cdn.example.com/live.mp4"},
		},
	}
	tasks := PlanDownloads(result)
	if len(tasks) != 2 {
		t.Fatalf("单张实况应生成 2 个任务（封面+视频），得到 %d: %+v", len(tasks), tasks)
	}
	if tasks[0].Kind != "image" || tasks[0].Name != "实况测试.jpg" {
		t.Errorf("封面任务错误: %+v", tasks[0])
	}
	if tasks[1].Kind != "live" || tasks[1].Name != "实况测试.mp4" {
		t.Errorf("实况视频任务错误: %+v", tasks[1])
	}
}

func TestMapItemVideo(t *testing.T) {
	itemJSON := `{
		"aweme_id": "7685989846276676267",
		"desc": "测试视频",
		"author": {"nickname": "作者甲"},
		"duration": 15000,
		"video": {
			"bit_rate": [
				{"bit_rate": 500000, "play_addr": {"width": 720, "height": 1280, "data_size": 1000,
					"url_list": ["https://cdn.example.com/low.mp4"]}},
				{"bit_rate": 2000000, "play_addr": {"width": 1080, "height": 1920, "data_size": 5000,
					"url_list": ["https://cdn.example.com/high.mp4", "https://cdn2.example.com/high.mp4"]}}
			],
			"cover": {"url_list": ["https://cdn.example.com/cover.jpg"]}
		}
	}`
	data, err := decodeJSON(itemJSON)
	if err != nil {
		t.Fatal(err)
	}
	source, _ := url.Parse("https://www.douyin.com/video/7685989846276676267")
	result, _, err := mapItemToResult(asMap(data), source, "7685989846276676267")
	if err != nil {
		t.Fatal(err)
	}
	if result.VideoURL != "https://cdn.example.com/high.mp4" {
		t.Errorf("应选最高画质流，得到 %s", result.VideoURL)
	}
	if len(result.Alternatives) != 1 {
		t.Errorf("备用地址应为 1 个，得到 %v", result.Alternatives)
	}
	if result.Author != "作者甲" || result.Title != "测试视频" {
		t.Errorf("元信息错误: %+v", result)
	}
}

func TestMapItemImagesLive(t *testing.T) {
	itemJSON := `{
		"aweme_id": "111222333",
		"desc": "图文实况",
		"image_post_info": {"images": [
			{"uri": "img1",
			 "display_image": {"url_list": ["https://cdn.example.com/1.jpg"]},
			 "video": {"play_addr": {"uri": "vid1", "url_list": ["https://cdn.example.com/1.mp4"]}}},
			{"uri": "img2",
			 "watermark_free_download_url_list": ["https://cdn.example.com/2.jpg"],
			 "url_list": ["https://cdn.example.com/2-water.jpg"]}
		]}
	}`
	data, _ := decodeJSON(itemJSON)
	source, _ := url.Parse("https://www.douyin.com/note/111222333")
	result, complete, err := mapItemToResult(asMap(data), source, "111222333")
	if err != nil {
		t.Fatal(err)
	}
	if result.MediaType != "image" || len(result.Images) != 2 {
		t.Fatalf("图集解析错误: %+v", result)
	}
	if result.Images[0].LivePhotoURL == "" {
		t.Errorf("第一张应带实况视频")
	}
	if result.Images[1].URL != "https://cdn.example.com/2.jpg" || !result.Images[1].WatermarkFree {
		t.Errorf("应优先无水印图: %+v", result.Images[1])
	}
	if !complete {
		t.Errorf("应判定完整")
	}
}

func TestExtractRouterData(t *testing.T) {
	page := `<html><script>window._ROUTER_DATA = {"loaderData":{"video_(id)/page":{"videoInfoRes":{"item_list":[{"aweme_id":"7685989846276676267","desc":"x","video":{}}]}}}};</script></html>`
	data := extractRouterData(page)
	if data == nil {
		t.Fatal("_ROUTER_DATA 未提取")
	}
	item := findMediaItem(data, "7685989846276676267")
	if item == nil {
		t.Fatal("未找到作品")
	}
}

func TestXViaFxMock(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"code":200,"tweet":{"text":"hello world","author":{"name":"NASA","screen_name":"NASA"},
			"media":{"videos":[{"type":"video","thumbnail_url":"https://cdn.example.com/t.jpg","duration":12.5,
			"formats":[{"container":"mp4","bitrate":832000,"url":"https://cdn.example.com/low.mp4"},
			            {"container":"mp4","bitrate":4096000,"url":"https://cdn.example.com/high.mp4"}]}]}}}`))
	}))
	defer server.Close()
	old := fxTwitterBase
	fxTwitterBase = server.URL
	defer func() { fxTwitterBase = old }()

	source, _ := url.Parse("https://x.com/NASA/status/2118378879052120359")
	result, err := parseX(context.Background(), source)
	if err != nil {
		t.Fatal(err)
	}
	if result.VideoURL != "https://cdn.example.com/high.mp4" {
		t.Errorf("应取最高码率: %s", result.VideoURL)
	}
	if result.Author != "NASA (@NASA)" {
		t.Errorf("作者错误: %s", result.Author)
	}
}

func TestInstagramEmbedsMock(t *testing.T) {
	html := `<html><head>
		<meta property="og:title" content="@someone">
		<meta property="og:description" content="一则轮播">
		<meta property="og:image" content="https://cdn.example.com/cover.jpg">
		</head><body>
		<img src="https://embeds.now/media/ig/ABC123_-x/2.jpg">
		<video src="https://embeds.now/media/ig/ABC123_-x/1.mp4"></video>
		<img src="https://embeds.now/media/ig/ABC123_-x/3.png">
		</body></html>`
	media := extractEmbedsNowMedia(html, "ABC123_-x")
	if len(media) != 3 || media[0].kind != "video" || media[1].kind != "image" {
		t.Fatalf("媒体提取/排序错误: %+v", media)
	}
	if got := metaContent(html, "og:title"); got != "@someone" {
		t.Errorf("og:title = %s", got)
	}
}

func TestInstagramStoriesRejected(t *testing.T) {
	_, err := Parse(context.Background(), "https://www.instagram.com/stories/someone/123456/")
	if err == nil || !strings.Contains(err.Error(), "Stories") {
		t.Errorf("Stories 应明确报错，得到 %v", err)
	}
}

func TestUnsupportedRejected(t *testing.T) {
	_, err := Parse(context.Background(), "https://www.youtube.com/watch?v=abc")
	if err == nil || !strings.Contains(err.Error(), "目前支持抖音") {
		t.Errorf("不支持平台应明确报错，得到 %v", err)
	}
}

// TestLiveParse 真实网络实测：PARSER_LIVE=1 时运行，三平台各一条公开链接。
func TestLiveParse(t *testing.T) {
	if os.Getenv("PARSER_LIVE") != "1" {
		t.Skip("设置 PARSER_LIVE=1 运行真实网络实测")
	}
	cases := []struct {
		name string
		url  string
	}{
		{"抖音", "https://www.douyin.com/video/7685989846276676267"},
		{"X", "https://x.com/NASA/status/2118378879052120359"},
		{"Instagram", "https://www.instagram.com/reel/DggJ6HXJodo/"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			result, err := Parse(ctx, tc.url)
			if err != nil {
				t.Fatalf("解析失败: %v", err)
			}
			tasks := PlanDownloads(result)
			t.Logf("平台=%s 类型=%s 标题=%q 作者=%q 文件数=%d 首文件=%s",
				result.Platform, result.MediaType, result.Title, result.Author, len(tasks), tasks[0].Name)
			if len(tasks) == 0 || tasks[0].URL == "" {
				t.Fatalf("无可下载文件: %+v", result)
			}
		})
	}
}
