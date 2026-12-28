package interp

// RIFE 引擎按需下载：官方 windows.zip 有 827MB（全部模型），
// 不能整包下。这里用 HTTP Range 只抽需要的条目（exe + dll +
// 选中的模型，压缩后约 12MB）：先取 zip 尾部中央目录定位条目，
// 再 Range 下载该条目的压缩数据、解压、SHA-256 钉死校验后落盘
// 到 engines/rife/。下载走 fastdl：多源竞速探测（官方/镜像 ×
// 直连/本地代理）、条目分片并行、组件并行、停滞快速换源；
// 中央目录只取一次（旧版每个组件重复 HEAD+尾部+目录 4 个串行
// 请求）。校验不通过绝不启用。版本钉死 TNTwise/rife-ncnn-vulkan
// 20250112（MIT）。

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ncmconverter/fastdl"
)

const rifeVersion = "20250112"

// rifeZipURLs 官方包多源（与 cloudflared 相同的镜像顺序）。
var rifeZipURLs = []string{
	"https://github.com/TNTwise/rife-ncnn-vulkan/releases/download/20250112/windows.zip",
	"https://gh-proxy.com/https://github.com/TNTwise/rife-ncnn-vulkan/releases/download/20250112/windows.zip",
	"https://ghproxy.net/https://github.com/TNTwise/rife-ncnn-vulkan/releases/download/20250112/windows.zip",
	"https://ghfast.top/https://github.com/TNTwise/rife-ncnn-vulkan/releases/download/20250112/windows.zip",
	"https://mirror.ghproxy.com/https://github.com/TNTwise/rife-ncnn-vulkan/releases/download/20250112/windows.zip",
}

const rifeZipPrefix = "rife-ncnn-vulkan-refs/heads/master-windows/"

// component 一个要从 zip 抽取落盘的文件（哈希为解压后内容）。
type component struct {
	entry string // zip 内条目名（不含前缀）
	dest  string // 相对 exe 目录的落盘路径
	size  int64
	sha   string
	desc  string
}

var (
	compExe = component{"rife-ncnn-vulkan.exe", "engines/rife/rife-ncnn-vulkan.exe",
		7242752, "ddee627a5342e6ac4456625921b8d5ff52c2b459102c1c220106623ae358725a", "补帧引擎"}
	compDLL = component{"vcomp140.dll", "engines/rife/vcomp140.dll",
		192104, "036b9b3f7ece8dfd48aeccd77113721c5305043aaa9c64d1e72812252727aa7c", "引擎运行时"}
	compModels = map[string][]component{
		"rife-v4.13": {
			{"rife-v4.13/flownet.bin", "engines/rife/rife-v4.13/flownet.bin",
				10793232, "13eb233518820d3660f56ea8c54b1386a53998873f2f7dd54894e0ebe210cd3d", "v4.13 模型"},
			{"rife-v4.13/flownet.param", "engines/rife/rife-v4.13/flownet.param",
				25232, "fb374599850efb682173250162446406fe6193a28ba4f8bd35676d257e05cc3d", "v4.13 模型参数"},
		},
		"rife-v4.6": {
			{"rife-v4.6/flownet.bin", "engines/rife/rife-v4.6/flownet.bin",
				10614320, "f334ed2260149ce0188a6dcf049844e8b0cdd912e01cbcfb63553157d2508958", "v4.6 模型"},
			{"rife-v4.6/flownet.param", "engines/rife/rife-v4.6/flownet.param",
				16749, "28df14d57a225725ee5386f52eba422488450d37c9f40800ed4f62e8ba846692", "v4.6 模型参数"},
		},
	}
)

// NoticeText 随引擎落盘的第三方许可说明（MIT 要求保留版权声明）。
const NoticeText = "RIFE ncnn Vulkan " + rifeVersion + "（视频补帧引擎，按需下载）\n" +
	"来源：https://github.com/TNTwise/rife-ncnn-vulkan （nihui 原作的维护分支）\n" +
	"许可：MIT License\n\n" +
	"The MIT License (MIT)\n\n" +
	"Copyright (c) 2020 nihui\n\n" +
	"Permission is hereby granted, free of charge, to any person obtaining a copy\n" +
	"of this software and associated documentation files (the \"Software\"), to deal\n" +
	"in the Software without restriction, including without limitation the rights\n" +
	"to use, copy, modify, merge, publish, distribute, sublicense, and/or sell\n" +
	"copies of the Software, and to permit persons to whom the Software is\n" +
	"furnished to do so, subject to the following conditions:\n\n" +
	"The above copyright notice and this permission notice shall be included in all\n" +
	"copies or substantial portions of the Software.\n\n" +
	"THE SOFTWARE IS PROVIDED \"AS IS\", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR\n" +
	"IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,\n" +
	"FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE\n" +
	"AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER\n" +
	"LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,\n" +
	"OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE\n" +
	"SOFTWARE.\n\n" +
	"推理框架 ncnn（Tencent，BSD-3-Clause）；vcomp140.dll 为 Microsoft Visual C++\n" +
	"OpenMP 运行时，随官方包分发。RIFE 模型权重来自 hzwer/RIFE 项目。\n"

// EngineDir engines/rife 目录（exe 目录相对）。
func EngineDir(baseDir string) string {
	return filepath.Join(baseDir, "engines", "rife")
}

// ExePath 补帧引擎 exe 路径。
func ExePath(baseDir string) string {
	return filepath.Join(EngineDir(baseDir), "rife-ncnn-vulkan.exe")
}

// ModelDir 模型目录路径。
func ModelDir(baseDir string, m Model) string {
	return filepath.Join(EngineDir(baseDir), m.Dir)
}

func componentsFor(m Model) []component {
	return append([]component{compExe, compDLL}, compModels[m.Dir]...)
}

func (c component) installed(baseDir string) bool {
	path := filepath.Join(baseDir, filepath.FromSlash(c.dest))
	info, err := os.Stat(path)
	if err != nil || info.Size() != c.size {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false
	}
	return strings.EqualFold(hex.EncodeToString(h.Sum(nil)), c.sha)
}

// Ready 引擎+模型是否已就绪（大小+哈希全校验）。
func Ready(baseDir string, m Model) bool {
	for _, c := range componentsFor(m) {
		if !c.installed(baseDir) {
			return false
		}
	}
	return true
}

// DownloadProgress 下载进度（按解压后字节计的近似百分比，
// 速度为压缩数据实际吞吐）。
type DownloadProgress struct {
	Desc       string
	Percent    float64 // 0..100 整体
	SpeedBps   float64
	Downloaded int64 // 近似已下载（解压后口径）
	Total      int64
	Source     int // 当前最快源序号（0 起）
	Lanes      int // 并行车道数，>1 为多源并行
}

// EnsureEngine 确保引擎与所选模型就绪：缺什么下什么（只抽缺的
// 条目），多源竞速+分片并行+组件并行，哈希校验后落盘，并写
// NOTICE。已就绪直接返回。
func EnsureEngine(ctx context.Context, baseDir string, m Model,
	logf func(string, ...interface{}), progress func(DownloadProgress)) error {
	var missing []component
	var total int64
	for _, c := range componentsFor(m) {
		if !c.installed(baseDir) {
			missing = append(missing, c)
			total += c.size
		}
	}
	if len(missing) == 0 {
		return nil
	}
	if logf != nil {
		logf("补帧引擎未就绪，开始按需下载（约 %.0f MB，只抽引擎与 %s 模型，不下整个 827MB 官方包）",
			float64(total)/1048576, m.Label)
	}
	sess, err := fastdl.NewSession(ctx, rifeZipURLs, fastdl.Options{})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("补帧引擎下载失败：%w（可检查网络后重试；手动把官方包解压到 engines/rife/ 也可）", err)
	}
	dir, err := openZipDir(ctx, sess)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("补帧引擎下载失败：%w（可检查网络后重试；手动把官方包解压到 engines/rife/ 也可）", err)
	}
	// 先全部对清单：条目缺失/大小不符直接失败，不浪费下载
	for _, c := range missing {
		entry, ok := dir.entries[rifeZipPrefix+c.entry]
		if !ok {
			return fmt.Errorf("补帧引擎下载失败：远程 zip 里找不到条目 %s", c.entry)
		}
		if entry.usize != c.size {
			return fmt.Errorf("补帧引擎下载失败：条目大小与清单不符（%d ≠ %d），源不可信",
				entry.usize, c.size)
		}
	}

	agg := &progressAgg{total: total, progress: progress,
		frac: make([]float64, len(missing)), comps: missing,
		compDone: make([]int64, len(missing)), lastAt: time.Now()}
	var logMu sync.Mutex
	logSafe := func(f string, args ...interface{}) {
		if logf != nil {
			logMu.Lock()
			logf(f, args...)
			logMu.Unlock()
		}
	}
	var wg sync.WaitGroup
	errs := make([]error, len(missing))
	for i, c := range missing {
		wg.Add(1)
		go func(i int, c component) {
			defer wg.Done()
			errs[i] = downloadComponent(ctx, sess, dir, baseDir, c,
				func(p fastdl.Progress) { agg.update(i, p) })
			if errs[i] == nil {
				agg.finish(i)
				logSafe("已下载%s（哈希校验通过）", c.desc)
			}
		}(i, c)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("补帧引擎下载失败：%w（可检查网络后重试；手动把官方包解压到 engines/rife/ 也可）", err)
		}
	}
	_ = os.WriteFile(filepath.Join(EngineDir(baseDir), "NOTICE.txt"), []byte(NoticeText), 0644)
	if !Ready(baseDir, m) {
		return fmt.Errorf("补帧引擎下载后校验仍不通过，请重试")
	}
	return nil
}

// progressAgg 多组件并行进度聚合：百分比按解压后口径加权，
// 速度按压缩字节实际吞吐平滑，回调串行化。
type progressAgg struct {
	mu       sync.Mutex
	comps    []component
	frac     []float64 // 每组件压缩数据完成比例
	compDone []int64   // 每组件已下压缩字节（算速度）
	total    int64
	progress func(DownloadProgress)
	speed    float64
	lastAt   time.Time
	lastGot  int64
	lastRep  time.Time
	lastSrc  int
	lastLane int
}

func (a *progressAgg) update(i int, p fastdl.Progress) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p.Total > 0 {
		a.frac[i] = float64(p.Downloaded) / float64(p.Total)
	}
	if p.Downloaded > a.compDone[i] {
		a.compDone[i] = p.Downloaded
	}
	a.lastSrc, a.lastLane = p.SourceIdx, p.Lanes
	a.reportLocked(a.comps[i].desc, p.SourceIdx, p.Lanes, false)
}

func (a *progressAgg) finish(i int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.frac[i] = 1
	a.reportLocked(a.comps[i].desc, a.lastSrc, a.lastLane, true)
}

func (a *progressAgg) reportLocked(desc string, source, lanes int, force bool) {
	if a.progress == nil {
		return
	}
	now := time.Now()
	if !force && now.Sub(a.lastRep) < 200*time.Millisecond {
		return
	}
	var gotComp int64
	for _, n := range a.compDone {
		gotComp += n
	}
	if dt := now.Sub(a.lastAt).Seconds(); dt >= 0.1 {
		inst := float64(gotComp-a.lastGot) / dt
		if a.speed == 0 {
			a.speed = inst
		} else {
			a.speed = 0.65*a.speed + 0.35*inst
		}
		a.lastAt = now
		a.lastGot = gotComp
	}
	a.lastRep = now
	var doneApprox float64
	for i, c := range a.comps {
		doneApprox += a.frac[i] * float64(c.size)
	}
	pct := 0.0
	if a.total > 0 {
		pct = doneApprox / float64(a.total) * 100
		if pct > 100 {
			pct = 100
		}
	}
	a.progress(DownloadProgress{
		Desc: desc, Percent: pct, SpeedBps: a.speed,
		Downloaded: int64(doneApprox), Total: a.total,
		Source: source, Lanes: lanes,
	})
}

// downloadComponent 抽取单个条目并落盘；混源分片哈希不符时
// 单源重抽一次再判，仍不符报错（绝不启用）。
func downloadComponent(ctx context.Context, sess *fastdl.Session, dir *zipDir,
	baseDir string, c component, progress func(fastdl.Progress)) error {
	entry := dir.entries[rifeZipPrefix+c.entry]
	for attempt := 0; attempt < 2; attempt++ {
		data, err := dir.extract(ctx, sess, entry, c.size, attempt > 0, progress)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		if strings.EqualFold(hex.EncodeToString(sum[:]), c.sha) {
			dest := filepath.Join(baseDir, filepath.FromSlash(c.dest))
			if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
				return err
			}
			tmp := dest + ".part"
			if err := os.WriteFile(tmp, data, 0644); err != nil {
				return err
			}
			_ = os.Remove(dest)
			return os.Rename(tmp, dest)
		}
		if sess.Lanes() <= 1 {
			break // 单源已是单源，重抽无意义
		}
	}
	return fmt.Errorf("%s SHA-256 校验不通过，已丢弃", c.desc)
}

// zipEntry 中央目录里的一条。
type zipEntry struct {
	method uint16
	csize  int64
	usize  int64
	offset int64 // 本地头偏移
}

// zipDir 远程 zip 中央目录（只取一次，全部组件共用）。
type zipDir struct {
	total   int64
	entries map[string]zipEntry
}

// openZipDir Range 取尾部找 EOCD → Range 取中央目录解析全部条目。
// 服务端不支持 Range（返回 200）时 fastdl 直接报错，绝不整包下载。
func openZipDir(ctx context.Context, sess *fastdl.Session) (*zipDir, error) {
	total := sess.Total()
	if total <= 0 {
		return nil, fmt.Errorf("拿不到远程 zip 大小，源不可用")
	}
	tailLen := int64(65557)
	if total < tailLen {
		tailLen = total
	}
	tail, err := sess.FetchRange(ctx, total-tailLen, total-1, nil)
	if err != nil {
		return nil, err
	}
	eocd := bytes.LastIndex(tail, []byte{'P', 'K', 5, 6})
	if eocd < 0 || eocd+22 > len(tail) {
		return nil, fmt.Errorf("远程 zip 目录损坏（找不到 EOCD）")
	}
	cdSize := int64(binary.LittleEndian.Uint32(tail[eocd+12:]))
	cdOff := int64(binary.LittleEndian.Uint32(tail[eocd+16:]))
	if cdOff < 0 || cdSize <= 0 || cdOff+cdSize > total {
		return nil, fmt.Errorf("远程 zip 目录损坏（中央目录越界）")
	}
	cd, err := sess.FetchRange(ctx, cdOff, cdOff+cdSize-1, nil)
	if err != nil {
		return nil, err
	}
	return &zipDir{total: total, entries: parseCentralDirAll(cd)}, nil
}

// extract Range 取本地头算数据起点 → 分片并行取压缩数据 → 解压。
func (d *zipDir) extract(ctx context.Context, sess *fastdl.Session,
	entry zipEntry, wantSize int64, singleLane bool,
	progress func(fastdl.Progress)) ([]byte, error) {
	if entry.usize != wantSize {
		return nil, fmt.Errorf("条目大小与清单不符（%d ≠ %d），源不可信", entry.usize, wantSize)
	}
	hdr, err := sess.FetchRange(ctx, entry.offset, entry.offset+29, nil)
	if err != nil {
		return nil, err
	}
	if len(hdr) < 30 || !bytes.Equal(hdr[:4], []byte{'P', 'K', 3, 4}) {
		return nil, fmt.Errorf("远程 zip 本地头损坏")
	}
	nlen := int64(binary.LittleEndian.Uint16(hdr[26:]))
	elen := int64(binary.LittleEndian.Uint16(hdr[28:]))
	dataOff := entry.offset + 30 + nlen + elen
	if dataOff < 0 || entry.csize < 0 || dataOff+entry.csize > d.total {
		return nil, fmt.Errorf("远程 zip 条目越界，源不可信")
	}
	comp, err := sess.FetchRangeOpts(ctx, dataOff, dataOff+entry.csize-1,
		fastdl.FetchOptions{SingleLane: singleLane}, progress)
	if err != nil {
		return nil, err
	}
	switch entry.method {
	case 0:
		return comp, nil
	case 8:
		r := flate.NewReader(bytes.NewReader(comp))
		defer r.Close()
		data, err := io.ReadAll(io.LimitReader(r, wantSize+1))
		if err != nil {
			return nil, fmt.Errorf("解压失败：%w", err)
		}
		if int64(len(data)) != wantSize {
			return nil, fmt.Errorf("解压后大小不符（%d ≠ %d）", len(data), wantSize)
		}
		return data, nil
	default:
		return nil, fmt.Errorf("不支持的 zip 压缩方法 %d", entry.method)
	}
}

// fetchZipEntry 用 Range 从远程 zip 抽一个条目并解压（单源版，
// EnsureEngine 走多源会话共用目录的路径）。
func fetchZipEntry(ctx context.Context, url, name string, wantSize int64,
	progress func(frac float64)) ([]byte, error) {
	sess, err := fastdl.NewSession(ctx, []string{url}, fastdl.Options{})
	if err != nil {
		return nil, err
	}
	dir, err := openZipDir(ctx, sess)
	if err != nil {
		return nil, err
	}
	entry, ok := dir.entries[name]
	if !ok {
		return nil, fmt.Errorf("远程 zip 里找不到条目 %s", name)
	}
	return dir.extract(ctx, sess, entry, wantSize, false,
		func(p fastdl.Progress) {
			if progress != nil && p.Total > 0 {
				progress(float64(p.Downloaded) / float64(p.Total))
			}
		})
}

func parseCentralDir(cd []byte, name string) (zipEntry, error) {
	if entry, ok := parseCentralDirAll(cd)[name]; ok {
		return entry, nil
	}
	return zipEntry{}, fmt.Errorf("远程 zip 里找不到条目 %s", name)
}

func parseCentralDirAll(cd []byte) map[string]zipEntry {
	entries := map[string]zipEntry{}
	pos := 0
	for pos+46 <= len(cd) {
		if !bytes.Equal(cd[pos:pos+4], []byte{'P', 'K', 1, 2}) {
			break
		}
		method := binary.LittleEndian.Uint16(cd[pos+10:])
		csize := int64(binary.LittleEndian.Uint32(cd[pos+20:]))
		usize := int64(binary.LittleEndian.Uint32(cd[pos+24:]))
		nlen := int(binary.LittleEndian.Uint16(cd[pos+28:]))
		elen := int(binary.LittleEndian.Uint16(cd[pos+30:]))
		clen := int(binary.LittleEndian.Uint16(cd[pos+32:]))
		offset := int64(binary.LittleEndian.Uint32(cd[pos+42:]))
		if pos+46+nlen > len(cd) {
			break
		}
		entries[string(cd[pos+46:pos+46+nlen])] = zipEntry{method, csize, usize, offset}
		pos += 46 + nlen + elen + clen
	}
	return entries
}
