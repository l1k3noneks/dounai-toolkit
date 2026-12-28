package main

import (
	"archive/zip"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestCompareVersion(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"v2.2.6", "v2.2.5", 1},
		{"v2.2.4", "v2.2.4", 0},
		{"2.2.4", "v2.2.4", 0},
		{"v2.3.0", "v2.2.10", 1},
		{"v2.2.10", "v2.2.10", 1}, // 数字比较，不是字符串
		{"v2.2.5", "v2.2.6", -1},
		{"v3", "v2.9.9", 1},
		{"v2.2", "v2.2.0", 0},
		{"", "v2.2.4", 0}, // 解析不了不误报
		{"abc", "v2.2.4", 0},
	}
	for _, c := range cases {
		if got := compareVersion(c.a, c.b); got != c.want {
			t.Errorf("compareVersion(%q,%q)=%d want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestUpdateManifestParse(t *testing.T) {
	var m updateManifest
	err := json.Unmarshal([]byte(`{"version":"v2.2.5","notes":"修复","download_url":"https://example.com/x.zip","sha256":"abc"}`), &m)
	if err != nil {
		t.Fatal(err)
	}
	if m.Version != "v9.9.9" || m.DownloadURL == "" || m.SHA256 != "abc" {
		t.Fatalf("manifest parse wrong: %+v", m)
	}
	if compareVersion(m.Version, appVersion) <= 0 {
		t.Fatalf("v9.9.9 should be newer than %s", appVersion)
	}
}

func TestUpdateBannerGeomAndText(t *testing.T) {
	text, upd, closeBtn := updateBannerGeom(1024, updateBannerH)
	// 叉号最右、立即更新紧贴叉号左侧、文字不与按钮重叠
	if closeBtn.X+closeBtn.Width > 1024-8 || upd.X+upd.Width >= closeBtn.X {
		t.Fatalf("按钮布局 upd=%v close=%v", upd, closeBtn)
	}
	if text.X+text.Width > upd.X {
		t.Fatalf("文字与按钮重叠 text=%v upd=%v", text, upd)
	}
	m := &updateManifest{Version: "v9.9.9", Notes: "修复  甲\n乙"}
	got := updateBannerText(m)
	if got != "发现新版本 v9.9.9（当前 "+appVersion+"）— 修复 甲 乙" {
		t.Fatalf("横幅文案=%q", got)
	}
	// 关闭后本次启动自动检查不再弹，手动检查可再弹
	a := &App{}
	a.update.dismissedVersion = "v9.9.9"
	if !a.updateBannerSuppressed(m, false) {
		t.Fatal("自动检查应抑制已关闭版本")
	}
	if a.updateBannerSuppressed(m, true) {
		t.Fatal("手动检查应允许再弹")
	}
	if updateFetchTimeout != 15*1000000000 {
		t.Fatalf("更新超时应 15 秒, got %v", updateFetchTimeout)
	}
}

// TestSettingsDialogLayout 设置弹窗含全部设置项、按钮在窗内。
func TestSettingsDialogLayout(t *testing.T) {
	a := &App{}
	rows := a.settingRows()
	want := map[string]bool{}
	for _, r := range rows {
		if r.btnID != "" {
			want[r.btnID] = true
		}
	}
	got := map[string]bool{}
	max := a.settingsDialogContentH() - (settingsDlgH - settingsDlgHeader)
	for scroll := 0; scroll <= max; scroll += 60 {
		buttons, cache := a.settingsDialogLayout(settingsDlgW, settingsDlgH, scroll)
		for _, b := range buttons {
			got[b.id] = true
			if b.rect.X < 0 || b.rect.X+b.rect.Width > settingsDlgW {
				t.Fatalf("设置按钮越界 %s %v", b.id, b.rect)
			}
		}
		if cache.Width > 0 && (cache.X < 0 || cache.X+cache.Width > settingsDlgW) {
			t.Fatalf("缓存框越界 %v", cache)
		}
	}
	for id := range want {
		if !got[id] {
			t.Fatalf("设置弹窗缺设置项 %s", id)
		}
	}
}

func TestDirectDownloadURL(t *testing.T) {
	if u, ok := directDownloadURL("https://drive.google.com/file/d/ABC123/view?usp=drivesdk"); !ok ||
		u != "https://drive.google.com/uc?export=download&id=ABC123" {
		t.Fatalf("drive file -> %q %v", u, ok)
	}
	if _, ok := directDownloadURL("https://drive.google.com/drive/folders/ABC"); ok {
		t.Fatal("drive folder 不应直下")
	}
	if _, ok := directDownloadURL("https://example.com/x.zip"); !ok {
		t.Fatal("直链应可直下")
	}
}

func TestExtractUpdateExeAndScript(t *testing.T) {
	dir := t.TempDir()
	zipPath := dir + "/pkg.zip"
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, _ := zw.Create("豆奶Toolkit.exe")
	_, _ = w.Write([]byte("MZ-fake"))
	w2, _ := zw.Create("替换说明.txt")
	_, _ = w2.Write([]byte("hi"))
	_ = zw.Close()
	_ = f.Close()
	exe, err := extractUpdateExe(zipPath, dir+"/staging")
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(exe); string(data) != "MZ-fake" {
		t.Fatalf("解出内容=%q", data)
	}
	script := buildUpdateScript()
	for _, want := range []string{"PID eq %PID%", ".bak", "rollback",
		"rolled back", `start "" "%CUR%"`} {
		if !strings.Contains(script, want) {
			t.Fatalf("脚本缺 %q\n%s", want, script)
		}
	}
}

func TestAuthorNameNoOverlapNav(t *testing.T) {
	// 最后一个导航底边 288；contentH 小（矮窗口）时署名隐藏不重叠
	for _, contentH := range []int{400, 500, 530, 560, 650, 800} {
		r, ok := authorNameRect(contentH)
		if ok && r.Y < 296 {
			t.Fatalf("contentH=%d 署名 y=%d 与导航重叠", contentH, r.Y)
		}
		if ok && r.Y+16 > contentH-12-5*34 {
			t.Fatalf("contentH=%d 署名压到底部入口", contentH)
		}
	}
	if _, ok := authorNameRect(470); ok {
		t.Fatal("矮窗口应隐藏署名")
	}
	if _, ok := authorNameRect(650); !ok {
		t.Fatal("正常高度应显示署名")
	}
}

func TestUpdateBannerZeroOffsetWhenNoUpdate(t *testing.T) {
	a := &App{}
	if a.updateBannerOffsetPx() != 0 || a.updateBannerAnimating() {
		t.Fatal("无新版横幅应零占位")
	}
}

// TestVersionDisplayUnified 设置/关于/状态栏共用 appVersion，
// 设置行提示必须实时等于常量（覆盖更新后不显示旧版本）。
func TestVersionDisplayUnified(t *testing.T) {
	a := &App{}
	found := false
	for _, r := range a.settingRows() {
		if r.btnID == "checkUpdateNow" {
			found = true
			if r.hint != "当前版本 "+appVersion {
				t.Fatalf("设置版本提示=%q want 当前版本 %s", r.hint, appVersion)
			}
		}
	}
	if !found {
		t.Fatal("设置缺少检查更新行")
	}
	if appVersion != "v2.2.30" {
		t.Fatalf("appVersion=%s want v2.2.30", appVersion)
	}
}

// TestUpdateScriptASCIIOnly 更新脚本必须纯 ASCII：中文路径经
// 命令行参数传入，bat 文件本身不含中文，避免 cmd 按 ANSI
// 读取 UTF-8 脚本乱码导致替换失败回滚旧版（真机 v2.2.6
// 覆盖更新后版本不变的根因）。
func TestUpdateScriptASCIIOnly(t *testing.T) {
	script := buildUpdateScript()
	for i := 0; i < len(script); i++ {
		if script[i] > 127 {
			t.Fatalf("更新脚本含非 ASCII 字节 offset %d", i)
		}
	}
	for _, want := range []string{"%~1", "%~2", "%~3", "%~4"} {
		if !strings.Contains(script, want) {
			t.Fatalf("更新脚本缺少参数 %s", want)
		}
	}
}

// TestNavTitleStaticAfterLift 选中板块名浮起放大后完全静止：
// 动画结束 lift 恒为 1，无持续漂浮位移。
func TestNavTitleStaticAfterLift(t *testing.T) {
	for _, tt := range []float64{1, 1.5, 10, 100} {
		if got := navLift(navModeSlide, tt, true, false); got != 1 {
			t.Fatalf("navLift(t=%v)=%v want 1 静止", tt, got)
		}
		if got := navLift(navModeSlide, tt, false, true); got != 0 {
			t.Fatalf("navLift from(t=%v)=%v want 0", tt, got)
		}
	}
}

// TestUpdateManifestSourcesGiteeFirst 更新源优先 Gitee 国内直连，
// Cloudflare 兜底（中国用户不开 VPN 也能更新）。
func TestUpdateManifestSourcesGiteeFirst(t *testing.T) {
	if len(updateManifestSources) != 2 ||
		updateManifestSources[0] != updateManifestGiteeURL ||
		updateManifestSources[1] != updateManifestCloudflareURL {
		t.Fatalf("更新源顺序错误: %v", updateManifestSources)
	}
	if !strings.HasPrefix(updateManifestGiteeURL, "https://gitee.com/Noneks217/dounai-toolkit-update/raw/") {
		t.Fatalf("Gitee 清单地址错误: %s", updateManifestGiteeURL)
	}
}

func TestLooksLikeManifestURL(t *testing.T) {
	if !looksLikeManifestURL("https://gitee.com/Noneks217/dounai-toolkit-update/raw/master/update.json") {
		t.Fatal("update.json 应识别为清单")
	}
	if looksLikeManifestURL("https://example.com/x.zip") {
		t.Fatal("zip 不应识别为清单")
	}
}

// TestUpdateDownloadLabelOnlyPercent 下载中按钮只显示百分比，
// 不带「下载中」与速度，避免窄按钮截断（真机横幅曾切成「中 75% · 0.4…」）。
func TestUpdateDownloadLabelOnlyPercent(t *testing.T) {
	a := &App{updateDownloading: true, updateDownloadPct: 75, updateDownloadBps: 400 * 1024}
	if got := a.updateDownloadLabel("立即更新"); got != "75%" {
		t.Fatalf("下载中标签=%q want 75%%", got)
	}
	a.updateDownloading = false
	if got := a.updateDownloadLabel("立即更新"); got != "立即更新" {
		t.Fatalf("空闲标签=%q", got)
	}
}

// TestUpdateStatusText 设置窗绿色状态字文案：有新版「检测到
// 新版本 vX」，无新版「当前已是最新版本」。
func TestUpdateStatusText(t *testing.T) {
	if got := updateStatusForManifest(&updateManifest{Version: "v9.9.9"}); got != "检测到新版本 v9.9.9" {
		t.Fatalf("新版状态字=%q", got)
	}
	if got := updateStatusForManifest(&updateManifest{Version: appVersion}); got != "当前已是最新版本" {
		t.Fatalf("最新状态字=%q", got)
	}
	a := &App{}
	a.update.status = updateStatusLatest
	for _, r := range a.settingRows() {
		if r.btnID == "checkUpdateNow" && r.status != updateStatusLatest {
			t.Fatalf("设置行状态字=%q want %q", r.status, updateStatusLatest)
		}
	}
}

// TestSettingStatusNoOverlap 绿色状态字在检查更新按钮左侧，
// 与按钮、左侧标签/提示区恒留间隔，各种内容宽都不重叠。
func TestSettingStatusNoOverlap(t *testing.T) {
	for _, status := range []string{"当前已是最新版本", "检测到新版本 v2.2.29"} {
		row := settingRow{label: "检查更新", hint: "当前版本 " + appVersion,
			status: status, btnID: "checkUpdateNow"}
		for _, cw := range []int{504, 636, 724, 900} {
			x, y := 28, 100
			sr := settingStatusRect(x, cw, y, row)
			btnX := x + cw - setBtnW
			if sr.Width <= 0 {
				t.Fatalf("cw=%d 状态字零宽", cw)
			}
			if sr.X+sr.Width+setStatusGap != btnX {
				t.Fatalf("cw=%d 状态字右边缘=%d 按钮左=%d 应留 %d 间隔",
					cw, sr.X+sr.Width, btnX, setStatusGap)
			}
			if labelW := settingLabelW(cw, row); x+labelW+setStatusGap > sr.X {
				t.Fatalf("cw=%d 标签区右=%d 压状态字左=%d", cw, x+labelW, sr.X)
			}
			if sr.Y != y+2 || sr.Height != 28 {
				t.Fatalf("cw=%d 状态字纵向与按钮不对齐: %+v", cw, sr)
			}
		}
	}
	// 无状态不占位，标签宽恢复整区。
	row := settingRow{btnID: "checkUpdateNow"}
	if sr := settingStatusRect(28, 724, 0, row); sr.Width != 0 {
		t.Fatalf("无状态应零宽: %+v", sr)
	}
	if got, want := settingLabelW(724, row), 724-setBtnW-setStatusGap; got != want {
		t.Fatalf("无状态标签宽=%d want %d", got, want)
	}
}
