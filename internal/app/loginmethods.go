package app

// 「添加账号」的登录入口清单。
//
// 以前这份清单硬编码在 web/src/components/ChannelPicker.vue 里：加一个渠道
// 要同时改 Go 和 Vue，前端还得知道"B站是网页登录、九游只能扫码"（当时的情况）。
// 现在 Go 是唯一来源，前端只负责渲染：
//
//	后端多一项 → 界面多一行
//	后端少一项 → 界面自动消失
//
// 每一步都在往"渠道自己声明能力"的方向走：清单里的渠道项，label / hint
// 来自 channel.Provider 的 Methods()，只有网易和华为这种还没迁进渠道包的
// 特殊入口才在下面手工补。

import (
	"strings"

	"skylogin/internal/channel"
)

// loginMethod 一种登录方式，前端按 kind 决定点下去打开哪个界面。
type loginMethod struct {
	Kind  string `json:"kind"`  // web | qr | sms | password | channelscan | package
	Label string `json:"label"` // 「扫码登录」
	Hint  string `json:"hint"`  // 一句话副标题
	// Method 是渠道 Method 的标识，前端点选后原样回传给后端。
	//
	// 为什么需要它：同一个渠道可以有两种同类方式（应用宝的微信扫码和 QQ 扫码
	// 都是 KindQR），只靠 kind 分不开。空表示"用第一个同类方式"，兼容旧调用。
	Method string `json:"method,omitempty"`
}

// loginEntry 「添加账号」列表里的一项。
//
// Group 为 true 表示点进去还有二级（目前只有「网易账号」：扫码 / 账号密码 / 手机验证码）。
// OnlyRefresh 为 true 表示只在"刷新已有账号凭证"时出现，不进添加列表。
type loginEntry struct {
	ID          string        `json:"id"`
	Action      string        `json:"action"`   // 前端调接口时用的标识：bilibili / m4399 / vivo / huawei / netease
	Category    string        `json:"category"` // 分类：official | channel | tools
	Label       string        `json:"label"`    // 「B站账号」
	Hint        string        `json:"hint"`     // 副标题
	Summary     string        `json:"summary,omitempty"`
	Badges      []string      `json:"badges,omitempty"`
	Initial     string        `json:"initial"` // 图标上的字
	Group       bool          `json:"group"`
	OnlyRefresh bool          `json:"onlyRefresh"`
	Methods     []loginMethod `json:"methods"`
}

// LoginEntries 生成「添加账号」的入口清单。
//
// 顺序就是界面顺序；渠道服扫码的说明文字来自 scanchen.go 的注册表，
// 所以那边加渠道时这里不用动。
func LoginEntries() []loginEntry {
	entries := make([]loginEntry, 0, 8)

	// 已注册进渠道包的三个渠道：文案与方式均取自渠道声明，附加分类/能力标签与渠道说明
	for _, item := range []struct {
		key     string
		action  string
		initial string
		badges  []string
		summary string
	}{
		{
			key:     channel.KeyVivo,
			action:  "vivo",
			initial: "V",
			badges:  []string{"纯协议", "支持小号", "自动续期"},
			summary: "推荐「账号密码（纯协议）」或「手机验证码（纯协议）」：主会话 12h 合并续期、同主号小号可一键添加与切换；新设备触发验证码时需手动点击发送，绝不自动发短信。",
		},
		{
			key:     channel.KeyM4399,
			action:  "m4399",
			initial: "4",
			badges:  []string{"纯协议", "微信/QQ扫码", "自动重登"},
			summary: "账密纯协议支持保存密码过期自动重登；手机验证码、微信扫码与 QQ 扫码均走纯 HTTP，无需在电脑安装微信、QQ 或 4399 游戏盒。",
		},
		{
			key:     channel.KeyBili,
			action:  "bilibili",
			initial: "B",
			badges:  []string{"网页登录", "自动验活"},
			summary: "在内置窗口中登录 B站账号，自动提取 access_key 并在启动前静默验活与续期。",
		},
	} {
		p, ok := channel.Lookup(item.key)
		if !ok {
			continue
		}
		methods := make([]loginMethod, 0, len(p.Methods()))
		for _, m := range p.Methods() {
			methods = append(methods, loginMethod{Kind: string(m.Kind()), Label: m.Label(), Hint: m.Hint(), Method: m.Label()})
		}
		if len(methods) == 0 {
			continue
		}
		entries = append(entries, loginEntry{
			ID:       item.key,
			Action:   item.action,
			Category: "channel",
			Label:    p.Label() + "账号",
			Hint:     entryHint(methods),
			Summary:  item.summary,
			Badges:   item.badges,
			Initial:  item.initial,
			Group:    len(methods) > 1,
			Methods:  methods,
		})
	}

	// 华为：扫码登录还没迁进渠道包（走 huawei 包 + WebView 扫码），先手工补
	entries = append(entries, loginEntry{
		ID:       "huawei",
		Action:   "huawei",
		Category: "channel",
		Label:    "华为账号",
		Hint:     "华为手机扫码获取长效 ST，启动前自动重签登录票",
		Summary:  "扫码后保存华为长效 ST，每次启动前自动重新签发 10 分钟有效的 gameAuthSign，无需频繁重扫。",
		Badges:   []string{"扫码", "自动重签"},
		Initial:  "华",
		Methods:  []loginMethod{{Kind: "qr", Label: "华为账号", Hint: "用华为手机扫码"}},
	})

	// 渠道服扫码：开的是官方登录窗，扫完按 slot7 存成对应渠道账号
	entries = append(entries, loginEntry{
		ID:       "netease-channel",
		Action:   "netease",
		Category: "tools",
		Label:    "渠道服游戏内扫码",
		Hint:     scanChannelHelp(),
		Summary:  "打开官方二维码窗，用手机渠道服客户端扫一扫即可导入整包凭证（有效期因渠道而异，适合临时快速登录或未接独立协议的渠道）。",
		Badges:   []string{"多渠道兼容", "扫码"},
		Initial:  "渠",
		Methods:  []loginMethod{{Kind: "channelscan", Label: "渠道服扫码", Hint: scanChannelHelp()}},
	})

	// 网易账号：二级菜单，扫码 / 账号密码 / 手机号验证码
	entries = append(entries, loginEntry{
		ID:       "netease",
		Action:   "netease",
		Category: "official",
		Label:    "网易官方账号",
		Hint:     "扫码 / 账号密码 / 手机验证码",
		Summary:  "官服支持自选安卓/iOS区并可创建独立副本；推荐「账号密码登录」，凭证长期有效且支持自动重登与作为扫码号的寄宿宿主。",
		Badges:   []string{"官服", "自选区/副本", "自动重登"},
		Initial:  "网",
		Group:    true,
		Methods: []loginMethod{
			{Kind: "password", Label: "账号密码登录", Hint: "长期有效，支持自动重登、自选区与提供寄宿槽（推荐）"},
			{Kind: "scan", Label: "扫码登录", Hint: "用光遇手游 / 网易大神扫码，支持宿主槽位免重扫"},
			{Kind: "sms", Label: "手机验证码登录", Hint: "输入手机号手动发短信，免记密码且支持自选区"},
		},
	})

	// 九游：手机号 + 密码、手机号 + 验证码均走纯 Go 协议直连
	if p, ok := channel.Lookup(channel.KeyUC); ok && len(p.Methods()) > 0 {
		methods := make([]loginMethod, 0, len(p.Methods()))
		for _, m := range p.Methods() {
			methods = append(methods, loginMethod{Kind: string(m.Kind()), Label: m.Label(), Hint: m.Hint(), Method: m.Label()})
		}
		entries = append(entries, loginEntry{
			ID:       channel.KeyUC,
			Action:   channel.KeyUC,
			Category: "channel",
			Label:    p.Label() + "账号",
			Hint:     entryHint(methods),
			Summary:  "推荐「手机号 + 密码」：支持 12h 定时续期、过期自动重登，以及同主号「小号管理」一键拉取/添加多个游戏账号。",
			Badges:   []string{"纯协议", "支持小号", "自动续期"},
			Initial:  "九",
			Group:    true,
			Methods:  methods,
		})
	}

	// 应用宝（YSDK）：微信 / QQ 两条扫码链路都是纯 HTTP，不开窗、不需要浏览器。
	if p, ok := channel.Lookup(channel.KeyMyapp); ok && len(p.Methods()) > 0 {
		methods := make([]loginMethod, 0, len(p.Methods()))
		for _, m := range p.Methods() {
			methods = append(methods, loginMethod{Kind: string(m.Kind()), Label: m.Label(), Hint: m.Hint(), Method: m.Label()})
		}
		entries = append(entries, loginEntry{
			ID:       channel.KeyMyapp,
			Action:   channel.KeyMyapp,
			Category: "tools",
			Label:    p.Label() + "账号",
			Hint:     entryHint(methods),
			Summary:  "纯 HTTP 微信/QQ 手机扫码（注意：当前光遇 PC 端尚无应用宝客户端实现，仅支持加号与凭证保活，暂不可直接进大厅）。",
			Badges:   []string{"纯HTTP扫码", "实验性"},
			Initial:  "应",
			Group:    true,
			Methods:  methods,
		})
	}

	return entries
}

// LoginChannels 给界面用的入口清单（包一层 map，避免前端依赖 Go 结构体字段名）。
func LoginChannels() map[string]any {
	return map[string]any{"entries": LoginEntries()}
}



// entryHint 生成入口的副标题。
//
// 只有一种方式时直接用它的说明；同类方式有多个时（比如应用宝的微信扫码和
// QQ 扫码都是 qr），把方式名全列出来——否则用户只看到第一个，会以为这个
// 渠道只能用微信。
func entryHint(methods []loginMethod) string {
	if len(methods) == 0 {
		return ""
	}
	if len(methods) == 1 {
		return methods[0].Hint
	}
	sameKind := true
	for _, m := range methods[1:] {
		if m.Kind != methods[0].Kind {
			sameKind = false
			break
		}
	}
	if !sameKind {
		// 不同类型（九游：密码 / 验证码 / 整包）用第一个的说明，二级菜单里能看全
		return methods[0].Hint
	}
	labels := make([]string, 0, len(methods))
	for _, m := range methods {
		labels = append(labels, m.Label)
	}
	return strings.Join(labels, " / ")
}


