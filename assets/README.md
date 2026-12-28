# assets

构建前把以下二进制资源放到本目录（仓库不包含这些文件）：

- `dounai-logo.png`：主界面 Logo（`main.go` 以 `go:embed` 嵌入）
- `dounai-tray.png`：系统托盘图标（`tray.go` 以 `go:embed` 嵌入，透明背景）
- `zanshang.jpg`：赞赏作者弹窗图片（`main.go` 以 `go:embed` 嵌入；请使用你自己的赞赏码，不要冒用作者的）
- `dounai.ico`：程序与安装包图标（NSIS 脚本引用）
