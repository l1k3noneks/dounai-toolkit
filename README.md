# 豆奶Toolkit

作者：Noneks

豆奶Toolkit 是一款 Windows 本地工具集（Go 编写，黑红主题界面），包含五大板块：

- **音乐转换**：网易云 `.ncm` 转 MP3/FLAC，专辑封面、歌名、歌手直接写进音乐文件，资源管理器里直接显示封面。
- **视频解析**：抖音 / X / Instagram 公开作品解析下载（视频、图集、抖音实况图），本机直连各平台公开接口，无自建服务器、无需登录。
- **人声分离**：AI 分离人声/伴奏（UVR 系列模型，ONNX Runtime DirectML GPU 加速，CPU 自动回退）。
- **视频压缩**：FFmpeg 编码，预设/质量/尺寸/旋转翻转/FPS/格式，硬件编码优先（NVENC/QSV/AMF）。
- **视频补帧**：RIFE ncnn Vulkan 补帧到 30/60/120/指定帧率，含一键去除重复帧（动画一拍二/一拍三）、转场识别防鬼影。

转换、分离、压缩、补帧全部在本机完成，不上传文件。

详细操作见 [使用说明.txt](使用说明.txt)。

## 架构

`豆奶Toolkit.exe` 本体是调度器（界面、任务队列、进度、日志），具体处理由安装目录下 `engines/` 与 `models/` 里的独立引擎和模型完成：

- `engines/ffmpeg.exe`、`ffprobe.exe`：音视频编解码（命令行调用）
- `engines/separator.py` + `engines/python/`：人声分离（Python + ONNX Runtime DirectML + NumPy）
- `engines/rife/`：视频补帧引擎与模型（首次补帧时按需下载，约 17 MB）
- `models/vocal-separation/`：人声分离模型（`.onnx`，下拉自动扫描此目录）

> 本仓库只包含源码，**不包含大模型与引擎二进制**（人声分离模型、FFmpeg、Python 运行时等体积过大，请按下方说明自行准备或使用官方安装包）。

## 从源码构建

环境：Windows + Go 1.23+。

构建前需要自行放入 `assets/` 下的二进制资源（仓库未包含，见 [assets/README.md](assets/README.md)）：

- `assets/dounai-logo.png`（主界面 Logo，`go:embed`）
- `assets/dounai-tray.png`（托盘图标，`go:embed`）
- `assets/zanshang.jpg`（赞赏码图片，`go:embed`；请换成你自己的）
- `assets/dounai.ico`（程序/安装包图标）

```powershell
go build -ldflags="-H windowsgui -s -w" -o 豆奶Toolkit.exe .
```

运行还需要同目录下的 `engines/` 与 `models/`（见上）。人声分离的调度脚本源码在 `engines-src/separator.py`。

安装包脚本（NSIS）在 `installer/dounai-toolkit.nsi`。

软件内检查更新的清单 Worker 源码在 `update-worker/`（Cloudflare Workers）。

## 解析声明

解析声明：本软件的视频解析功能仅用于解析用户本人有权访问的公开内容，供个人学习、研究与备份使用。请尊重原作者的著作权及各平台规则，不得将解析所得内容用于商业用途、二次分发或侵犯他人权益的行为；涉及付费、私密或受限内容，本软件不提供绕过手段。因使用本功能产生的任何后果由使用者自行承担，与作者无关。如权利方认为内容不应被解析，请联系作者处理。

## 第三方致谢

感谢以下开源项目与作者，豆奶Toolkit 站在他们的肩膀上：

- Ultimate Vocal Remover（UVR）项目及人声分离模型作者：Kimberley Jensen（Kim_Vocal_2、MelBand RoFormer）、Anjok07、aufr33 等；MDX-Net 架构 by KUIELab，RoFormer 架构 by lucidrains。模型权重按各自许可使用，仓库不附带模型文件。
- ONNX Runtime 与 DirectML：Microsoft，MIT 许可。
- Python：Python Software Foundation，PSF License；NumPy：BSD 许可。
- FFmpeg：FFmpeg 项目及各组件作者。官方安装包随附的 ffmpeg/ffprobe 为 BtbN/FFmpeg-Builds 提供的 Windows x64 GPL 构建，按 GPLv3 发布（源码：https://ffmpeg.org 、https://github.com/BtbN/FFmpeg-Builds）。
- RIFE 视频补帧：模型权重来自 hzwer/RIFE 项目；推理引擎 rife-ncnn-vulkan 为 nihui 原作、TNTwise 维护分支（MIT 许可，首次补帧时从其官方发布包按需抽取下载并校验哈希）；推理框架 ncnn 为 Tencent 出品，BSD-3-Clause 许可。
- Go 界面库 lxn/walk 与 lxn/win：BSD 许可。
- 界面布局灵感参考了 ALH Pro 等同类工具的产品设计（仅借鉴结构与交互思路，未使用其代码与素材）。

## 赞赏作者

赞赏全凭自愿,只是想表达对作者的一份心意与鼓励,与软件本身无关,这并非交易,也没有任何回报承诺。谢谢你愿为这份心意停留。

若你尚未满 18 岁,可在取得监护人同意后再考虑,感谢理解。

## 许可

本仓库源码以 MIT 许可发布，见 [LICENSE](LICENSE)。第三方组件与模型按各自许可，见上方致谢。
