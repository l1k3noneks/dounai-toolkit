package interp

import "math"

// 自研去重复帧判定：对缩小的灰度帧算平均绝对差（MAD）与全局
// SSIM，两者都达标才算重复保持帧。动画一拍二/一拍三的重复帧
// 几乎逐像素相同；实拍微动（水面/噪点）MAD 与 SSIM 会明显
// 偏离，不会被误删。转场（镜头切换）用大 MAD 判定。

// FrameDiff 两帧灰度（等长）的平均绝对差与全局 SSIM。
func FrameDiff(a, b []byte) (mad, ssim float64) {
	n := len(a)
	if n == 0 || len(b) != n {
		return 255, 0
	}
	var sumA, sumB, sumAbs float64
	for i := 0; i < n; i++ {
		fa, fb := float64(a[i]), float64(b[i])
		sumA += fa
		sumB += fb
		sumAbs += math.Abs(fa - fb)
	}
	muA, muB := sumA/float64(n), sumB/float64(n)
	var varA, varB, cov float64
	for i := 0; i < n; i++ {
		da := float64(a[i]) - muA
		db := float64(b[i]) - muB
		varA += da * da
		varB += db * db
		cov += da * db
	}
	varA /= float64(n)
	varB /= float64(n)
	cov /= float64(n)
	const c1 = 6.5025  // (0.01*255)^2
	const c2 = 58.5225 // (0.03*255)^2
	ssim = ((2*muA*muB + c1) * (2*cov + c2)) /
		((muA*muA + muB*muB + c1) * (varA + varB + c2))
	return sumAbs / float64(n), ssim
}

// dupThreshold 各模式的重复判定阈值（MAD 上限、SSIM 下限）。
func dupThreshold(mode DedupMode) (madMax, ssimMin float64) {
	if mode == DedupAnime {
		return 3.0, 0.990 // 动漫：容忍压缩噪点下的一拍二/三
	}
	return 1.5, 0.997 // 智能：只删几乎完全相同的保持帧
}

// IsDuplicate b 是否为 a 的重复保持帧。
func IsDuplicate(a, b []byte, mode DedupMode) bool {
	mad, ssim := FrameDiff(a, b)
	madMax, ssimMin := dupThreshold(mode)
	return mad <= madMax && ssim >= ssimMin
}

// sceneCutMAD 转场判定：平均绝对差超过此值视为镜头切换。
const sceneCutMAD = 28.0

// IsSceneCut a→b 是否镜头切换（转场识别用）。
func IsSceneCut(a, b []byte) bool {
	mad, ssim := FrameDiff(a, b)
	return mad >= sceneCutMAD && ssim < 0.55
}

// Analysis 逐帧分析结果。
type Analysis struct {
	Total   int    // 源总帧数
	Keep    []int  // 去重后保留的帧下标（0 起，升序）；不去重时为全部
	Cuts    []int  // 转场点：新镜头首帧在 Keep 中的位置（分段边界）
	Removed int    // 删掉的重复帧数
	Pattern string // 估算的拍数描述，如「约一拍二」；无明显规律为空
}

// AnalyzeFrames 对逐帧灰度小图做去重与转场分析。
// dedup=false 时 Keep 为全部帧（只做转场分段）。
// 转场帧永远保留（新镜头首帧不可能是上一镜的重复帧）。
func AnalyzeFrames(frames [][]byte, dedup bool, mode DedupMode, sceneDetect bool) Analysis {
	an := Analysis{Total: len(frames)}
	if len(frames) == 0 {
		return an
	}
	keep := []int{0}
	runLens := []int{} // 每张保留帧的保持长度（含自身）
	run := 1
	for i := 1; i < len(frames); i++ {
		cut := sceneDetect && IsSceneCut(frames[i-1], frames[i])
		if cut {
			an.Cuts = append(an.Cuts, len(keep))
			keep = append(keep, i)
			runLens = append(runLens, run)
			run = 1
			continue
		}
		if dedup && IsDuplicate(frames[keep[len(keep)-1]], frames[i], mode) {
			run++
			continue
		}
		keep = append(keep, i)
		runLens = append(runLens, run)
		run = 1
	}
	runLens = append(runLens, run)
	an.Keep = keep
	an.Removed = an.Total - len(keep)
	an.Pattern = estimatePattern(runLens, an.Removed)
	return an
}

// estimatePattern 按保持长度分布估拍数（一拍二=每张画面保持 2 帧）。
func estimatePattern(runLens []int, removed int) string {
	if removed == 0 || len(runLens) < 8 {
		return ""
	}
	count := map[int]int{}
	for _, r := range runLens {
		if r >= 2 && r <= 4 {
			count[r]++
		}
	}
	best, bestN := 0, 0
	for r, n := range count {
		if n > bestN {
			best, bestN = r, n
		}
	}
	if best == 0 || float64(bestN) < float64(len(runLens))*0.35 {
		return ""
	}
	switch best {
	case 2:
		return "约一拍二"
	case 3:
		return "约一拍三"
	case 4:
		return "约一拍四"
	}
	return ""
}

// Segments 按转场点把保留帧切成段（每段为 Keep 的下标区间 [start,end)）。
func (an Analysis) Segments() [][2]int {
	if len(an.Keep) == 0 {
		return nil
	}
	var segs [][2]int
	start := 0
	for _, cut := range an.Cuts {
		if cut > start && cut < len(an.Keep) {
			segs = append(segs, [2]int{start, cut})
			start = cut
		}
	}
	return append(segs, [2]int{start, len(an.Keep)})
}
