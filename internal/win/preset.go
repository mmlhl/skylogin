// 预设布局引擎的 Go 同构实现（规格 W1 / G2）。
//
// 与前端 web/src/dock/presetLayout.ts 逐位对齐：公式、常量、遍历顺序、
// 平手规则逐字照抄，两端用黄金样本 internal/win/testdata/preset_golden.json
// （由 web/tests/preset-golden.mjs 生成）对账。独立小窗模式启动时后端用它
// 求窗口矩形，必须和编辑器 / 容器页的预设预览完全一致。
//
// 注意：本文件的公式不要"优化"，改动必须同步前端实现并重新生成黄金样本。
package win

import (
	"fmt"
	"math"
)

// Chrome 槽位 / 侧边栏 / 分隔条等"非画面"厚度的集合（与前端 Chrome 一一对应）。
type Chrome struct {
	Bar       float64 // 每个槽位顶部不显示游戏画面的高度（标题条）
	SlotBX    float64 // 每个槽位左右边框合计（不显示画面）
	SlotBY    float64 // 每个槽位上下边框合计（不含标题条）
	SlotGap   float64 // 同一侧边栏 / 同一网格里相邻槽位的间隔
	StripPad  float64 // 侧边栏内边距（四周）
	StripHead float64 // 侧边栏自身标题行高度
	Split     float64 // 侧边栏与主区之间分隔条的厚度
	CenterPad float64 // 主区内边距
}

// DockChrome 容器页内嵌工作区的 chrome（与前端 DOCK_CHROME 一致）。
var DockChrome = Chrome{Bar: 24, SlotBX: 2, SlotBY: 2, SlotGap: 5, StripPad: 4, StripHead: 26, Split: 5, CenterPad: 5}

// FreeChrome 独立小窗工作区的 chrome（与前端 FREE_CHROME 一致）。
var FreeChrome = Chrome{Bar: 34, SlotBX: 12, SlotBY: 6, SlotGap: 6, StripPad: 0, StripHead: 0, Split: 6, CenterPad: 0}

const (
	// DefaultTarget 小窗目标宽高比（与前端 DEFAULT_TARGET 一致）。
	DefaultTarget = 16.0 / 9.0
	// MainKeep 主位在宽、高两个方向上至少保留的比例
	//（单条栏的厚度上限 = (1-MainKeep)×边长；与前端 MAIN_KEEP 一致）。
	MainKeep = 0.58
)

// planAuto 的可行性判定与择优容差（与前端实现逐字一致）。
const (
	minViewW = 120.0 // 画面最小宽
	minViewH = 68.0  // 画面最小高
	// scoreTolerance 「严格更大」的相对容差：JS 与 Go 的 log / exp 末位差异不能让平手翻边。
	scoreTolerance = 1e-9
)

// LPlan planAuto 的输出：k 顶栏窗口数，m 右栏窗口数，top / right 是两条栏的厚度（外框）。
type LPlan struct {
	K, M int
	// Top / Right 两条栏的厚度；无栏为 0。
	Top, Right float64
}

// PresetItem 一个槽位的落位：坐标相对可排区域左上角的外框矩形。
type PresetItem struct {
	Key  string  // 账号键
	Zone string  // center / top / right
	X, Y float64 // 槽位外框左上角
	W, H float64 // 槽位外框宽高
}

// PresetResult SolvePreset 的输出：items 顺序与 keys 一致，Top / Right 供页面设侧边栏厚度。
type PresetResult struct {
	Preset     string
	Items      []PresetItem
	Top        float64
	Right      float64
	CenterCols int
}

// presetRect 浮点矩形（求解中间量，与前端 Rect 对应）。
type presetRect struct{ x, y, w, h float64 }

// presetViewport 画面（真正显示游戏的区域）：外框扣掉标题条与边框。
func presetViewport(r presetRect, c Chrome) (vw, vh float64) {
	return r.w - c.SlotBX, r.h - c.Bar - c.SlotBY
}

// presetMidTopY 中部行顶边：顶栏存在时夹一条分隔条。
func presetMidTopY(top float64, c Chrome) float64 {
	if top > 0 {
		return top + c.Split
	}
	return 0
}

// presetExactTop 顶栏「刚好 16:9」的厚度。
func presetExactTop(k int, w float64, c Chrome, target float64) float64 {
	return c.StripHead + 2*c.StripPad + c.Bar + c.SlotBY +
		((w-2*c.StripPad-float64(k-1)*c.SlotGap)/float64(k)-c.SlotBX)/target
}

// presetExactRight 右栏「刚好 16:9」的厚度（依赖 Hmid，即依赖 top，所以先算 top 再算 right）。
func presetExactRight(m int, hmid float64, c Chrome, target float64) float64 {
	return 2*c.StripPad + c.SlotBX +
		target*((hmid-c.StripHead-2*c.StripPad-float64(m-1)*c.SlotGap)/float64(m)-c.Bar-c.SlotBY)
}

// presetCenterRects 主区槽位外框：区域 (x0,y0)-(x1,y1) 向内缩 CenterPad，cols × rows 行优先均分。
func presetCenterRects(x0, y0, x1, y1 float64, n, cols int, c Chrome) []presetRect {
	sx0 := x0 + c.CenterPad
	sy0 := y0 + c.CenterPad
	sx1 := x1 - c.CenterPad
	sy1 := y1 - c.CenterPad
	rows := int(math.Ceil(float64(n) / float64(cols)))
	cw := (sx1 - sx0 - float64(cols-1)*c.SlotGap) / float64(cols)
	ch := (sy1 - sy0 - float64(rows-1)*c.SlotGap) / float64(rows)
	rects := make([]presetRect, 0, n)
	for i := 0; i < n; i++ {
		rects = append(rects, presetRect{
			x: sx0 + float64(i%cols)*(cw+c.SlotGap),
			y: sy0 + float64(i/cols)*(ch+c.SlotGap),
			w: cw,
			h: ch,
		})
	}
	return rects
}

// presetTopStripRects 顶栏槽位外框（k ≥ 1，厚度 top）。
func presetTopStripRects(w float64, k int, top float64, c Chrome) []presetRect {
	tw := (w - 2*c.StripPad - float64(k-1)*c.SlotGap) / float64(k)
	th := top - c.StripHead - 2*c.StripPad
	y := c.StripHead + c.StripPad
	rects := make([]presetRect, 0, k)
	for i := 0; i < k; i++ {
		rects = append(rects, presetRect{x: c.StripPad + float64(i)*(tw+c.SlotGap), y: y, w: tw, h: th})
	}
	return rects
}

// presetRightStripRects 右栏槽位外框（m ≥ 1，厚度 right）；midY = 中部行顶边，
// 槽位区高 = Hmid − StripHead − 2·StripPad。
func presetRightStripRects(w, h, midY float64, m int, right float64, c Chrome) []presetRect {
	hmid := h - midY
	rw := right - 2*c.StripPad
	rh := (hmid - c.StripHead - 2*c.StripPad - float64(m-1)*c.SlotGap) / float64(m)
	x := w - right + c.StripPad
	y0 := midY + c.StripHead + c.StripPad
	rects := make([]presetRect, 0, m)
	for j := 0; j < m; j++ {
		rects = append(rects, presetRect{x: x, y: y0 + float64(j)*(rh+c.SlotGap), w: rw, h: rh})
	}
	return rects
}

// presetStrictlyBetter 择优用的「严格更大」：带相对容差，近平手按平手处理（取 k 小的）。
// 前端与 Go 的 log / exp 末位差异不能让平手翻边。
func presetStrictlyBetter(score, best float64) bool {
	if math.IsInf(best, -1) {
		return !math.IsInf(score, -1)
	}
	return score-best > scoreTolerance*math.Max(1, math.Abs(best))
}

// presetAutoCandidate planAuto 单个候选 (k, m) 的求解产物：厚度、画面统计与评分。
type presetAutoCandidate struct {
	plan         LPlan
	cost         float64 // 画面宽高比偏离目标的对数平方和（含罚分）
	mainArea     float64 // 主位画面面积
	maxSmallArea float64 // 最大小窗画面面积
	minSmallArea float64 // 最小小窗画面面积（无小窗时为 +∞）
	feasible     bool    // 主位面积 > 0 且 ≥ 2×最大小窗面积 且 所有画面 ≥ 120×68
	score        float64 // sqrt(最小小窗面积 × 主位面积) × exp(−cost)；非有限值按 −∞ 处理
}

// presetAutoSolve 给定 (k, m) 算出两条栏的厚度与所有槽位画面，并按公式评分：
//   - top 先算、right 后算（right 依赖 Hmid，Hmid 依赖 top）；
//   - cost = Σ(小窗) ln(aspect/target)² × (aspect < 1 ? 4 : 1)
//   - ln(主位 aspect/target)² × (主位比目标窄 ? 3 : 1)；
//   - feasible = 主位面积 > 0 且 主位面积 ≥ 2×最大小窗面积 且 所有画面 ≥ 120×68；
//   - score = sqrt(最小小窗面积 × 主位面积) × exp(−cost)。
func presetAutoSolve(n, k, m int, w, h float64, c Chrome, target float64, centerCols int) presetAutoCandidate {
	var out presetAutoCandidate
	out.minSmallArea = math.Inf(1)

	// 先算 top，再算 right（right 依赖 Hmid，Hmid 依赖 top）
	top := 0.0
	if k > 0 {
		top = math.Min((1-MainKeep)*h, presetExactTop(k, w, c, target))
	}
	hmid := h - top
	if k > 0 {
		hmid -= c.Split
	}
	right := 0.0
	if m > 0 {
		right = math.Max(0, math.Min((1-MainKeep)*w, presetExactRight(m, hmid, c, target)))
	}
	out.plan = LPlan{K: k, M: m, Top: top, Right: right}

	// 所有槽位外框 → 画面
	midY := presetMidTopY(top, c)
	x1 := w - right
	if m > 0 {
		x1 -= c.Split
	}
	centerRs := presetCenterRects(0, midY, x1, h, centerCols, centerCols, c)
	var topRs, rightRs []presetRect
	if k > 0 {
		topRs = presetTopStripRects(w, k, top, c)
	}
	if m > 0 {
		rightRs = presetRightStripRects(w, h, midY, m, right, c)
	}

	allBig := true
	for _, r := range topRs {
		vw, vh := presetViewport(r, c)
		area := vw * vh
		if area < out.minSmallArea {
			out.minSmallArea = area
		}
		if area > out.maxSmallArea {
			out.maxSmallArea = area
		}
		if vw < minViewW || vh < minViewH {
			allBig = false
		}
		aspect := vw / vh
		d := math.Log(aspect / target)
		penalty := 1.0
		if aspect < 1 {
			penalty = 4
		}
		out.cost += d * d * penalty
	}
	for _, r := range rightRs {
		vw, vh := presetViewport(r, c)
		area := vw * vh
		if area < out.minSmallArea {
			out.minSmallArea = area
		}
		if area > out.maxSmallArea {
			out.maxSmallArea = area
		}
		if vw < minViewW || vh < minViewH {
			allBig = false
		}
		aspect := vw / vh
		d := math.Log(aspect / target)
		penalty := 1.0
		if aspect < 1 {
			penalty = 4
		}
		out.cost += d * d * penalty
	}
	// 主位 = 主区里一个槽位的画面（centerCols = 2 时主区槽位左右均分，取第一个）
	mainVW, mainVH := presetViewport(centerRs[0], c)
	for _, r := range centerRs {
		vw, vh := presetViewport(r, c)
		if vw < minViewW || vh < minViewH {
			allBig = false
		}
	}
	out.mainArea = mainVW * mainVH
	mainAspect := mainVW / mainVH
	dm := math.Log(mainAspect / target)
	// 主位也要宽屏：比目标更窄（偏方 / 偏竖）的小窗化主位，罚分是不窄时的 3 倍
	penalty := 1.0
	if mainAspect < target {
		penalty = 3
	}
	out.cost += dm * dm * penalty

	out.feasible = out.mainArea > 0 && out.mainArea >= 2*out.maxSmallArea && allBig
	rawScore := math.Sqrt(out.minSmallArea*out.mainArea) * math.Exp(-out.cost)
	if !math.IsInf(rawScore, 0) && !math.IsNaN(rawScore) {
		out.score = rawScore
	} else {
		out.score = math.Inf(-1)
	}
	return out
}

// PlanAuto 按窗口数量自动分配「主位 + 顶栏 k 个 + 右栏 m 个」。
// 遍历 k = 0…n-1（m = n-1-k），先算 top 再算 right，按 cost / feasible / score 择优；
// 平手取 k 小的（遍历顺序 + 严格更大才替换）。可行候选里取 score 最大者，
// 一个都没有则在全部候选里取。n ≤ 1 返回全零。
func PlanAuto(n int, w, h float64, c Chrome, target float64, centerCols int) LPlan {
	a := n - 1
	if n <= 1 {
		return LPlan{}
	}
	var bestFeasible, bestAny *LPlan
	bestFeasibleScore := math.Inf(-1)
	bestAnyScore := math.Inf(-1)
	for k := 0; k <= a; k++ {
		m := a - k
		cand := presetAutoSolve(n, k, m, w, h, c, target, centerCols)
		plan := cand.plan
		if presetStrictlyBetter(cand.score, bestAnyScore) {
			p := plan
			bestAny = &p
			bestAnyScore = cand.score
		}
		if cand.feasible && presetStrictlyBetter(cand.score, bestFeasibleScore) {
			p := plan
			bestFeasible = &p
			bestFeasibleScore = cand.score
		}
	}
	if bestFeasible != nil {
		return *bestFeasible
	}
	return *bestAny
}

// presetPickGridCols grid 的列数：在 1…n 里取「一个格子画面宽高比」最接近 target 的；
// 平手优先整除，再取列数小的（比较带相对容差，与前端一致）。
func presetPickGridCols(n int, w, h float64, c Chrome, target float64) int {
	bestCols := 1
	bestDev := math.Inf(1)
	bestDiv := false
	for cols := 1; cols <= n; cols++ {
		rows := int(math.Ceil(float64(n) / float64(cols)))
		cw := (w-2*c.CenterPad-float64(cols-1)*c.SlotGap)/float64(cols) - c.SlotBX
		ch := (h-2*c.CenterPad-float64(rows-1)*c.SlotGap)/float64(rows) - c.Bar - c.SlotBY
		dev := math.Abs(math.Log(cw / ch / target))
		div := n%cols == 0
		strictlyCloser := math.IsInf(bestDev, 1) || bestDev-dev > scoreTolerance*math.Max(1, bestDev)
		if strictlyCloser || (!strictlyCloser && !(dev-bestDev > scoreTolerance*math.Max(1, dev)) && div && !bestDiv) {
			bestCols = cols
			bestDev = dev
			bestDiv = div
		}
	}
	return bestCols
}

// presetValidID preset 是否是预设引擎可求解的内置预设（custom 不是）。
func presetValidID(preset string) bool {
	switch preset {
	case "auto", "top", "right", "dual", "grid":
		return true
	}
	return false
}

// SolvePreset 按预设求解每个启动槽位的落位。
// keys 是启动槽位顺序；primaryKeys 是主位偏好列表（主位 = 第一个命中 primaryKeys 的，没有则 keys[0]）。
// 返回的 items 顺序与 keys 一致；top / right 是两条栏的厚度（无栏为 0）。
// preset 只接受 auto/top/right/dual/grid；其它返回错误。
func SolvePreset(preset string, keys []string, w, h float64, c Chrome, primaryKeys []string, target float64) (PresetResult, error) {
	if !presetValidID(preset) {
		return PresetResult{}, fmt.Errorf("预设只认 auto/top/right/dual/grid，不接受 %q", preset)
	}
	n := len(keys)
	if n == 0 {
		return PresetResult{Preset: preset, Items: nil, Top: 0, Right: 0, CenterCols: 1}, nil
	}

	keySet := make(map[string]bool, len(keys))
	for _, k := range keys {
		keySet[k] = true
	}
	main := keys[0]
	for _, pk := range primaryKeys {
		if keySet[pk] {
			main = pk
			break
		}
	}

	var centerList, topList, rightList []string
	var cols int
	var topT, rightT float64

	switch preset {
	case "grid":
		// 全部进主区，top = right = 0
		centerList = append([]string(nil), keys...)
		topList = nil
		rightList = nil
		topT = 0
		rightT = 0
		cols = presetPickGridCols(n, w, h, c, target)
	case "dual":
		// 两个主位并排；辅窗按 planAuto(centerCols=2) 分给顶栏 / 右栏
		var second string
		hasSecond := false
		for _, pk := range primaryKeys {
			if pk != main && keySet[pk] {
				second = pk
				hasSecond = true
				break
			}
		}
		if !hasSecond {
			for _, k := range keys {
				if k != main {
					second = k
					hasSecond = true
					break
				}
			}
		}
		centerList = []string{main}
		if hasSecond {
			centerList = append(centerList, second)
		}
		aux := make([]string, 0, n)
		for _, k := range keys {
			if k != main && (!hasSecond || k != second) {
				aux = append(aux, k)
			}
		}
		// 辅窗只有 n-2 个：按「1 个占位主位 + 辅窗」的数量去算 k / m，主区再左右均分成两个主位
		dualN := n - 1
		if dualN < 1 {
			dualN = 1
		}
		plan := PlanAuto(dualN, w, h, c, target, 2)
		topList = append([]string(nil), aux[:plan.K]...)
		rightList = append([]string(nil), aux[plan.K:]...)
		cols = 1
		if len(centerList) >= 2 {
			cols = 2
		}
		topT = 0
		if len(topList) > 0 {
			topT = plan.Top
		}
		rightT = 0
		if len(rightList) > 0 {
			rightT = plan.Right
		}
	case "top":
		// 主位 + 顶部一排（k = n-1，m = 0）
		k := n - 1
		centerList = []string{main}
		for _, k2 := range keys {
			if k2 != main {
				topList = append(topList, k2)
			}
		}
		rightList = nil
		if k > 0 {
			topT = math.Min((1-MainKeep)*h, presetExactTop(k, w, c, target))
		}
		rightT = 0
		cols = 1
	case "right":
		// 主位 + 右侧一列（k = 0，m = n-1；无顶栏时 Hmid = h）
		m := n - 1
		centerList = []string{main}
		topList = nil
		for _, k2 := range keys {
			if k2 != main {
				rightList = append(rightList, k2)
			}
		}
		topT = 0
		if m > 0 {
			rightT = math.Max(0, math.Min((1-MainKeep)*w, presetExactRight(m, h, c, target)))
		}
		cols = 1
	default: // auto
		// planAuto(centerCols=1)，其余前 k 个进顶栏、剩下的进右栏
		plan := PlanAuto(n, w, h, c, target, 1)
		centerList = []string{main}
		var others []string
		for _, k2 := range keys {
			if k2 != main {
				others = append(others, k2)
			}
		}
		topList = append([]string(nil), others[:plan.K]...)
		rightList = append([]string(nil), others[plan.K:]...)
		topT = plan.Top
		rightT = plan.Right
		cols = 1
	}

	// 几何：按实际分到各区的窗口数切矩形
	k := len(topList)
	m := len(rightList)
	midY := presetMidTopY(topT, c)
	x1 := w - rightT
	if m > 0 {
		x1 -= c.Split
	}
	centerRs := presetCenterRects(0, midY, x1, h, len(centerList), cols, c)
	var topRs, rightRs []presetRect
	if k > 0 {
		topRs = presetTopStripRects(w, k, topT, c)
	}
	if m > 0 {
		rightRs = presetRightStripRects(w, h, midY, m, rightT, c)
	}

	type placement struct {
		zone string
		rect presetRect
	}
	place := make(map[string]placement, n)
	for i, key := range centerList {
		place[key] = placement{zone: "center", rect: centerRs[i]}
	}
	for i, key := range topList {
		place[key] = placement{zone: "top", rect: topRs[i]}
	}
	for i, key := range rightList {
		place[key] = placement{zone: "right", rect: rightRs[i]}
	}

	items := make([]PresetItem, 0, n)
	for _, key := range keys {
		p := place[key]
		items = append(items, PresetItem{Key: key, Zone: p.zone, X: p.rect.x, Y: p.rect.y, W: p.rect.w, H: p.rect.h})
	}
	return PresetResult{Preset: preset, Items: items, Top: topT, Right: rightT, CenterCols: cols}, nil
}

// SolvePresetTargets 把预设几何翻成摆放用的矩形：槽位外框 = 窗口外框，
// 客户区 = 外框按 insets 向内收。用 FreeChrome 求解，可排区域 = area
// （结果加上 area.X / area.Y 偏移），坐标系与独立小窗一致。
//   - AccountKey / Index：按 accounts（keys）顺序；
//   - X/Y/W/H：外框按 insets 收缩后的客户区矩形；
//   - OuterX…：槽位外框；
//   - IsPrimary：该键出现在 primaryKeys 里（grid 预设下保持 false）；
//   - SlotLabel：center → "主位"，top → "顶部栏"，right → "右侧栏"。
func SolvePresetTargets(preset string, accounts []ComposeAccount, primaryKeys []string, area ComposeRect, insets FrameInsets) ([]SolvedWindowRect, error) {
	keys := make([]string, len(accounts))
	for i, a := range accounts {
		keys[i] = a.AccountKey
	}
	res, err := SolvePreset(preset, keys, float64(area.W), float64(area.H), FreeChrome, primaryKeys, DefaultTarget)
	if err != nil {
		return nil, err
	}
	primarySet := make(map[string]bool, len(primaryKeys))
	for _, k := range primaryKeys {
		primarySet[k] = true
	}
	out := make([]SolvedWindowRect, 0, len(res.Items))
	for i, it := range res.Items {
		// 槽位外框 = 窗口外框（浮点解落成整数像素）；客户区 = 外框按 insets 向内收
		outerX := area.X + int(math.Round(it.X))
		outerY := area.Y + int(math.Round(it.Y))
		outerW := int(math.Round(it.W))
		outerH := int(math.Round(it.H))
		isPrimary := primarySet[it.Key]
		if preset == "grid" {
			isPrimary = false // 等分网格没有主位
		}
		label := ""
		switch it.Zone {
		case "center":
			label = "主位"
		case "top":
			label = "顶部栏"
		case "right":
			label = "右侧栏"
		}
		out = append(out, SolvedWindowRect{
			AccountKey: it.Key,
			Index:      i,
			X:          outerX + insets.Left,
			Y:          outerY + insets.Top,
			W:          outerW - insets.Left - insets.Right,
			H:          outerH - insets.Top - insets.Bottom,
			OuterX:     outerX,
			OuterY:     outerY,
			OuterW:     outerW,
			OuterH:     outerH,
			IsPrimary:  isPrimary,
			SlotLabel:  label,
		})
	}
	return out, nil
}
