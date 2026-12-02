package win

import (
	"fmt"
	"math"
	"strings"
)

// LayoutRequest 同时供预览与实际排列使用；cols/rows 是旧接口的偏好，不得迫使窗口小于引擎下限。
type LayoutRequest struct {
	Count       int    `json:"count"`
	Mode        string `json:"mode"`
	Cols        int    `json:"cols"`
	Rows        int    `json:"rows"`
	W           int    `json:"w"`
	H           int    `json:"h"`
	Aspect      string `json:"aspect,omitempty"`
	SmallWindow *bool  `json:"smallWindow,omitempty"`
}

type LayoutOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description"`
	Enabled     bool   `json:"enabled"`
	Reason      string `json:"reason"`
}

type LayoutPlan struct {
	Mode            string         `json:"mode"`
	RequestedMode   string         `json:"requestedMode"`
	RecommendedMode string         `json:"recommendedMode"`
	Feasible        bool           `json:"feasible"`
	Reason          string         `json:"reason"`
	Message         string         `json:"message"`
	ScreenW         int            `json:"screenW"`
	ScreenH         int            `json:"screenH"`
	WorkArea        TargetRect     `json:"workArea"`
	MinW            int            `json:"minW"`
	MinH            int            `json:"minH"`
	Cols            int            `json:"cols,omitempty"`
	Rows            int            `json:"rows,omitempty"`
	Aspect          string         `json:"aspect,omitempty"`
	RecommendedW    int            `json:"recommendedW,omitempty"`
	RecommendedH    int            `json:"recommendedH,omitempty"`
	SmallWindow     bool           `json:"smallWindow,omitempty"`
	MinSource       string         `json:"minSource"`
	Rects           []TargetRect   `json:"rects"`
	Options         []LayoutOption `json:"options"`
}

// CanonicalLayoutMode 保留旧配置入口，但方案名称只保留标题、画面、真平铺和全屏。
func CanonicalLayoutMode(mode string) string {
	switch mode {
	case "fullscreen":
		return "fullscreen"
	case "cascade:rows", "cascade:fan":
		return "cascade:rows"
	case "cascade", "cascade:dual", "cascade:cols":
		return "cascade:cols"
	case "tile", "":
		return "tile"
	default:
		if strings.HasPrefix(mode, "cascade:") {
			return "cascade:cols"
		}
		return "tile"
	}
}

func layoutMax(a, b int) int {
	if a > b {
		return a
	}
	return b
}
func layoutMin(a, b int) int {
	if a < b {
		return a
	}
	return b
}
func spread(start, span, index, count int) int {
	if count <= 1 {
		return start + span/2
	}
	return start + span*index/(count-1)
}

// FrameInsets 容器边框预留像素（有框时规划必须把标题条和边框算进外框占空）。
type FrameInsets struct {
	Left, Top, Right, Bottom int
}

func activeFrameInsets() FrameInsets {
	if !framesEnabledNow() {
		return FrameInsets{}
	}
	return FrameInsets{Left: frameBorderPx, Top: frameTitlePx, Right: frameBorderPx, Bottom: frameBorderPx}
}

// PlanLayout 是纯物理像素规划：不量窗口、不移动窗口，也不访问本机账号数据。
// 最小值来自同机七个游戏窗口的只读测量；不能把用户放大的当前尺寸当成最小值。
func PlanLayout(req LayoutRequest, area TargetRect, minW, minH int) LayoutPlan {
	return PlanLayoutWithInsets(req, area, minW, minH, FrameInsets{})
}

// recommendSmallWindowSize 在小窗口模式下按窗口数量与可用工作区智能推荐 16:9 尺寸：
// 尽量放大到能无遮挡并排的最大 16:9 规格（上限 960×540，下限 minW×minH），兼顾清晰度与列数。
func recommendSmallWindowSize(n int, area TargetRect, inset FrameInsets, minW, minH int) (int, int) {
	if n <= 0 || area.W <= 0 || area.H <= 0 {
		return minW, minH
	}
	padW, padH := inset.Left+inset.Right, inset.Top+inset.Bottom
	maxW := 960
	if capW := area.W - padW; capW < maxW {
		maxW = capW
	}
	if capH := (area.H - padH) * 16 / 9; capH < maxW {
		maxW = capH
	}
	maxW = (maxW / 16) * 16
	for cw := maxW; cw >= minW; cw -= 16 {
		ch := cw * 9 / 16
		if ch < minH {
			break
		}
		cols := area.W / (cw + padW)
		rows := area.H / (ch + padH)
		if cols*rows >= n {
			return cw, ch
		}
	}
	return minW, minH
}

func aspectRatioValue(aspect string, area TargetRect) float64 {
	switch aspect {
	case "16:9":
		return 16.0 / 9.0
	case "16:10":
		return 16.0 / 10.0
	case "4:3":
		return 4.0 / 3.0
	default:
		if area.W > 0 && area.H > 0 {
			return float64(area.W) / float64(area.H)
		}
		return 16.0 / 9.0
	}
}

func applyLayoutAspect(availW, availH, minW, minH int, aspect string) (int, int) {
	w, h := availW, availH
	switch aspect {
	case "16:9":
		if availW*9 <= availH*16 {
			w, h = availW, availW*9/16
		} else {
			h, w = availH, availH*16/9
		}
	case "16:10":
		if availW*10 <= availH*16 {
			w, h = availW, availW*10/16
		} else {
			h, w = availH, availH*16/10
		}
	case "4:3":
		if availW*3 <= availH*4 {
			w, h = availW, availW*3/4
		} else {
			h, w = availH, availH*4/3
		}
	}
	if w < minW {
		w = minW
	}
	if h < minH {
		h = minH
	}
	return w, h
}

func resolveSmallTileGrid(n int, area TargetRect, padW, padH, maxCols, maxRows, reqCols, reqRows int, aspect string) (int, int) {
	if n <= 1 {
		return 1, 1
	}
	if reqCols > 0 && reqRows > 0 {
		cols, rows := reqCols, reqRows
		if maxCols > 0 && cols > maxCols {
			cols = maxCols
		}
		if maxRows > 0 && rows > maxRows {
			rows = maxRows
		}
		if cols < 1 {
			cols = 1
		}
		if rows < 1 {
			rows = 1
		}
		for cols*rows < n && (cols < maxCols || rows < maxRows) {
			if cols < maxCols && (cols <= rows || rows >= maxRows) {
				cols++
			} else if rows < maxRows {
				rows++
			} else {
				cols++
			}
		}
		return cols, rows
	}
	if reqCols > 0 {
		cols := layoutMin(reqCols, layoutMax(1, maxCols))
		rows := (n + cols - 1) / cols
		if maxRows > 0 && rows > maxRows {
			rows = maxRows
			cols = (n + rows - 1) / rows
		}
		return cols, rows
	}
	if reqRows > 0 {
		rows := layoutMin(reqRows, layoutMax(1, maxRows))
		cols := (n + rows - 1) / rows
		if maxCols > 0 && cols > maxCols {
			cols = maxCols
			rows = (n + cols - 1) / cols
		}
		return cols, rows
	}
	targetAspect := aspectRatioValue(aspect, area)
	bestCols, bestRows := 0, 0
	bestScore := math.MaxFloat64
	bestWasted := math.MaxInt
	for c := 1; c <= maxCols; c++ {
		r := (n + c - 1) / c
		if r > maxRows {
			continue
		}
		availW, availH := area.W/c-padW, area.H/r-padH
		if availW <= 0 || availH <= 0 {
			continue
		}
		cellAspect := float64(availW) / float64(availH)
		wasted := c*r - n
		score := math.Abs(math.Log(cellAspect/targetAspect)) + float64(wasted)/float64(n)
		if bestCols == 0 || score < bestScore-1e-9 || (math.Abs(score-bestScore) <= 1e-9 && (wasted < bestWasted || (wasted == bestWasted && c > bestCols))) {
			bestCols, bestRows, bestScore, bestWasted = c, r, score, wasted
		}
	}
	if bestCols == 0 {
		cols := layoutMax(1, maxCols)
		return cols, (n + cols - 1) / cols
	}
	return bestCols, bestRows
}

// PlanLayoutWithInsets 在 PlanLayout 基础上预留容器外框占空（防止标题条出屏或相邻互挡）。
func PlanLayoutWithInsets(req LayoutRequest, area TargetRect, minW, minH int, inset FrameInsets) LayoutPlan {
	if minW <= 0 {
		minW = EngineMinW
	}
	if minH <= 0 {
		minH = EngineMinH
	}
	n := req.Count
	if n < 0 {
		n = 0
	}
	if n > 256 {
		n = 256
	}
	small := minW < EngineMinW || (req.SmallWindow != nil && *req.SmallWindow)
	w, h := layoutMax(minW, req.W), layoutMax(minH, req.H)
	if small && req.W <= 0 && req.H <= 0 {
		w, h = recommendSmallWindowSize(n, area, inset, minW, minH)
	}
	padW, padH := inset.Left+inset.Right, inset.Top+inset.Bottom
	cellW, cellH := w+padW, h+padH
	floorW, floorH := w, h
	if small && req.W <= 0 && req.H <= 0 {
		floorW, floorH = minW, minH
	}
	floorCellW, floorCellH := floorW+padW, floorH+padH
	requested := CanonicalLayoutMode(req.Mode)
	p := LayoutPlan{
		Mode:          requested,
		RequestedMode: req.Mode,
		Feasible:      true,
		WorkArea:      area,
		MinW:          minW,
		MinH:          minH,
		RecommendedW:  w,
		RecommendedH:  h,
		SmallWindow:   small,
		MinSource:     "measured-default",
		Rects:         []TargetRect{},
	}
	maxCols, maxRows := 0, 0
	tileMaxCols, tileMaxRows := 0, 0
	if area.W > 0 && area.H > 0 {
		maxCols, maxRows = area.W/cellW, area.H/cellH
		tileMaxCols, tileMaxRows = area.W/floorCellW, area.H/floorCellH
	}
	capacity := tileMaxCols * tileMaxRows
	tileOK := n > 0 && n <= capacity
	tileReason := ""
	if !tileOK && n > 0 {
		tileReason = fmt.Sprintf("工作区 %d×%d 只能并排容纳 %d 个至少 %d×%d 的窗口", area.W, area.H, capacity, floorW, floorH)
	}
	innerArea := TargetRect{
		X: area.X + inset.Left,
		Y: area.Y + inset.Top,
		W: layoutMax(0, area.W-padW),
		H: layoutMax(0, area.H-padH),
	}
	spanX, spanY := layoutMax(0, innerArea.W-w), layoutMax(0, innerArea.H-h)
	columns := layoutMin(layoutMax(1, maxCols), layoutMax(1, n))
	perCol := (n + columns - 1) / columns
	titleOK := n > 0 && innerArea.W >= w && innerArea.H >= h && (perCol <= 1 || spanY/(perCol-1) >= 44)
	titleReason := ""
	if !titleOK && n > 0 {
		titleReason = "当前工作区无法为每个窗口露出至少 44 像素标题，请通过监控墙切换"
	}
	cascadeRows := 2
	if maxRows > 2 && n > maxCols && maxCols > 0 {
		cascadeRows = layoutMin(maxRows, (n+maxCols-1)/maxCols)
		if cascadeRows < 2 {
			cascadeRows = 2
		}
	}
	if n > 0 && n < cascadeRows {
		cascadeRows = n
	}
	pictureRowCount := (n + cascadeRows - 1) / cascadeRows
	pictureOK := n > 0 && innerArea.W >= w && innerArea.H >= h && (n == 1 || spanY >= 44 && (pictureRowCount <= 1 || spanX/(pictureRowCount-1) >= 44))
	pictureReason := ""
	if !pictureOK && n > 0 {
		pictureReason = "工作区余量不足，画面方案会完全遮住部分窗口；已改为标题布局，请通过监控墙切换"
	}
	p.RecommendedMode = "cascade:cols"
	if tileOK {
		p.RecommendedMode = "tile"
	}
	if req.Mode == "" {
		p.Mode = p.RecommendedMode
		requested = p.Mode
	}
	p.Options = []LayoutOption{
		{ID: "tile", Label: "窗口并排", Description: "窗口互不遮挡，只在工作区真正放得下时可用", Enabled: tileOK, Reason: tileReason},
		{ID: "cascade:cols", Label: "标题易切换", Description: "按可用列数展开标题，方便逐个点击", Enabled: n > 0, Reason: titleReason},
		{ID: "cascade:rows", Label: "画面多露出", Description: "多行横向展开，允许重叠以露出更多画面", Enabled: pictureOK, Reason: pictureReason},
		{ID: "fullscreen", Label: "专注全屏", Description: "每个账号使用全屏，通过监控墙或 Alt+Tab 切换", Enabled: n > 0},
	}
	if n == 0 {
		p.Feasible = false
		p.Reason = "没有需要排列的窗口"
		return p
	}
	if requested == "fullscreen" {
		p.Message = "全屏不执行窗口位置排列，请通过监控墙或 Alt+Tab 切换"
		return p
	}
	if requested == "tile" && !tileOK {
		p.Mode = "cascade:cols"
		p.Feasible = false
		p.Reason = tileReason + "，已改为标题易切换"
	}
	if requested == "cascade:rows" && !pictureOK {
		p.Mode = "cascade:cols"
		p.Feasible = false
		p.Reason = pictureReason
	}
	if small && p.Mode == "tile" {
		cols, rows := resolveSmallTileGrid(n, area, padW, padH, tileMaxCols, tileMaxRows, req.Cols, req.Rows, req.Aspect)
		slotW, slotH := area.W/cols, area.H/rows
		availW, availH := slotW-padW, slotH-padH
		if req.W <= 0 && req.H <= 0 {
			w, h = applyLayoutAspect(availW, availH, minW, minH, req.Aspect)
		}
		p.Cols = cols
		p.Rows = rows
		p.Aspect = req.Aspect
		p.RecommendedW = w
		p.RecommendedH = h
		for i := 0; i < n; i++ {
			c, r := i%cols, i/cols
			slotX := area.X + (area.W-cols*slotW)/2 + c*slotW
			slotY := area.Y + (area.H-rows*slotH)/2 + r*slotH
			ox := slotX + (slotW-(w+padW))/2
			oy := slotY + (slotH-(h+padH))/2
			p.Rects = append(p.Rects, TargetRect{X: ox + inset.Left, Y: oy + inset.Top, W: w, H: h, ZOrder: i + 1})
		}
	} else if n == 1 {
		p.Rects = []TargetRect{{X: innerArea.X + spanX/2, Y: innerArea.Y + spanY/2, W: w, H: h, ZOrder: 1}}
	} else if p.Mode == "tile" {
		// 优先按工作区可容纳列数均衡铺开，不被旧默认 2 列卡死。
		rows := (n + maxCols - 1) / maxCols
		cols := (n + rows - 1) / rows
		if req.Cols > 2 && req.Cols <= maxCols && (n+req.Cols-1)/req.Cols <= maxRows {
			cols = req.Cols
			rows = (n + cols - 1) / cols
		}
		p.Cols = cols
		p.Rows = rows
		for i := 0; i < n; i++ {
			c, r := i%cols, i/cols
			ox := area.X + (area.W-cols*cellW)/2 + c*cellW
			oy := area.Y + (area.H-rows*cellH)/2 + r*cellH
			p.Rects = append(p.Rects, TargetRect{X: ox + inset.Left, Y: oy + inset.Top, W: w, H: h, ZOrder: i + 1})
		}
	} else if p.Mode == "cascade:rows" {
		rows := cascadeRows
		left := n
		offset := 0
		for row := 0; row < rows; row++ {
			count := (left + rows - row - 1) / (rows - row)
			y := spread(innerArea.Y, spanY, row, rows)
			for i := 0; i < count; i++ {
				p.Rects = append(p.Rects, TargetRect{X: spread(innerArea.X, spanX, i, count), Y: y, W: w, H: h, ZOrder: offset + i + 1})
			}
			left -= count
			offset += count
		}
		if !pictureOK {
			p.Feasible = false
			p.Reason = pictureReason
		}
	} else {
		left := n
		offset := 0
		for col := 0; col < columns; col++ {
			count := (left + columns - col - 1) / (columns - col)
			x := spread(innerArea.X, spanX, col, columns)
			for i := 0; i < count; i++ {
				p.Rects = append(p.Rects, TargetRect{X: x, Y: spread(innerArea.Y, spanY, i, count), W: w, H: h, ZOrder: offset + i + 1})
			}
			left -= count
			offset += count
		}
		if !titleOK {
			p.Feasible = false
			if p.Reason != "" {
				p.Reason += "；"
			}
			p.Reason += titleReason
		}
	}
	if innerArea.W < w || innerArea.H < h {
		p.Feasible = false
		if p.Reason == "" {
			p.Reason = pictureReason
		}
	}
	p.Message = p.Reason
	if p.Message == "" {
		p.Message = fmt.Sprintf("%d 个窗口按%s排列，窗口至少 %d×%d", n, layoutModeLabel(p.Mode), w, h)
	}
	return p
}

func layoutModeLabel(mode string) string {
	for _, v := range []struct{ id, label string }{{"tile", "窗口并排"}, {"cascade:cols", "标题易切换"}, {"cascade:rows", "画面多露出"}} {
		if v.id == mode {
			return v.label
		}
	}
	return "窗口"
}

func resolveLayoutFloorAndInsets(req LayoutRequest) (int, int, FrameInsets) {
	if req.SmallWindow != nil {
		if *req.SmallWindow {
			return HardSmallFloorW, HardSmallFloorH, FrameInsets{Left: frameBorderPx, Top: frameTitlePx, Right: frameBorderPx, Bottom: frameBorderPx}
		}
		return EngineMinW, EngineMinH, FrameInsets{}
	}
	fw, fh := effectiveFloor()
	return int(fw), int(fh), activeFrameInsets()
}

func CurrentLayoutPlan(req LayoutRequest) LayoutPlan {
	// 下限用当前生效值（或请求显式指定的小窗口容器开关）：
	// 预览给界面的容量、智能推荐尺寸与方案随之变化；容器边框开启时预留外框占空。
	fw, fh, inset := resolveLayoutFloorAndInsets(req)
	p := PlanLayoutWithInsets(req, PrimaryWorkAreaRect(), fw, fh, inset)
	p.ScreenW, p.ScreenH = ScreenSize()
	return p
}

func planWindowRects(req LayoutRequest, wa windowRect) ([]windowRect, LayoutPlan) {
	fw, fh, inset := resolveLayoutFloorAndInsets(req)
	p := PlanLayoutWithInsets(req, TargetRect{X: int(wa.left), Y: int(wa.top), W: int(wa.right - wa.left), H: int(wa.bottom - wa.top)}, fw, fh, inset)
	out := make([]windowRect, len(p.Rects))
	for i, r := range p.Rects {
		out[i] = windowRect{left: int32(r.X), top: int32(r.Y), right: int32(r.X + r.W), bottom: int32(r.Y + r.H)}
	}
	return out, p
}
