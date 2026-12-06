package win

// Compose 式声明布局引擎的 Go 同构实现。
//
// 与 web/src/layout/composeLayout.ts 逐条对齐：DSL 语法、15 套内置模板、
// 账号绑定、Grid 分配（最大余数法）、fill/auto 占满模式、固定比例紧贴矩阵、
// Row/Column 的二遍紧贴回补（反黑缝）。
//
// 差异点：TS 全程用浮点坐标直接输出；Go 在产出每个窗口矩形时按
// 「共享边取整」策略落成整数像素——相邻窗口的公共边界用同一个浮点值
// 分别取整，因此取整后依然严丝合缝，不会重叠也不会越出工作区。

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
)

/* ────────────────────────────── 对外数据结构 ────────────────────────────── */

// ComposeRect 一个矩形区域（客户区坐标），JSON 字段与前端 Rect 对齐
type ComposeRect struct {
	X int `json:"x"`
	Y int `json:"y"`
	W int `json:"w"`
	H int `json:"h"`
}

// ComposeProps 节点属性：只允许字符串 / 数字 / 布尔三种标量
type ComposeProps map[string]interface{}

// ComposeNode DSL 解析出的一个节点树
type ComposeNode struct {
	Kind     string         `json:"kind"` // Row / Column / Slot / Grid
	Props    ComposeProps   `json:"props"`
	Children []*ComposeNode `json:"children"`
	Line     int            `json:"line"` // 源码里的 1-based 行号（报错与调试用）
}

// DockContainerConfig 多容器模式里的一个容器（一块屏幕区域 + 一套模板 + 一批账号）
type DockContainerConfig struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Monitor       string   `json:"monitor"` // "primary" | "secondary" | "custom"
	X             int      `json:"x"`
	Y             int      `json:"y"`
	W             int      `json:"w"`
	H             int      `json:"h"`
	TemplateID    string   `json:"templateId,omitempty"`
	ComposeDSL    string   `json:"composeDsl,omitempty"`
	AutoSwapFocus bool     `json:"autoSwapFocus,omitempty"`
	PrimaryAspect string   `json:"primaryAspect,omitempty"`
	AuxAspect     string   `json:"auxAspect,omitempty"`
	PrimaryKeys   []string `json:"primaryKeys,omitempty"`
	// Preset 容器预设：auto/top/right/dual/grid/custom；空 = auto。
	// 本批只透传与规整（normalizeDocks 会把空 / 非法值归成 auto），几何求解下一批再做。
	Preset string `json:"preset,omitempty"`
	// LayoutJSON 容器页记住的槽位排列（超过 64KB 或不是 JSON 对象会被规整掉），
	// 拉起容器时带过去，让容器页首帧能恢复记住的排列。
	LayoutJSON  string   `json:"layoutJson,omitempty"`
	AccountKeys []string `json:"accountKeys"`
}

// UnmarshalJSON 同时兼容前端 camelCase 的 layoutJson 与历史磁盘数据的 layout_json。
func (d *DockContainerConfig) UnmarshalJSON(data []byte) error {
	type alias DockContainerConfig
	var aux struct {
		alias
		LegacyLayoutJSON string `json:"layout_json"`
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	*d = DockContainerConfig(aux.alias)
	if d.LayoutJSON == "" && aux.LegacyLayoutJSON != "" {
		d.LayoutJSON = aux.LegacyLayoutJSON
	}
	return nil
}

// SolvedWindowRect 求解出的单个窗口矩形：客户区 + 含边框的外框
type SolvedWindowRect struct {
	AccountKey string `json:"accountKey"`
	Index      int    `json:"index"`
	X          int    `json:"x"`
	Y          int    `json:"y"`
	W          int    `json:"w"`
	H          int    `json:"h"`
	OuterX     int    `json:"outerX"`
	OuterY     int    `json:"outerY"`
	OuterW     int    `json:"outerW"`
	OuterH     int    `json:"outerH"`
	IsPrimary  bool   `json:"isPrimary"`
	SlotLabel  string `json:"slotLabel"`
}

// SolvedDock 一个容器求解后的完整结果
type SolvedDock struct {
	Dock        DockContainerConfig `json:"dock"`
	OuterRect   ComposeRect         `json:"outerRect"`
	ContentRect ComposeRect         `json:"contentRect"`
	Windows     []SolvedWindowRect  `json:"windows"`
}

// ComposeAccount 参与排布的一个账号
type ComposeAccount struct {
	AccountKey string `json:"accountKey"`
	Name       string `json:"name,omitempty"`
}

// FrameInsets 复用 layoutplan.go 中的同名类型（Left/Top/Right/Bottom 四边像素）：
// 默认 {4, 28, 4, 4}；显式传 &FrameInsets{} 表示四边全 0。

// SolveComposeOptions 求解入参
type SolveComposeOptions struct {
	DSL           string
	TemplateID    string // DSL 为空时按此查内置模板
	Accounts      []ComposeAccount
	PrimaryKeys   []string
	WorkArea      ComposeRect
	ColsOverride  int
	RowsOverride  int
	PrimaryAspect string // 主位 Slot 比例："16:9" | "16:10" | "4:3" | "1:1" | "fill"
	AuxAspect     string // 辅位 Grid 比例："fill" | "auto" | "1:1" | "4:3" | "16:9" | "16:10"
	FrameInsets   *FrameInsets
}

// frameIns 内部用的浮点求解期外框（整数）
type frameIns struct{ left, top, right, bottom int }

// fRect 求解过程中的浮点矩形（最终落整数时按共享边取整）
type fRect struct{ x, y, w, h float64 }

// defaultFrameInsets 与前端 DEFAULT_FRAME_INSETS 一致
func defaultFrameInsets() frameIns { return frameIns{4, 28, 4, 4} }

/* ────────────────────────────── 内置模板（15 套） ────────────────────────────── */

// builtinTemplateDSLs 与前端 BUILTIN_TEMPLATES 的 dsl 字段逐字对齐
var builtinTemplateDSLs = map[string]string{
	"l-top-right": `Column(gap = 6) {
  Grid(weight = 1, rows = 1, share = 3, aspect = "fill", slots = "rest")
  Row(weight = 2.6, gap = 6) {
    Slot(primary = true, weight = 2.5, aspect = "16:9")
    Grid(weight = 1, cols = 1, share = 2, aspect = "fill", slots = "rest")
  }
}`,
	"l-right-bottom": `Column(gap = 6) {
  Row(weight = 2.6, gap = 6) {
    Slot(primary = true, weight = 2.5, aspect = "16:9")
    Grid(weight = 1, cols = 1, share = 2, aspect = "fill", slots = "rest")
  }
  Grid(weight = 1, rows = 1, share = 3, aspect = "fill", slots = "rest")
}`,
	"l-top-left": `Column(gap = 6) {
  Grid(weight = 1, rows = 1, share = 3, aspect = "fill", slots = "rest")
  Row(weight = 2.6, gap = 6) {
    Grid(weight = 1, cols = 1, share = 2, aspect = "fill", slots = "rest")
    Slot(primary = true, weight = 2.5, aspect = "16:9")
  }
}`,
	"center-flank": `Row(gap = 6) {
  Grid(weight = 1, cols = 1, share = 1, aspect = "fill", slots = "rest")
  Slot(primary = true, weight = 2.6, aspect = "16:9")
  Grid(weight = 1, cols = 1, share = 1, aspect = "fill", slots = "rest")
}`,
	"u-surround": `Column(gap = 6) {
  Grid(weight = 1, rows = 1, share = 3, aspect = "fill", slots = "rest")
  Row(weight = 2.6, gap = 6) {
    Grid(weight = 1, cols = 1, share = 2, aspect = "fill", slots = "rest")
    Slot(primary = true, weight = 2.5, aspect = "16:9")
    Grid(weight = 1, cols = 1, share = 2, aspect = "fill", slots = "rest")
  }
}`,
	"focus-left": `Row(gap = 6) {
  Slot(primary = true, weight = 2.5, aspect = "16:9")
  Grid(weight = 1, cols = 1, aspect = "fill", slots = "rest")
}`,
	"focus-right": `Row(gap = 6) {
  Grid(weight = 1, cols = 1, aspect = "fill", slots = "rest")
  Slot(primary = true, weight = 2.5, aspect = "16:9")
}`,
	"focus-top": `Column(gap = 6) {
  Slot(primary = true, weight = 2.6, aspect = "16:9")
  Grid(weight = 1, rows = 1, aspect = "fill", slots = "rest")
}`,
	"focus-bottom": `Column(gap = 6) {
  Grid(weight = 1, rows = 1, aspect = "fill", slots = "rest")
  Slot(primary = true, weight = 2.6, aspect = "16:9")
}`,
	"focus-left-2col": `Row(gap = 6) {
  Slot(primary = true, weight = 1.9, aspect = "16:9")
  Grid(weight = 1, cols = 2, aspect = "fill", slots = "rest")
}`,
	"dual-focus": `Column(gap = 6) {
  Row(weight = 2, gap = 6) {
    Slot(primary = true, weight = 1, aspect = "16:9")
    Slot(primary = true, weight = 1, aspect = "16:9")
  }
  Grid(weight = 1, rows = 1, aspect = "fill", slots = "rest")
}`,
	"dual-left-stack": `Row(gap = 6) {
  Column(weight = 1.6, gap = 6) {
    Slot(primary = true, weight = 1, aspect = "16:9")
    Slot(primary = true, weight = 1, aspect = "16:9")
  }
  Grid(weight = 1, aspect = "fill", slots = "rest")
}`,
	"triple-focus": `Row(gap = 6) {
  Slot(primary = true, weight = 2.1, aspect = "16:9")
  Column(weight = 1.2, gap = 6) {
    Slot(primary = true, weight = 1, aspect = "16:9")
    Slot(primary = true, weight = 1, aspect = "16:9")
  }
  Grid(weight = 1, cols = 1, aspect = "fill", slots = "rest")
}`,
	"compact-grid": `Grid(gap = 6, cols = 0, rows = 0, aspect = "fill", slots = "all")`,
	"strip-2row":   `Grid(gap = 6, rows = 2, aspect = "fill", slots = "all")`,
}

// builtinTemplateOrder 固定文档顺序（map 遍历无序，这里保序备用）
var builtinTemplateOrder = []string{
	"l-top-right", "l-right-bottom", "l-top-left", "center-flank", "u-surround",
	"focus-left", "focus-right", "focus-top", "focus-bottom", "focus-left-2col",
	"dual-focus", "dual-left-stack", "triple-focus",
	"compact-grid", "strip-2row",
}

// BuiltinTemplateDSL 按 id 取内置模板 DSL；找不到返回空串
func BuiltinTemplateDSL(id string) string {
	return builtinTemplateDSLs[id]
}

/* ────────────────────────────── DSL 解析 ────────────────────────────── */

// stripComment 去掉一行里的注释（// 或 #，字符串字面量里的不算）
func stripComment(line string) string {
	inStr := false
	runes := []rune(line)
	for i := 0; i < len(runes); i++ {
		ch := runes[i]
		if ch == '"' || ch == '\'' {
			// 两个连续引号是转义引号，跳过
			if inStr && i+1 < len(runes) && runes[i+1] == ch {
				i++
			} else {
				inStr = !inStr
			}
		} else if !inStr && ch == '/' && i+1 < len(runes) && runes[i+1] == '/' {
			return string(runes[:i])
		} else if !inStr && ch == '#' {
			return string(runes[:i])
		}
	}
	return line
}

var (
	rePropKey   = regexp.MustCompile(`^[A-Za-z0-9_]+$`)
	rePropNum   = regexp.MustCompile(`^-?\d+(\.\d+)?$`)
	rePropIdent = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_:\-]*$`)
	reHead      = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9_]*)\s*\(([\s\S]*)\)\s*(\{)?\s*$`)
)

// parseProps 解析属性串：key = value 用逗号分隔；value 支持数字 / 布尔 / 引号字符串 / 裸标识
func parseProps(src string, lineNo int) (ComposeProps, error) {
	props := ComposeProps{}
	if strings.TrimSpace(src) == "" {
		return props, nil
	}
	// 按逗号切（属性值里不允许出现逗号，简单可靠）
	for _, part := range strings.Split(src, ",") {
		seg := strings.TrimSpace(part)
		if seg == "" {
			continue
		}
		eq := strings.Index(seg, "=")
		if eq < 0 {
			return props, fmt.Errorf("第 %d 行：属性「%s」缺少 = 号", lineNo, seg)
		}
		key := strings.TrimSpace(seg[:eq])
		raw := strings.TrimSpace(seg[eq+1:])
		if key == "" || !rePropKey.MatchString(key) {
			return props, fmt.Errorf("第 %d 行：属性名「%s」不合法", lineNo, key)
		}
		if raw == "" {
			return props, fmt.Errorf("第 %d 行：属性「%s」缺少值", lineNo, key)
		}
		var value interface{}
		if len(raw) >= 2 && ((raw[0] == '"' && raw[len(raw)-1] == '"') || (raw[0] == '\'' && raw[len(raw)-1] == '\'')) {
			value = raw[1 : len(raw)-1]
		} else if raw == "true" || raw == "false" {
			value = raw == "true"
		} else if rePropNum.MatchString(raw) {
			var f float64
			fmt.Sscanf(raw, "%g", &f)
			value = f
		} else if rePropIdent.MatchString(raw) {
			// 裸标识（如 aspect = auto）按字符串收
			value = raw
		} else {
			return props, fmt.Errorf("第 %d 行：属性「%s」的值「%s」不合法", lineNo, key, raw)
		}
		props[key] = value
	}
	return props, nil
}

// ParseComposeDSL 解析 Compose DSL。
// 语法：`节点名(key = value, ...) { 子节点 }`，叶子节点可省略大括号；
// 支持 // 与 # 单行注释。出错时返回带精确 1-based 行号的中文错误。
func ParseComposeDSL(code string) (*ComposeNode, error) {
	lines := strings.Split(strings.ReplaceAll(code, "\r\n", "\n"), "\n")
	// 兼容 \r\n 与孤立的 \r
	var clean []string
	for _, l := range lines {
		clean = append(clean, strings.TrimSuffix(l, "\r"))
	}
	// 解析栈：每层是「已打开、等待子节点的节点」
	var stack []*ComposeNode
	var root *ComposeNode

	for i, raw := range clean {
		lineNo := i + 1
		line := strings.TrimSpace(stripComment(raw))
		if line == "" {
			continue
		}
		if line == "}" {
			if len(stack) == 0 {
				return nil, fmt.Errorf("第 %d 行：多余的 }（没有未闭合的节点）", lineNo)
			}
			stack = stack[:len(stack)-1]
			continue
		}
		m := reHead.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("第 %d 行：无法识别的语法「%s」", lineNo, line)
		}
		name := m[1]
		if name != "Row" && name != "Column" && name != "Slot" && name != "Grid" {
			return nil, fmt.Errorf("第 %d 行：未知节点「%s」（只允许 Row / Column / Slot / Grid）", lineNo, name)
		}
		props, err := parseProps(m[2], lineNo)
		if err != nil {
			return nil, err
		}
		hasBlock := m[3] != ""
		// 容器节点必须有块；Slot / Grid 一般是叶子，但写成带空块也允许
		if !hasBlock && (name == "Row" || name == "Column") {
			return nil, fmt.Errorf("第 %d 行：%s 是容器节点，必须带 { ... } 块", lineNo, name)
		}
		node := &ComposeNode{Kind: name, Props: props, Line: lineNo}
		if len(stack) > 0 {
			top := stack[len(stack)-1]
			top.Children = append(top.Children, node)
		} else if root != nil {
			return nil, fmt.Errorf("第 %d 行：只允许一个根节点", lineNo)
		} else {
			root = node
		}
		if hasBlock {
			stack = append(stack, node)
		}
	}

	if len(stack) > 0 {
		open := stack[len(stack)-1]
		return nil, fmt.Errorf("第 %d 行：节点 %s（第 %d 行）缺少闭合 }", len(clean), open.Kind, open.Line)
	}
	if root == nil {
		return nil, fmt.Errorf("内容为空：至少需要一个节点")
	}
	return root, nil
}

/* ────────────────────────────── 账号绑定 ────────────────────────────── */

type assignedSlot struct {
	node     *ComposeNode
	accounts []ComposeAccount // 该节点收到的账号（Grid 可能多个）
}

// propBool / propNum / propStr 安全取属性
func propBool(p ComposeProps, k string) bool { b, _ := p[k].(bool); return b }
func propNum(p ComposeProps, k string, def float64) float64 {
	if f, ok := p[k].(float64); ok && f >= 0 {
		return f
	}
	return def
}
func propStr(p ComposeProps, k string) string { s, _ := p[k].(string); return s }

// collectAssignments 深度优先收集节点及绑定账号
func collectAssignments(node *ComposeNode, accounts []ComposeAccount, primaryKeys []string) []assignedSlot {
	var out []assignedSlot
	used := map[string]bool{}

	// 1) 先收集所有 Slot 节点（前序遍历，与前端一致）
	var slots []*ComposeNode
	var walk func(n *ComposeNode)
	walk = func(n *ComposeNode) {
		if n.Kind == "Slot" {
			slots = append(slots, n)
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(node)

	// 2) 主位账号：primaryKeys 里真实存在的按顺序进主位 Slot
	var primary []string
	for _, k := range primaryKeys {
		for _, a := range accounts {
			if a.AccountKey == k {
				primary = append(primary, k)
				break
			}
		}
	}
	type bind struct {
		node    *ComposeNode
		account *ComposeAccount
	}
	bindList := make([]bind, len(slots))
	pi := 0
	for i, sn := range slots {
		if propBool(sn.Props, "primary") && pi < len(primary) {
			for _, a := range accounts {
				if a.AccountKey == primary[pi] {
					acct := a
					bindList[i] = bind{node: sn, account: &acct}
					break
				}
			}
			used[primary[pi]] = true
			pi++
		}
	}
	// 3) 不足的由剩余前排账号补齐
	ai := 0
	for i := range bindList {
		if bindList[i].account != nil {
			continue
		}
		for ai < len(accounts) && used[accounts[ai].AccountKey] {
			ai++
		}
		if ai < len(accounts) {
			acct := accounts[ai]
			bindList[i].node = slots[i]
			bindList[i].account = &acct
			used[acct.AccountKey] = true
			ai++
		}
	}
	for _, b := range bindList {
		if b.account != nil {
			out = append(out, assignedSlot{node: b.node, accounts: []ComposeAccount{*b.account}})
		}
	}

	// 4) 剩余账号按序分给 Grid（slots = "all" 的 Grid 在没有任何 Slot 绑定时拿全部账号）
	var grids []*ComposeNode
	var walkGrid func(n *ComposeNode)
	walkGrid = func(n *ComposeNode) {
		if n.Kind == "Grid" {
			grids = append(grids, n)
		}
		for _, c := range n.Children {
			walkGrid(c)
		}
	}
	walkGrid(node)
	if len(grids) > 0 {
		// 每个 Grid 按 share 比例分配剩余账号；"all" 且无 Slot 绑定时拿全部
		allMode := false
		for _, g := range grids {
			if propStr(g.Props, "slots") == "all" && len(out) == 0 {
				allMode = true
				break
			}
		}
		pool := accounts
		if !allMode {
			pool = nil
			for _, a := range accounts {
				if !used[a.AccountKey] {
					pool = append(pool, a)
				}
			}
		}
		if len(pool) > 0 {
			shares := make([]float64, len(grids))
			for i, g := range grids {
				if f, ok := g.Props["share"].(float64); ok && f > 0 {
					shares[i] = f
				} else {
					shares[i] = 1
				}
			}
			alloc := make([]int, len(grids))
			if len(pool) < len(grids) {
				// 账号数少于 Grid 数：优先分给 share 更高的 Grid（同分按文档顺序）
				order := make([]int, len(grids))
				for i := range order {
					order[i] = i
				}
				for a := 1; a < len(order); a++ {
					for b := a; b > 0; b-- {
						x, y := order[b-1], order[b]
						if shares[y] > shares[x] || (shares[y] == shares[x] && y < x) {
							order[b-1], order[b] = y, x
						} else {
							break
						}
					}
				}
				for k := 0; k < len(pool); k++ {
					alloc[order[k]] = 1
				}
			} else {
				// 最大余数法按 share 比例分配，保证每个 Grid 至少 1 个且总数精确相等
				sumShare := 0.0
				for _, s := range shares {
					sumShare += s
				}
				ideals := make([]float64, len(grids))
				rems := make([]float64, len(grids))
				total := 0
				for i, s := range shares {
					ideals[i] = float64(len(pool)) * s / sumShare
					rems[i] = ideals[i] - math.Floor(ideals[i])
					alloc[i] = int(math.Floor(ideals[i]))
					if alloc[i] < 1 {
						alloc[i] = 1
					}
					total += alloc[i]
				}
				for total < len(pool) {
					best := 0
					for i := 1; i < len(grids); i++ {
						if rems[i] > rems[best] {
							best = i
						}
					}
					alloc[best]++
					rems[best] = -1
					total++
				}
				for total > len(pool) {
					worst := -1
					for i := range grids {
						if alloc[i] > 1 && (worst == -1 || rems[i] < rems[worst]) {
							worst = i
						}
					}
					if worst == -1 {
						break
					}
					alloc[worst]--
					total--
				}
			}
			offset := 0
			for i, g := range grids {
				take := alloc[i]
				if take > 0 {
					end := offset + take
					if end > len(pool) {
						end = len(pool)
					}
					slice := pool[offset:end]
					offset += len(slice)
					if len(slice) > 0 {
						out = append(out, assignedSlot{node: g, accounts: slice})
					}
				}
			}
		}
	}
	return out
}

/* ────────────────────────────── Grid 求解 ────────────────────────────── */

// aspectRatio 解析 "16:9" / "auto" 比例串为宽高比（宽 / 高）
func aspectRatio(raw interface{}) float64 {
	s := ""
	switch v := raw.(type) {
	case string:
		s = v
	case float64:
		s = fmt.Sprintf("%g", v)
	case bool:
		s = fmt.Sprintf("%v", v)
	}
	if s == "" || s == "auto" {
		return 16.0 / 9 // auto 时求解器另行钳制
	}
	// 形如 16:9 / 16x9 / 16X9 的比例写法
	trimmed := strings.TrimSpace(s)
	for _, sep := range []string{":", "x", "X"} {
		if strings.Count(trimmed, sep) == 1 {
			parts := strings.SplitN(trimmed, sep, 2)
			var x, y float64
			if _, err := fmt.Sscanf(parts[0], "%g", &x); err == nil {
				if _, err2 := fmt.Sscanf(parts[1], "%g", &y); err2 == nil && y > 0 {
					return x / y
				}
			}
		}
	}
	var n float64
	if _, err := fmt.Sscanf(s, "%g", &n); err == nil && n > 0 {
		return n
	}
	return 16.0 / 9
}

type gridParams struct {
	gap    float64
	cols   int
	rows   int
	aspect string
	weight float64
}

func gridParamsOf(node *ComposeNode, opts *SolveComposeOptions) gridParams {
	aspect := "fill"
	if s := propStr(node.Props, "aspect"); s != "" {
		aspect = s
	}
	if opts.AuxAspect != "" {
		aspect = opts.AuxAspect
	}
	cols := int(propNum(node.Props, "cols", 0))
	rows := int(propNum(node.Props, "rows", 0))
	if opts.ColsOverride > 0 {
		cols = opts.ColsOverride
	}
	if opts.RowsOverride > 0 {
		rows = opts.RowsOverride
	}
	return gridParams{
		gap:    propNum(node.Props, "gap", 6),
		cols:   cols,
		rows:   rows,
		aspect: aspect,
		weight: propNum(node.Props, "weight", 1),
	}
}

// buildEvenRowCounts 构造把 n 个窗口均分到 r 行的每行数量数组
func buildEvenRowCounts(n, r int) []int {
	rows := r
	if rows > n {
		rows = n
	}
	if rows < 1 {
		rows = 1
	}
	base := n / rows
	rem := n % rows
	out := make([]int, rows)
	for i := range out {
		if i < rem {
			out[i] = base + 1
		} else {
			out[i] = base
		}
	}
	return out
}

// emitWindow 把一个浮点外框按「共享边取整」落成整数窗口矩形。
// fx0/fy0/fx1/fy1 是外框四条边的浮点坐标；相邻窗口共享的边用同一浮点值，
// 因此取整后天然严丝合缝：不重叠、不越界。
func emitWindow(accountKey string, index int, fx0, fy0, fx1, fy1 float64, ins frameIns, isPrimary bool) SolvedWindowRect {
	ox := int(math.Round(fx0))
	oy := int(math.Round(fy0))
	ow := int(math.Round(fx1)) - ox
	oh := int(math.Round(fy1)) - oy
	if ow < 1 {
		ow = 1
	}
	if oh < 1 {
		oh = 1
	}
	cw := ow - ins.left - ins.right
	ch := oh - ins.top - ins.bottom
	if cw < 1 {
		cw = 1
	}
	if ch < 1 {
		ch = 1
	}
	return SolvedWindowRect{
		AccountKey: accountKey,
		Index:      index,
		X:          ox + ins.left,
		Y:          oy + ins.top,
		W:          cw,
		H:          ch,
		OuterX:     ox,
		OuterY:     oy,
		OuterW:     ow,
		OuterH:     oh,
		IsPrimary:  isPrimary,
		SlotLabel:  fmt.Sprintf("%d", index+1),
	}
}

// gridResult Grid 求解结果
type gridResult struct {
	windows []SolvedWindowRect
	packedW float64
	packedH float64
}

// solveGrid Grid 求解：fill/auto 模式下 100% 占满容器（尾行自动拉满），固定比例下紧贴矩阵
func solveGrid(node *ComposeNode, region fRect, bound []ComposeAccount, opts *SolveComposeOptions, ins frameIns, labelStart int) gridResult {
	p := gridParamsOf(node, opts)
	n := len(bound)
	if n <= 0 || region.w <= 0 || region.h <= 0 {
		return gridResult{}
	}
	insW := float64(ins.left + ins.right)
	insH := float64(ins.top + ins.bottom)
	effAspect := p.aspect
	if effAspect == "" {
		effAspect = "fill"
	}

	/* ── 占满容器模式（fill / auto）：零黑边、尾行铺满 ── */
	if effAspect == "fill" || effAspect == "auto" {
		var rowCounts []int
		if p.rows > 0 && p.cols <= 0 {
			rowCounts = buildEvenRowCounts(n, p.rows)
		} else if p.cols > 0 {
			rows := (n + p.cols - 1) / p.cols
			left := n
			for ri := 0; ri < rows; ri++ {
				take := p.cols
				if left < take {
					take = left
				}
				rowCounts = append(rowCounts, take)
				left -= take
			}
		} else {
			// 自由网格：按账号数量选择目标单格比例（9+ 偏近 1:1，6~8 偏 4:3，≤5 偏 16:9）
			targetRatio := 16.0 / 9
			if effAspect == "auto" {
				if n >= 9 {
					targetRatio = 1.15
				} else if n >= 6 {
					targetRatio = 4.0 / 3
				}
			}
			bestCounts := []int{n}
			bestErr := math.Inf(1)
			for r := 1; r <= n; r++ {
				counts := buildEvenRowCounts(n, r)
				oh := (region.h - float64(len(counts)-1)*p.gap) / float64(len(counts))
				maxCols := 0
				for _, c := range counts {
					if c > maxCols {
						maxCols = c
					}
				}
				ow := (region.w - float64(maxCols-1)*p.gap) / float64(maxCols)
				if oh <= insH+4 || ow <= insW+4 {
					continue
				}
				cellRatio := (ow - insW) / math.Max(1, oh-insH)
				if cellRatio < 0.1 {
					cellRatio = 0.1
				}
				err := math.Abs(math.Log(cellRatio / targetRatio))
				if err < bestErr {
					bestErr = err
					bestCounts = counts
				}
			}
			rowCounts = bestCounts
		}

		r := len(rowCounts)
		oh := (region.h - float64(r-1)*p.gap) / float64(r)
		var windows []SolvedWindowRect
		idx := 0
		for ri := 0; ri < r; ri++ {
			rowN := rowCounts[ri]
			ow := (region.w - float64(rowN-1)*p.gap) / float64(rowN)
			fy0 := region.y + float64(ri)*(oh+p.gap)
			fy1 := fy0 + oh
			for ci := 0; ci < rowN && idx < n; ci++ {
				acc := bound[idx]
				fx0 := region.x + float64(ci)*(ow+p.gap)
				fx1 := fx0 + ow
				windows = append(windows, emitWindow(acc.AccountKey, labelStart+idx, fx0, fy0, fx1, fy1, ins, false))
				idx++
			}
		}
		return gridResult{windows: windows, packedW: region.w, packedH: region.h}
	}

	/* ── 固定比例模式（1:1 / 4:3 / 16:9 / 16:10） ── */
	ratio := aspectRatio(effAspect)
	count := n
	if p.cols > 0 && p.rows > 0 {
		count = p.cols * p.rows
	}

	// 候选 (c, r)：cols/rows 都指定时唯一；否则枚举 1..n
	type cr struct{ c, r int }
	var candidates []cr
	if p.cols > 0 && p.rows > 0 {
		candidates = append(candidates, cr{p.cols, p.rows})
	} else if p.cols > 0 {
		r := (n + p.cols - 1) / p.cols
		for rr := r - 1; rr <= r+1; rr++ {
			if rr >= 1 {
				candidates = append(candidates, cr{p.cols, rr})
			}
		}
	} else if p.rows > 0 {
		c := (n + p.rows - 1) / p.rows
		for cc := c - 1; cc <= c+1; cc++ {
			if cc >= 1 {
				candidates = append(candidates, cr{cc, p.rows})
			}
		}
	} else {
		for c := 1; c <= n; c++ {
			for r := 1; r <= n; r++ {
				if c*r >= n {
					candidates = append(candidates, cr{c, r})
				}
			}
		}
	}

	// 对每个候选算单窗尺寸，最大化总有效画面面积；面积相近（差 < 0.1%）时
	// 优先空位少、再优先比例更贴近目标
	var best struct {
		c, r int
		ow   float64
		oh   float64
	}
	hasBest := false
	bestScore := -1.0
	bestEmpty := math.Inf(1)
	bestRatioDiff := math.Inf(1)
	for _, cand := range candidates {
		if cand.c*cand.r < count {
			continue
		}
		// 每列 / 每行都要各自扣掉一份外框：总宽 = c*ow + (c-1)*gap 才不越界
		availW := (region.w-float64(cand.c-1)*p.gap)/float64(cand.c) - insW
		availH := (region.h-float64(cand.r-1)*p.gap)/float64(cand.r) - insH
		if availW <= 0 || availH <= 0 {
			continue
		}
		// 先按高度摊：每行高 = 可用高，再按比例推宽
		ih := availH
		iw := ih * ratio
		// 宽度放不下就按宽度钳
		if iw > availW {
			iw = availW
			ih = iw / ratio
		}
		if iw <= 0 || ih <= 0 {
			continue
		}
		score := float64(n) * iw * ih
		empty := cand.c*cand.r - n
		ratioDiff := math.Abs(iw/ih - ratio)
		better := score > bestScore*1.001 ||
			(score > bestScore*0.999 && float64(empty) < bestEmpty) ||
			(score > bestScore*0.999 && float64(empty) == bestEmpty && ratioDiff < bestRatioDiff)
		if better {
			best.c, best.r = cand.c, cand.r
			best.ow = iw + insW
			best.oh = ih + insH
			bestScore = score
			bestEmpty = float64(empty)
			bestRatioDiff = ratioDiff
			hasBest = true
		}
	}
	if !hasBest {
		return gridResult{}
	}

	// 紧密拼装：整个矩阵居中于区域，相邻窗口之间只有 gap
	totalW := float64(best.c)*best.ow + float64(best.c-1)*p.gap
	totalH := float64(best.r)*best.oh + float64(best.r-1)*p.gap
	originX := region.x + math.Max(0, (region.w-totalW)/2)
	originY := region.y + math.Max(0, (region.h-totalH)/2)

	var windows []SolvedWindowRect
	for i, acc := range bound {
		col := i % best.c
		row := i / best.c
		fx0 := originX + float64(col)*(best.ow+p.gap)
		fy0 := originY + float64(row)*(best.oh+p.gap)
		windows = append(windows, emitWindow(acc.AccountKey, labelStart+i, fx0, fy0, fx0+best.ow, fy0+best.oh, ins, false))
	}
	return gridResult{windows: windows, packedW: totalW, packedH: totalH}
}

/* ────────────────────────────── 节点树递归求解 ────────────────────────────── */

type solveCtx struct {
	opts       *SolveComposeOptions
	insets     frameIns
	assign     map[*ComposeNode][]ComposeAccount
	primarySet map[string]bool
	labelSeq   int
}

// solveNode 递归求解一颗节点树在 region 内的摆法。
// Row/Column 内部做「固定需求 + 权重分剩余」的紧贴拼装，
// 并做二遍 Grid 紧贴回补消除主辅黑缝。
func solveNode(node *ComposeNode, region fRect, ctx *solveCtx) []SolvedWindowRect {
	bound := ctx.assign[node]

	if node.Kind == "Slot" {
		if len(bound) == 0 {
			return nil // 多余 Slot 不占空间
		}
		acc := bound[0]
		i := ctx.labelSeq
		ctx.labelSeq++
		isPrimary := propBool(node.Props, "primary") || ctx.primarySet[acc.AccountKey]
		// Slot 窗口填满分到的区域（外框 = 区域，客户区扣掉 insets）：
		// 比例只参与空间分配，不在这里留黑缝
		return []SolvedWindowRect{
			emitWindow(acc.AccountKey, i, region.x, region.y, region.x+region.w, region.y+region.h, ctx.insets, isPrimary),
		}
	}

	if node.Kind == "Grid" {
		res := solveGrid(node, region, bound, ctx.opts, ctx.insets, ctx.labelSeq)
		ctx.labelSeq += len(res.windows)
		return res.windows
	}

	// Row / Column：主轴分别是 x / y
	mainX := node.Kind == "Row"
	gap := propNum(node.Props, "gap", 6)
	regionMain := region.w
	regionCross := region.h
	if !mainX {
		regionMain = region.h
		regionCross = region.w
	}

	type childPlan struct {
		node          *ComposeNode
		bound         []ComposeAccount
		active        bool
		flexible      bool
		demand        float64 // 固定需求（主轴 px），flexible 时为 0
		naturalDemand float64 // Slot 的未钳制自然比例需求
		weight        float64
	}
	// 节点自身或任意后代是否绑到了账号（决定容器要不要折叠）
	var hasBound func(n *ComposeNode) bool
	hasBound = func(n *ComposeNode) bool {
		if len(ctx.assign[n]) > 0 {
			return true
		}
		for _, c := range n.Children {
			if hasBound(c) {
				return true
			}
		}
		return false
	}

	plans := make([]childPlan, 0, len(node.Children))
	for _, child := range node.Children {
		cb := ctx.assign[child]
		active := hasBound(child)
		// Slot 有效比例：优先用 opts.PrimaryAspect，再回退节点 props.aspect
		slotAspect := ""
		if child.Kind == "Slot" {
			if ctx.opts.PrimaryAspect != "" {
				slotAspect = ctx.opts.PrimaryAspect
			} else if s := propStr(child.Props, "aspect"); s != "" {
				slotAspect = s
			} else {
				slotAspect = "16:9"
			}
		}
		// Slot 带非 fill 的比例且活跃 → 固定需求；fill 或 Grid / 容器一律权重弹性分配
		isFixedSlot := child.Kind == "Slot" && active && slotAspect != "" && slotAspect != "fill"
		var demand float64
		if isFixedSlot {
			ratio := aspectRatio(slotAspect)
			if slotAspect == "auto" {
				ratio = math.Min(21.0/9, math.Max(4.0/3, ratio))
			}
			insW := float64(ctx.insets.left + ctx.insets.right)
			insH := float64(ctx.insets.top + ctx.insets.bottom)
			// 交叉轴贴满、主轴按比例推出来的自然需求
			if mainX {
				demand = (regionCross-insH)*ratio + insW
			} else {
				demand = (regionCross-insW)/ratio + insH
			}
		}
		plans = append(plans, childPlan{
			node:          child,
			bound:         cb,
			active:        active,
			flexible:      !isFixedSlot,
			demand:        demand,
			naturalDemand: demand,
			weight:        1.0,
		})
		if f, ok := child.Props["weight"].(float64); ok && f > 0 {
			plans[len(plans)-1].weight = f
		}
	}

	var actives []childPlan
	var activeIdx []int
	for i, p := range plans {
		if p.active {
			actives = append(actives, p)
			activeIdx = append(activeIdx, i)
		}
	}
	// 后续直接在 actives 上改 demand/尺寸
	if len(actives) == 0 {
		return nil
	}
	gaps := float64(len(actives)-1) * gap
	availMain := regionMain - gaps
	if availMain < 0 {
		availMain = 0
	}
	shareBase := 0.0
	for _, p := range actives {
		shareBase += p.weight
	}

	// 权重份额上限：Slot 的比例需求超过自己的份额时被钳回，
	// 保证弹性兄弟（Grid）保住自己的空间；低于份额时富余自然让渡给 Grid
	for i := range actives {
		share := actives[i].weight / shareBase * availMain
		if !actives[i].flexible {
			actives[i].demand = math.Min(actives[i].demand, share)
		} else {
			actives[i].demand = 0
		}
	}

	fixedDemand := 0.0
	for _, p := range actives {
		fixedDemand += p.demand
	}
	remaining := availMain - fixedDemand
	if remaining < 0 {
		remaining = 0
	}
	flexWeightSum := 0.0
	for _, p := range actives {
		if p.flexible {
			flexWeightSum += p.weight
		}
	}

	// 第一遍：初始主轴尺寸
	sizes := make([]float64, len(actives))
	for i, p := range actives {
		if p.flexible {
			if flexWeightSum > 0 {
				sizes[i] = p.weight / flexWeightSum * remaining
			} else {
				sizes[i] = p.demand
			}
		} else {
			sizes[i] = p.demand
		}
	}

	// 第二遍紧贴回补：若既有 Grid 又有非 Grid 兄弟（Slot / 嵌套容器），
	// Grid 实际摆完若没撑满自己分到的主轴宽度/高度，把富余回补给非 Grid 兄弟，消除主辅间大黑缝
	hasGrid, hasNonGrid := false, false
	for _, p := range actives {
		if p.node.Kind == "Grid" {
			hasGrid = true
		} else {
			hasNonGrid = true
		}
	}
	if hasGrid && hasNonGrid {
		surplus := 0.0
		for idx := range actives {
			if actives[idx].node.Kind != "Grid" {
				continue
			}
			var sub fRect
			if mainX {
				sub = fRect{0, region.y, sizes[idx], region.h}
			} else {
				sub = fRect{region.x, 0, region.w, sizes[idx]}
			}
			res := solveGrid(actives[idx].node, sub, actives[idx].bound, ctx.opts, ctx.insets, ctx.labelSeq)
			packedMain := res.packedW
			if !mainX {
				packedMain = res.packedH
			}
			packedMain = math.Ceil(packedMain)
			if packedMain > 0 && packedMain < sizes[idx]-1 {
				surplus += sizes[idx] - packedMain
				sizes[idx] = packedMain
			}
		}

		if surplus > 0.5 {
			caps := make([]float64, len(actives))
			for idx, p := range actives {
				if p.node.Kind == "Slot" && p.naturalDemand > 0 {
					caps[idx] = math.Max(sizes[idx], p.naturalDemand)
				} else {
					caps[idx] = math.Inf(1)
				}
			}
			left := surplus
			for round := 0; round < len(actives) && left > 0.01; round++ {
				type recv struct {
					idx int
					w   float64
				}
				var receivers []recv
				for idx, p := range actives {
					if p.node.Kind != "Grid" && sizes[idx] < caps[idx]-0.01 {
						receivers = append(receivers, recv{idx, p.weight})
					}
				}
				if len(receivers) == 0 {
					break
				}
				wSum := 0.0
				for _, r := range receivers {
					wSum += r.w
				}
				if wSum <= 0 {
					break
				}
				nextLeft := 0.0
				for _, r := range receivers {
					add := r.w / wSum * left
					room := caps[r.idx] - sizes[r.idx]
					if add > room {
						sizes[r.idx] = caps[r.idx]
						nextLeft += add - room
					} else {
						sizes[r.idx] += add
					}
				}
				left = nextLeft
			}
		}
	}

	// 兜底摊平：若本层活跃子项里没有任何 Grid（没有可回补的对象），
	// 把主轴剩余空间按权重摊给所有子项，彻底消除纯 Slot 容器居中带来的黑缝。
	// 有 Grid 时富余已由上面的回补逻辑处理，这里不会再触发（剩余≈0）。
	if !hasGrid {
		total := gaps
		for _, v := range sizes {
			total += v
		}
		slack := regionMain - total
		if slack > 0.5 && shareBase > 0 {
			for i := range actives {
				sizes[i] += actives[i].weight / shareBase * slack
			}
		}
	}

	// 依次贴着摆；总占用小于区域时整块居中（消除单边大黑缝）
	packed := gaps
	for _, v := range sizes {
		packed += v
	}
	var cursor float64
	if packed < regionMain-0.5 {
		if mainX {
			cursor = region.x + math.Max(0, (region.w-packed)/2)
		} else {
			cursor = region.y + math.Max(0, (region.h-packed)/2)
		}
	} else if mainX {
		cursor = region.x
	} else {
		cursor = region.y
	}

	var out []SolvedWindowRect
	for idx, p := range actives {
		size := sizes[idx]
		var sub fRect
		if mainX {
			sub = fRect{cursor, region.y, size, region.h}
		} else {
			sub = fRect{region.x, cursor, region.w, size}
		}
		if size > 0 {
			out = append(out, solveNode(p.node, sub, ctx)...)
		}
		cursor += size + gap
	}
	return out
}

/* ────────────────────────────── 对外求解入口 ────────────────────────────── */

// SolveComposeLayout 核心求解：DSL + 账号列表 + 工作区 → 每个窗口的精确矩形。
// DSL 为空且 TemplateID 非空时自动查内置模板；都为空或解析失败时
// 回退内置 compact-grid，并在返回的 error 里带说明（窗口结果仍正常返回）。
func SolveComposeLayout(opts SolveComposeOptions) ([]SolvedWindowRect, error) {
	ins := defaultFrameInsets()
	if opts.FrameInsets != nil {
		ins = frameIns{opts.FrameInsets.Left, opts.FrameInsets.Top, opts.FrameInsets.Right, opts.FrameInsets.Bottom}
	}

	code := opts.DSL
	var fallback error
	if strings.TrimSpace(code) == "" && opts.TemplateID != "" {
		code = BuiltinTemplateDSL(opts.TemplateID)
	}
	if strings.TrimSpace(code) == "" {
		// DSL 与 TemplateID 都为空：回退紧凑平铺，Windows 侧仍正常返回结果
		code = BuiltinTemplateDSL("compact-grid")
		fallback = fmt.Errorf("未提供布局代码（DSL 与 TemplateID 均为空），已回退内置模板 compact-grid")
	}
	root, err := ParseComposeDSL(code)
	if err != nil {
		root = nil
		if fallback == nil {
			fallback = fmt.Errorf("布局代码解析失败已回退内置模板 compact-grid：%v", err)
		} else {
			fallback = fmt.Errorf("%v；且模板解析失败：%v", fallback, err)
		}
		root, err = ParseComposeDSL(BuiltinTemplateDSL("compact-grid"))
		if err != nil {
			return nil, fmt.Errorf("内置模板损坏：%v", err)
		}
	}

	assignList := collectAssignments(root, opts.Accounts, opts.PrimaryKeys)
	assign := make(map[*ComposeNode][]ComposeAccount, len(assignList))
	for _, a := range assignList {
		assign[a.node] = a.accounts
	}
	primarySet := make(map[string]bool, len(opts.PrimaryKeys))
	for _, k := range opts.PrimaryKeys {
		primarySet[k] = true
	}
	ctx := &solveCtx{
		opts:       &opts,
		insets:     ins,
		assign:     assign,
		primarySet: primarySet,
	}
	workArea := fRect{float64(opts.WorkArea.X), float64(opts.WorkArea.Y), float64(opts.WorkArea.W), float64(opts.WorkArea.H)}
	windows := solveNode(root, workArea, ctx)
	if windows == nil {
		windows = []SolvedWindowRect{}
	}
	return windows, fallback
}

// monitorRect 按 monitor 标识挑显示器工作区；没有任何显示器信息时给默认 1920x1040
func monitorRect(monitor string, monitors []ComposeRect) ComposeRect {
	if len(monitors) > 0 {
		switch monitor {
		case "secondary":
			if len(monitors) > 1 {
				return monitors[1]
			}
			return monitors[0]
		default: // primary / custom / 空
			return monitors[0]
		}
	}
	return ComposeRect{X: 0, Y: 0, W: 1920, H: 1040}
}

// clampDockToConnectedMonitors 将容器外框夹紧到当前已连接的显示器工作区内；
// 若容器保存时所在的副屏已拔掉（中心未落在任何已连接屏内，且无明显交集），则自动回退到主屏。
// 注意：仅修正运行时外框，不修改磁盘上保存的原始坐标配置。
func clampDockToConnectedMonitors(rect ComposeRect, monitors []ComposeRect, fallbackIdx int) ComposeRect {
	if len(monitors) == 0 {
		return rect
	}
	w := rect.W
	h := rect.H
	if w <= 0 {
		w = 960
	}
	if h <= 0 {
		h = 640
	}
	cx := rect.X + w/2
	cy := rect.Y + h/2

	matched := -1
	for i, m := range monitors {
		if cx >= m.X && cx < m.X+m.W && cy >= m.Y && cy < m.Y+m.H {
			matched = i
			break
		}
	}
	if matched < 0 {
		minOverlapW := w / 2
		if minOverlapW > 120 {
			minOverlapW = 120
		}
		minOverlapH := h / 2
		if minOverlapH > 80 {
			minOverlapH = 80
		}
		for i, m := range monitors {
			ox := min(rect.X+w, m.X+m.W) - max(rect.X, m.X)
			oy := min(rect.Y+h, m.Y+m.H) - max(rect.Y, m.Y)
			if ox >= minOverlapW && oy >= minOverlapH {
				matched = i
				break
			}
		}
	}

	if matched >= 0 {
		m := monitors[matched]
		if w > m.W {
			w = m.W
		}
		if h > m.H {
			h = m.H
		}
		x := max(m.X, min(rect.X, m.X+m.W-w))
		y := max(m.Y, min(rect.Y, m.Y+m.H-h))
		return ComposeRect{X: x, Y: y, W: w, H: h}
	}

	primary := monitors[0]
	if w > primary.W {
		w = primary.W
	}
	if h > primary.H {
		h = primary.H
	}
	offset := (fallbackIdx % 5) * 36
	x := max(primary.X, min(primary.X+offset, primary.X+primary.W-w))
	y := max(primary.Y, min(primary.Y+offset, primary.Y+primary.H-h))
	return ComposeRect{X: x, Y: y, W: w, H: h}
}

// SolveDocksLayout 多容器求解：每个容器预留顶栏 34px、内边距 8px，
// 在各自 contentRect 里独立求解分配给它的账号。
// 外框规则：dock 自带宽高则原样尊重（并按当前已连接屏幕兜底防越界）；
// 宽高缺失时按 monitor 填对应显示器的完整工作区。
func SolveDocksLayout(docks []DockContainerConfig, accounts []ComposeAccount, monitors []ComposeRect) []SolvedDock {
	byKey := map[string]ComposeAccount{}
	for _, a := range accounts {
		byKey[a.AccountKey] = a
	}
	out := make([]SolvedDock, 0, len(docks))
	fallbackIdx := 0
	for _, dock := range docks {
		pad := 8
		topBar := 34
		var outerRect ComposeRect
		if dock.W <= 0 || dock.H <= 0 {
			outerRect = monitorRect(dock.Monitor, monitors)
		} else {
			rawRect := ComposeRect{X: dock.X, Y: dock.Y, W: dock.W, H: dock.H}
			outerRect = clampDockToConnectedMonitors(rawRect, monitors, fallbackIdx)
			if outerRect.X != rawRect.X || outerRect.Y != rawRect.Y {
				fallbackIdx++
			}
		}
		contentRect := ComposeRect{
			X: outerRect.X + pad,
			Y: outerRect.Y + topBar + pad,
			W: outerRect.W - pad*2,
			H: outerRect.H - topBar - pad*2,
		}
		if contentRect.W < 0 {
			contentRect.W = 0
		}
		if contentRect.H < 0 {
			contentRect.H = 0
		}
		var bound []ComposeAccount
		for _, k := range dock.AccountKeys {
			if a, ok := byKey[k]; ok {
				bound = append(bound, a)
			}
		}
		tpl := dock.ComposeDSL
		if strings.TrimSpace(tpl) == "" {
			tpl = BuiltinTemplateDSL(dock.TemplateID)
		}
		if strings.TrimSpace(tpl) == "" {
			tpl = BuiltinTemplateDSL("compact-grid")
		}
		// 容器内子窗外框留足 2/24/2/2：保证容器小标题条不遮挡画面
		windows, _ := SolveComposeLayout(SolveComposeOptions{
			DSL:           tpl,
			Accounts:      bound,
			PrimaryKeys:   dock.PrimaryKeys,
			PrimaryAspect: dock.PrimaryAspect,
			AuxAspect:     dock.AuxAspect,
			WorkArea:      contentRect,
			FrameInsets:   &FrameInsets{Left: 2, Top: 24, Right: 2, Bottom: 2},
		})
		out = append(out, SolvedDock{
			Dock:        dock,
			OuterRect:   outerRect,
			ContentRect: contentRect,
			Windows:     windows,
		})
	}
	return out
}
