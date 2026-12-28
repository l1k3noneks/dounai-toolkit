package main

// 软件内下载更新包：设置窗「立即下载」与顶部横幅「立即更新」共用。
// 走 fastdl：直连/本地代理车道竞速、支持 Range 时分片并行、
// 断点续传；按钮文字实时显示百分比；
// 下完校验 SHA256，提示解压覆盖并可打开所在文件夹。
// 清单 download_url 必须是直达文件链接（Drive 文件链接会自动转
// uc?export=download；Drive 文件夹链接无法直下，退回浏览器打开）。

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"ncmconverter/fastdl"
)

// directDownloadURL 把清单链接转成可直下 URL。ok=false 表示只能
// 浏览器打开（如 Drive 文件夹页）。
func directDownloadURL(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	if strings.Contains(raw, "drive.google.com/file/d/") {
		rest := strings.SplitN(raw, "/file/d/", 2)[1]
		id := strings.SplitN(rest, "/", 2)[0]
		if id != "" {
			return "https://drive.google.com/uc?export=download&id=" + id, true
		}
	}
	if strings.Contains(raw, "drive.google.com/drive/folders/") {
		return "", false
	}
	if u, err := url.Parse(raw); err == nil &&
		(u.Scheme == "http" || u.Scheme == "https") {
		return raw, true
	}
	return "", false
}

func updateDownloadDir(a *App) string {
	if home, err := os.UserHomeDir(); err == nil {
		dl := filepath.Join(home, "Downloads")
		if st, err := os.Stat(dl); err == nil && st.IsDir() {
			return dl
		}
	}
	if a.cacheDir != "" {
		return a.cacheDir
	}
	if exe, err := os.Executable(); err == nil {
		return filepath.Dir(exe)
	}
	return "."
}

// looksLikeManifestURL 清单 download_url 误指 update.json 本身时
// （v2.2.18 Cloudflare 清单事故：旧版把清单 JSON 当更新包下载，
// SHA 必然不一致），识别后先抓真清单再下分片。
func looksLikeManifestURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	return strings.HasSuffix(strings.ToLower(u.Path), ".json")
}

func resolveNestedManifest(m *updateManifest) (*updateManifest, error) {
	if len(m.DownloadParts) > 0 || !looksLikeManifestURL(m.DownloadURL) {
		return m, nil
	}
	client := updateHTTPClientMode(nil, true)
	nested, err := fetchUpdateManifestFrom(client, m.DownloadURL)
	if err != nil {
		nested, err = fetchUpdateManifestFrom(updateHTTPClient(nil), m.DownloadURL)
		if err != nil {
			return nil, fmt.Errorf("更新清单指向的清单文件读取失败：%w", err)
		}
	}
	if len(nested.DownloadParts) == 0 && looksLikeManifestURL(nested.DownloadURL) {
		return nil, fmt.Errorf("更新清单配置错误（下载地址指向清单本身），请稍后再试")
	}
	return nested, nil
}

// downloadUpdatePackage 用 fastdl 下载更新包：直连与本地代理
// 车道竞速，服务端支持 Range 时分片并行，.part 断点续传；
// 下完校验 SHA256（清单有则必校），返回本地文件路径。
func (a *App) downloadUpdatePackage(m *updateManifest,
	progress func(pct int, speedBps float64)) (string, error) {
	resolved, rerr := resolveNestedManifest(m)
	if rerr != nil {
		return "", rerr
	}
	m = resolved
	name := "豆奶Toolkit" + m.Version + "修复exe.zip"
	dest := filepath.Join(updateDownloadDir(a), name)
	if len(m.DownloadParts) > 0 {
		return a.downloadUpdateParts(m, dest, progress)
	}
	rawURL, ok := directDownloadURL(m.DownloadURL)
	if !ok {
		return "", fmt.Errorf("更新链接不是直达文件链接，无法软件内下载")
	}
	sess, err := fastdl.NewSession(context.Background(), []string{rawURL},
		fastdl.Options{
			UserAgent: appName + "/" + appVersion,
			RejectContentType: func(ct string) bool {
				return strings.Contains(ct, "text/html") || strings.Contains(ct, "application/json")
			},
		})
	if err == nil {
		err = sess.DownloadFile(context.Background(), dest, 0, "",
			func(p fastdl.Progress) {
				if progress != nil {
					progress(int(p.Percent+0.5), p.SpeedBps)
				}
			})
	}
	if err != nil {
		return "", fmt.Errorf("更新包下载失败（已自动试过本地代理）。"+
			"请确认网络/代理软件开启后重试。\n（技术细节：%v）", err)
	}
	if want := strings.ToLower(strings.TrimSpace(m.SHA256)); want != "" {
		f, ferr := os.Open(dest)
		if ferr != nil {
			return "", ferr
		}
		h := sha256.New()
		_, _ = io.Copy(h, f)
		_ = f.Close()
		if got := hex.EncodeToString(h.Sum(nil)); got != want {
			_ = os.Remove(dest)
			return "", fmt.Errorf("更新包校验失败（SHA256 不一致），已删除，请重新下载")
		}
	}
	return dest, nil
}

// startUpdateDownload 启动软件内下载：横幅与设置窗按钮文字实时
// 显示百分比；完成提示覆盖方式并可打开所在文件夹。
func (a *App) startUpdateDownload(m *updateManifest) {
	if m == nil || a.updateDownloading {
		return
	}
	if len(m.DownloadParts) == 0 {
		if _, ok := directDownloadURL(m.DownloadURL); !ok {
			// 文件夹页等无法直下：退回浏览器打开（旧行为）
			if m.DownloadURL != "" {
				_ = exec.Command("rundll32", "url.dll,FileProtocolHandler",
					m.DownloadURL).Start()
			}
			return
		}
	}
	a.updateDownloading = true
	a.updateDownloadPct = 0
	a.updateDownloadBps = 0
	a.refreshUpdateDownloadUI()
	go func() {
		path, err := a.downloadUpdatePackage(m, func(pct int, speedBps float64) {
			a.mw.Synchronize(func() {
				a.updateDownloadPct = pct
				a.updateDownloadBps = speedBps
				a.refreshUpdateDownloadUI()
			})
		})
		a.mw.Synchronize(func() {
			a.updateDownloading = false
			a.updateDownloadPct = 0
			a.updateDownloadBps = 0
			a.refreshUpdateDownloadUI()
			if err != nil {
				showDarkMsgBox(a.settingsOwner(), "下载更新失败",
					err.Error(), 0)
				return
			}
			a.updatePhase = "替换中…"
			a.refreshUpdateDownloadUI()
			msg := fmt.Sprintf("更新包已下载并校验通过：\n%s\n\n"+
				"点「立即重启更新」将自动替换旧版并重新打开 %s"+
				"（旧版会先备份，替换失败自动回滚）。", path, m.Version)
			if showDarkChoice(a.settingsOwner(), "更新包下载完成", msg,
				"立即重启更新", "稍后") {
				if err := a.applyUpdateAndRestart(path); err != nil {
					a.updatePhase = ""
					a.refreshUpdateDownloadUI()
					showDarkMsgBox(a.settingsOwner(), "自动更新失败",
						err.Error()+"\n\n更新包还在："+path+
							"\n可手动解压覆盖 exe。", 0)
				}
			} else {
				a.updatePhase = ""
				a.refreshUpdateDownloadUI()
			}
		})
	}()
}

// refreshUpdateDownloadUI 同步横幅与设置窗的下载百分比文字。
func (a *App) refreshUpdateDownloadUI() {
	if a.updateBanner != nil {
		a.updateBanner.Invalidate()
	}
	if a.settingsDlg != nil {
		a.settingsDlg.invalidate()
	}
}

// updateDownloadLabel 下载中按钮文字只显示百分比（如「37%」），
// 不带速度等附加文字，避免窄按钮截断（真机横幅按钮曾显示成
// 「中 75% · 0.4…」被切掉）。
func (a *App) updateDownloadLabel(idle string) string {
	if a.updatePhase != "" {
		return a.updatePhase
	}
	if a.updateDownloading {
		return fmt.Sprintf("%d%%", a.updateDownloadPct)
	}
	return idle
}

// extractUpdateExe 从更新小包解出 exe 到暂存目录（只取 exe，
// 防路径穿越：只用文件名）。
func extractUpdateExe(zipPath, stagingDir string) (string, error) {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", fmt.Errorf("更新包解压失败：%w", err)
	}
	defer r.Close()
	for _, f := range r.File {
		if !strings.HasSuffix(strings.ToLower(f.Name), ".exe") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return "", err
		}
		defer rc.Close()
		if err := os.MkdirAll(stagingDir, 0o755); err != nil {
			return "", err
		}
		dest := filepath.Join(stagingDir, filepath.Base(f.Name))
		out, err := os.Create(dest)
		if err != nil {
			return "", err
		}
		_, copyErr := io.Copy(out, io.LimitReader(rc, 512<<20))
		closeErr := out.Close()
		if copyErr != nil {
			return "", copyErr
		}
		if closeErr != nil {
			return "", closeErr
		}
		return dest, nil
	}
	return "", fmt.Errorf("更新包里没有 exe 文件")
}

// buildUpdateScript 生成替换脚本：等当前进程退出→旧 exe 改名
// 备份→新 exe 覆盖→失败回滚旧版并弹窗明说→重启软件→自删。
// 脚本纯 ASCII，中文路径全部经命令行参数传入（%~1=PID
// %~2=当前exe %~3=新exe %~4=暂存目录）：bat 文件若含 UTF-8
// 中文，cmd 按系统 ANSI 读取会乱码，替换失败回滚旧版，
// 表现为覆盖更新后版本号不变（真机 v2.2.6 根因）。
func buildUpdateScript() string {
	return `@echo off
setlocal
set "PID=%~1"
set "CUR=%~2"
set "NEW=%~3"
set "STAGE=%~4"
set "BAK=%CUR%.bak"
:waitloop
tasklist /FI "PID eq %PID%" 2>nul | find "%PID%" >nul
if not errorlevel 1 (
  ping -n 2 127.0.0.1 >nul
  goto waitloop
)
if exist "%BAK%" del /f /q "%BAK%"
move /y "%CUR%" "%BAK%" >nul
copy /y "%NEW%" "%CUR%" >nul
if errorlevel 1 goto rollback
if not exist "%CUR%" goto rollback
del /f /q "%BAK%"
start "" "%CUR%"
rmdir /s /q "%STAGE%"
del "%~f0"
exit /b 0
:rollback
if exist "%CUR%" del /f /q "%CUR%"
if exist "%BAK%" move /y "%BAK%" "%CUR%" >nul
start "" "%CUR%"
powershell -NoProfile -Command "Add-Type -AssemblyName PresentationFramework; [System.Windows.MessageBox]::Show('Update failed and was rolled back to the old version. The update package is still in Downloads; unzip it and overwrite the exe manually.','DounaiToolkit update failed')"
rmdir /s /q "%STAGE%"
del "%~f0"
exit /b 1
`
}

// applyUpdateAndRestart 解压→写脚本→启动脚本→退出本进程，
// 脚本等进程退出后替换并重启。失败时不退出、明说原因。
func (a *App) applyUpdateAndRestart(zipPath string) error {
	currentExe, err := os.Executable()
	if err != nil {
		return err
	}
	staging := filepath.Join(os.TempDir(), "dounai-toolkit-update")
	_ = os.RemoveAll(staging)
	newExe, err := extractUpdateExe(zipPath, staging)
	if err != nil {
		return err
	}
	script := filepath.Join(staging, "apply-update.bat")
	content := buildUpdateScript()
	if err := os.WriteFile(script, []byte(content), 0o644); err != nil {
		return err
	}
	cmd := exec.Command("cmd", "/c", script,
		fmt.Sprint(os.Getpid()), currentExe, newExe, staging)
	hideWindowCmd(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("更新脚本启动失败：%w", err)
	}
	a.updatePhase = "重启中…"
	a.refreshUpdateDownloadUI()
	if a.settingsDlg != nil && a.settingsDlg.dlg != nil {
		a.settingsDlg.dlg.Close(0)
	}
	a.forceQuit = true
	a.mw.Close()
	return nil
}

// downloadUpdateParts 逐片下载 Gitee 分片小包并拼接，整包
// SHA256 校验（清单有则必校）。进度按片数折算百分比。
func (a *App) downloadUpdatePartsOnce(m *updateManifest, dest string,
	progress func(pct int, speedBps float64)) (string, error) {
	tmp := dest + ".parts"
	f, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	for i, partURL := range m.DownloadParts {
		partDest := fmt.Sprintf("%s.part%02d", dest, i)
		_ = os.Remove(partDest + ".part")
		_ = os.Remove(partDest + ".part.state")
		sess, serr := fastdl.NewSession(context.Background(), []string{partURL},
			fastdl.Options{
				UserAgent: appName + "/" + appVersion,
				RejectContentType: func(ct string) bool {
					return strings.Contains(ct, "text/html") || strings.Contains(ct, "application/json")
				},
			})
		if serr == nil {
			serr = sess.DownloadFile(context.Background(), partDest, 0, "",
				func(p fastdl.Progress) {
					if progress != nil {
						overall := (float64(i) + p.Percent/100) / float64(len(m.DownloadParts)) * 100
						progress(int(overall+0.5), p.SpeedBps)
					}
				})
		}
		if serr != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
			return "", fmt.Errorf("更新包分片 %d/%d 下载失败。请确认网络正常后重试。\n（技术细节：%v）",
				i+1, len(m.DownloadParts), serr)
		}
		pf, perr := os.Open(partDest)
		if perr != nil {
			_ = f.Close()
			return "", perr
		}
		_, cerr := io.Copy(f, pf)
		_ = pf.Close()
		_ = os.Remove(partDest)
		if cerr != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
			return "", cerr
		}
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if want := strings.ToLower(strings.TrimSpace(m.SHA256)); want != "" {
		data, rerr := os.ReadFile(tmp)
		if rerr != nil {
			return "", rerr
		}
		if got := hex.EncodeToString(sha256sum(data)); got != want {
			_ = os.Remove(tmp)
			return "", fmt.Errorf("更新包校验失败（SHA256 不一致），已删除，请重新下载")
		}
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(dest)
		if err := os.Rename(tmp, dest); err != nil {
			return "", err
		}
	}
	return dest, nil
}

func sha256sum(data []byte) []byte {
	h := sha256.Sum256(data)
	return h[:]
}

// downloadUpdateParts 分片拼接；SHA 不一致时清残片整批重下一次，
// 防单片残缺/旧 .part 续传污染导致反复校验失败。
func (a *App) downloadUpdateParts(m *updateManifest, dest string,
	progress func(pct int, speedBps float64)) (string, error) {
	path, err := a.downloadUpdatePartsOnce(m, dest, progress)
	if err == nil || !strings.Contains(err.Error(), "SHA256 不一致") {
		return path, err
	}
	for i := range m.DownloadParts {
		partDest := fmt.Sprintf("%s.part%02d", dest, i)
		_ = os.Remove(partDest)
		_ = os.Remove(partDest + ".part")
		_ = os.Remove(partDest + ".part.state")
	}
	return a.downloadUpdatePartsOnce(m, dest, progress)
}
