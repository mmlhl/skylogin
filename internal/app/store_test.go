package app

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"testing"
)

// 回归：早期 B站 登录把 float64 uid 用 fmt.Sprint 存成了科学计数法
// （"4.13918109e+08"），游戏服务器认不了。loadAccounts 读档时必须
// 把它修回整数形式并回写文件，current.txt 里的同款坏 id 也要一起修。
func TestLoadAccountsRepairsScientificID(t *testing.T) {
	root := t.TempDir()
	dataDirFn = func() string { return root }
	defer func() { dataDirFn = defaultDataDir }()

	list := []Account{
		{Channel: "bilibili", UserID: "4.13918109e+08", PlayerID: "4.13918109e+08", Name: "mmlhl777"},
		{Channel: "netease", UserID: "123456789", PlayerID: "123456789", Name: "网易号"},
	}
	b, _ := json.Marshal(list)
	if err := os.WriteFile(accountsPath(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(currentPath(), []byte("4.13918109e+08"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := loadAccounts()
	if err != nil {
		t.Fatal(err)
	}
	if got[0].UserID != "413918109" || got[0].PlayerID != "413918109" {
		t.Fatalf("B站账号 id 应修复为 413918109，实际 %q / %q", got[0].UserID, got[0].PlayerID)
	}
	if got[1].UserID != "123456789" || got[1].PlayerID != "123456789" {
		t.Fatalf("正常账号不能被动，实际 %q / %q", got[1].UserID, got[1].PlayerID)
	}

	// 修复必须回写：下次进程读文件看到的就是干净数据
	b2, err := os.ReadFile(accountsPath())
	if err != nil {
		t.Fatal(err)
	}
	if string(b2) == string(b) {
		t.Fatal("修复后应该把干净数据写回账号文件")
	}
	if cur, err := os.ReadFile(currentPath()); err != nil || string(cur) != "413918109" {
		t.Fatalf("current.txt 应修复为 413918109，实际 %q（err=%v）", string(cur), err)
	}
}

func TestNormalizeSciIDIgnoresNormalIDs(t *testing.T) {
	if v, ok := normalizeSciID("413918109"); ok || v != "413918109" {
		t.Fatalf("普通 id 不应被改动，得到 %q ok=%v", v, ok)
	}
	if v, ok := normalizeSciID("abc"); ok || v != "abc" {
		t.Fatalf("非数字不应被改动，得到 %q ok=%v", v, ok)
	}
	if v, ok := normalizeSciID("1.5e+09"); !ok || v != "1500000000" {
		t.Fatalf("科学计数法应转整数，得到 %q ok=%v", v, ok)
	}
}

// 渠道显示：B站账号必须显示成 B站渠道，不能落进华为的默认分支。
func TestAccountViewBilibiliChannel(t *testing.T) {
	v := accountView(Account{Channel: "bilibili", PlayerID: "413918109", NickName: "测试"})
	if v["channel"] != "bilibili" || v["channelLabel"] != "B站渠道" {
		t.Fatalf("B站账号渠道显示错误: %v / %v", v["channel"], v["channelLabel"])
	}
	w := accountView(Account{Channel: "netease", PlayerID: "123"})
	if w["channel"] != "netease" || w["channelLabel"] != "网易官方" {
		t.Fatalf("网易账号渠道显示错误: %v / %v", w["channel"], w["channelLabel"])
	}
	h := accountView(Account{Channel: "huawei", PlayerID: "456"})
	if h["channel"] != "huawei" || h["channelLabel"] != "华为渠道" {
		t.Fatalf("华为账号渠道显示错误: %v / %v", h["channel"], h["channelLabel"])
	}
}

// 标签与行序两条链路的回归测试。
//
// 背景（2026-11-15）：界面要加"按标签分组/筛选"和"手动排列顺序"。
// 这两件事都会去改用户的账号库文件，所以边界必须钉死：
//   - 改标签只动自己那一行的 tag 字段，不碰凭证、不碰当前账号、不碰别人；
//   - 改顺序绝不丢账号、绝不动内容。

// setupStore 起一个临时数据目录，写入若干账号，返回恢复函数。
func setupStore(t *testing.T, list []Account) {
	t.Helper()
	root := t.TempDir()
	dataDirFn = func() string { return root }
	t.Cleanup(func() { dataDirFn = defaultDataDir })

	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(accountsPath(), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestNormalizeTags(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"去空格去空串", []string{" 大号 ", "", "   "}, []string{"大号"}},
		{"大小写视为同一个并保留首次写法", []string{"VIP", "vip", "Vip"}, []string{"VIP"}},
		{"重复只留一个", []string{"朋友", "朋友"}, []string{"朋友"}},
		{"超长截断到 16 字", []string{"一二三四五六七八九十一二三四五六七八"}, []string{"一二三四五六七八九十一二三四五六"}},
		{"超过 8 个只留前 8 个", []string{"1", "2", "3", "4", "5", "6", "7", "8", "9"}, []string{"1", "2", "3", "4", "5", "6", "7", "8"}},
	}
	for _, c := range cases {
		got := normalizeTags(c.in)
		if len(got) != len(c.want) {
			t.Fatalf("%s：期望 %v，实际 %v", c.name, c.want, got)
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Fatalf("%s：第 %d 项期望 %q，实际 %q", c.name, i, c.want[i], got[i])
			}
		}
	}
}

// 标签是"每行独立"的：改了副本的标签，原件和别的行都不能被动。
// 用户 2026-11-15 明确要求"标签独立"。
func TestSaveAccountTagsOnlyTouchesOneRow(t *testing.T) {
	setupStore(t, []Account{
		{Channel: "netease", PlayerID: "900", Name: "星野", Tags: []string{"大号", "朋友"}},
		{Channel: "netease", PlayerID: "900", CopyKey: "900-2", Name: "星野 · 第二区", Tags: []string{"大号"}},
		{Channel: "huawei", PlayerID: "901", Name: "沉船"},
	})

	if err := saveAccountTags("900-2", []string{" 小号 ", "小号", "第三区"}); err != nil {
		t.Fatalf("保存副本标签失败: %v", err)
	}

	list, err := loadAccounts()
	if err != nil {
		t.Fatal(err)
	}
	if got := list[1].Tags; len(got) != 2 || got[0] != "小号" || got[1] != "第三区" {
		t.Fatalf("副本标签应被规范化成 [小号 第三区]，实际 %v", got)
	}
	if got := list[0].Tags; len(got) != 2 || got[0] != "大号" {
		t.Fatalf("原件的标签不该被动，实际 %v", got)
	}
	if list[2].Tags != nil {
		t.Fatalf("没打标签的行不该被写上标签，实际 %v", list[2].Tags)
	}

	// 不认识的账号要报错，而不是静默成功
	if err := saveAccountTags("不存在", []string{"x"}); err == nil {
		t.Fatal("未知账号应返回错误")
	}
}

// tagsOf 对 nil 必须给空数组：JSON 里 null 会让前端 .map() 直接崩。
func TestTagsOfNilIsEmptySlice(t *testing.T) {
	got := tagsOf(Account{})
	if got == nil || len(got) != 0 {
		t.Fatalf("nil 标签应转成空数组，实际 %#v", got)
	}
	b, _ := json.Marshal(got)
	if string(b) != "[]" {
		t.Fatalf("序列化应是 []，实际 %s", b)
	}
}

func TestAllTagsViewOrderAndCount(t *testing.T) {
	setupStore(t, []Account{
		{PlayerID: "1", Tags: []string{"大号", "朋友"}},
		{PlayerID: "2", Tags: []string{"朋友"}},
		{PlayerID: "3"},
	})
	got := allTagsView()
	if len(got) != 2 {
		t.Fatalf("应聚合出 2 个标签，实际 %d 个：%v", len(got), got)
	}
	if got[0]["name"] != "大号" || got[0]["count"] != 1 {
		t.Fatalf("第一个应是 大号×1（按首次出现顺序），实际 %v", got[0])
	}
	if got[1]["name"] != "朋友" || got[1]["count"] != 2 {
		t.Fatalf("第二个应是 朋友×2，实际 %v", got[1])
	}
}

// 重排的三条规则：按给定顺序、未提到的追加在末尾、未知 id 忽略。
func TestReorderAccounts(t *testing.T) {
	setupStore(t, []Account{
		{PlayerID: "a", Name: "A"},
		{PlayerID: "b", Name: "B"},
		{PlayerID: "c", Name: "C"},
		{PlayerID: "d", Name: "D"},
	})

	// 只提到 c 和 a：b、d 应按原相对顺序补在后面
	if err := reorderAccounts([]string{"c", "a", "不存在的键"}); err != nil {
		t.Fatal(err)
	}
	list, _ := loadAccounts()
	want := []string{"C", "A", "B", "D"}
	if len(list) != len(want) {
		t.Fatalf("重排不能丢账号：期望 %d 行，实际 %d 行", len(want), len(list))
	}
	for i, n := range want {
		if list[i].Name != n {
			t.Fatalf("第 %d 行期望 %s，实际 %s（完整顺序：%v）", i, n, list[i].Name, names(list))
		}
	}

	// 重复 id 只认第一次，行数不变
	if err := reorderAccounts([]string{"d", "d", "b"}); err != nil {
		t.Fatal(err)
	}
	list, _ = loadAccounts()
	if len(list) != 4 {
		t.Fatalf("重复 id 不该改变行数，实际 %d 行", len(list))
	}

	// 空列表直接拒绝（避免误清空）
	if err := reorderAccounts(nil); err == nil {
		t.Fatal("空顺序应被拒绝")
	}
}

func names(list []Account) []string {
	out := make([]string, len(list))
	for i := range list {
		out[i] = list[i].Name
	}
	return out
}

// 重排不能碰凭证和当前账号：它只是"换个位置"。
func TestReorderKeepsCredAndCurrent(t *testing.T) {
	setupStore(t, []Account{
		{PlayerID: "a", Name: "A", MpayToken: "1-eyJ", CredState: "ok"},
		{PlayerID: "b", Name: "B", MpayToken: "1-eyK", CredState: "expired"},
	})
	if err := os.WriteFile(currentPath(), []byte("b"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reorderAccounts([]string{"b", "a"}); err != nil {
		t.Fatal(err)
	}
	list, _ := loadAccounts()
	if list[0].Name != "B" || list[0].MpayToken != "1-eyK" || list[0].CredState != "expired" {
		t.Fatalf("重排把凭证弄丢了：%+v", list[0])
	}
	b, err := os.ReadFile(currentPath())
	if err != nil || string(b) != "b" {
		t.Fatalf("重排不该改当前账号，实际 %q（err=%v）", string(b), err)
	}
}

func TestAccountTagOrderPersistsWithoutChangingAccounts(t *testing.T) {
	setupStore(t, []Account{{PlayerID: "1", Tags: []string{"原标签"}}})
	before, err := loadAccounts()
	if err != nil {
		t.Fatal(err)
	}
	got, err := saveAccountTagOrder([]string{" VIP ", "vip", "未分组", "1", "2", "3", "4", "5", "6", "7", "8", "9"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 11 || got[0] != "VIP" || got[1] != "未分组" {
		t.Fatalf("分组顺序不应受单账号八个标签限制：%v", got)
	}
	stored := loadConfig().AccountTagOrder
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(stored)
	if string(a) != string(b) {
		t.Fatalf("顺序未落盘：%v", stored)
	}
	after, err := loadAccounts()
	if err != nil {
		t.Fatal(err)
	}
	a, _ = json.Marshal(before)
	b, _ = json.Marshal(after)
	if string(a) != string(b) {
		t.Fatal("标签组顺序不应改写账号字段")
	}
}

// 渠道（区）选择相关逻辑的单元测试。
//
// 这里只测纯函数和"只改本地记录"的路径，不发任何网络请求：
// 真正按渠道签发要连服务端，属于真机实验（见 .ai/记住渠道研究/05）。

// 存储值到 MPay platform 声明的映射：老数据用 android/ios，接口要 ad/ios/hm。
func TestPlatformCodeOf(t *testing.T) {
	cases := map[string]string{
		"":         "",
		"android":  "ad",
		"Android":  "ad",
		" android": "ad",
		"ios":      "ios",
		"harmony":  "hm",
		"unknown":  "",
	}
	for in, want := range cases {
		if got := platformCodeOf(in); got != want {
			t.Errorf("platformCodeOf(%q)=%q 期望 %q", in, got, want)
		}
	}
}

// 只有"网易官方 + 已选渠道 + 有凭证"才允许渠道签发；渠道服账号必须拦下。
func TestChannelMintable(t *testing.T) {
	accountToken := "1-" + b64(t, `{"si":"s","s":"x","g_i":"aecfs5n2y4aaaakd","t":1,"sa":-9}`)
	smsToken := "1-" + b64(t, `{"si":"s","s":"x","g_i":"aecfs5n2y4aaaakd","t":7,"sa":-99}`)
	sessionToken := "1-" + b64(t, `{"si":"s","s":"x","g_i":"aecfs5n2y4aaaakd","t":1,"sa":3}`)
	platformToken := "1-" + b64(t, `{"si":"s","s":"x","g_i":"aecglf6ee4aaaarz","t":1,"sa":-9}`)

	cases := []struct {
		name string
		acc  Account
		want bool
	}{
		{"网易+安卓+账号级", Account{Channel: "netease", UserID: "u", MpayToken: accountToken, Region: "android"}, true},
		{"网易+iOS+账号级", Account{Channel: "netease", UserID: "u", MpayToken: accountToken, Region: "ios"}, true},
		{"未选渠道", Account{Channel: "netease", UserID: "u", MpayToken: accountToken}, false},
		// 短信登录给 sa=-99，同属账号级，能签发
		{"手机号凭证(sa=-99)+已选区", Account{Channel: "netease", UserID: "u", MpayToken: smsToken, Region: "android"}, true},
		// 会话级（sa=3）能过 uni_sauth，但 confirm 会 1306，签不出票 → 不算可签发
		{"会话凭证(sa=3)", Account{Channel: "netease", UserID: "u", MpayToken: sessionToken, Region: "android"}, false},
		// 平台身份（a50）直接声明会 501 → 不算可签发
		{"平台凭证", Account{Channel: "netease", UserID: "u", MpayToken: platformToken, Region: "android"}, false},
		// 渠道服账号仍必须拦下：它们的渠道由渠道 SDK 决定
		{"渠道服账号", Account{Channel: "huawei", UserID: "u", MpayToken: accountToken, Region: "android"}, false},
		{"没有 token", Account{Channel: "netease", UserID: "u", Region: "android"}, false},
	}
	for _, c := range cases {
		if got := channelMintable(c.acc); got != c.want {
			t.Errorf("%s: channelMintable=%v 期望 %v", c.name, got, c.want)
		}
	}
}

// 设置渠道只允许网易官方账号；渠道服账号必须被拒绝。
func TestSetAccountRegion(t *testing.T) {
	root := t.TempDir()
	dataDirFn = func() string { return root }
	defer func() { dataDirFn = defaultDataDir }()

	list := []Account{
		{Channel: "netease", UserID: "n1", PlayerID: "n1", Name: "网易号"},
		{Channel: "huawei", UserID: "h1", PlayerID: "h1", Name: "华为号"},
	}
	b, _ := json.Marshal(list)
	if err := os.WriteFile(accountsPath(), b, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := setAccountRegion("n1", "ios"); err != nil {
		t.Fatalf("给网易账号设渠道应当成功: %v", err)
	}
	got, _ := loadAccounts()
	if got[0].Region != "ios" {
		t.Fatalf("渠道没写进记录: %q", got[0].Region)
	}

	if err := setAccountRegion("h1", "ios"); err == nil {
		t.Fatal("渠道服账号不应允许设置渠道")
	}
	if err := setAccountRegion("n1", "switch"); err == nil {
		t.Fatal("非法渠道值应当被拒绝")
	}

	// 空值 = 先不选，也要能存下来
	if err := setAccountRegion("n1", ""); err != nil {
		t.Fatalf("清空渠道应当成功: %v", err)
	}
	got, _ = loadAccounts()
	if got[0].Region != "" {
		t.Fatalf("渠道没被清空: %q", got[0].Region)
	}
}

// 按 UserID 找到行（登录回调只给 userId，行键可能是 RowKey）。
func TestSetAccountRegionByUserID(t *testing.T) {
	root := t.TempDir()
	dataDirFn = func() string { return root }
	defer func() { dataDirFn = defaultDataDir }()

	list := []Account{
		{Channel: "netease", UserID: "uid9", PlayerID: "uid9", RowKey: "uid9 · 网页", Name: "网易号"},
	}
	b, _ := json.Marshal(list)
	if err := os.WriteFile(accountsPath(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := setAccountRegion("uid9", "android"); err != nil {
		t.Fatalf("按 UserID 设置渠道失败: %v", err)
	}
	got, _ := loadAccounts()
	if got[0].Region != "android" {
		t.Fatalf("渠道没写进记录: %q", got[0].Region)
	}
}

// 副本可以带自己的渠道，且不影响原行的渠道。
func TestDuplicateWithRegion(t *testing.T) {
	root := t.TempDir()
	dataDirFn = func() string { return root }
	defer func() { dataDirFn = defaultDataDir }()

	list := []Account{
		{Channel: "netease", UserID: "p1", PlayerID: "p1", Name: "网易号", Region: "android"},
	}
	b, _ := json.Marshal(list)
	if err := os.WriteFile(accountsPath(), b, 0o600); err != nil {
		t.Fatal(err)
	}

	key, err := duplicateAccount("p1", "iOS 分身", "ios")
	if err != nil {
		t.Fatalf("创建副本失败: %v", err)
	}
	got, _ := loadAccounts()
	var orig, copyRow *Account
	for i := range got {
		if got[i].CopyKey == "" {
			orig = &got[i]
		} else if got[i].CopyKey == key {
			copyRow = &got[i]
		}
	}
	if orig == nil || orig.Region != "android" {
		t.Fatal("原行渠道被副本改掉了")
	}
	if copyRow == nil || copyRow.Region != "ios" {
		t.Fatalf("副本渠道应为 ios，实际 %+v", copyRow)
	}

	// 渠道服账号不允许带渠道建副本
	if _, err := duplicateAccount("p1", "x", "switch"); err == nil {
		t.Fatal("非法渠道值应当被拒绝")
	}
}

// b64 是测试用的小工具：把 JSON 编成 token 里那段 base64。
func b64(t *testing.T, s string) string {
	t.Helper()
	return base64.RawStdEncoding.EncodeToString([]byte(s))
}

// 副本键体系（"PlayerID-2" 后缀键）的单元测试。

func TestNextCopyKey(t *testing.T) {
	t.Run("无副本时从 2 起", func(t *testing.T) {
		list := []Account{{PlayerID: "abc"}}
		if got := nextCopyKey(list, "abc"); got != "abc-2" {
			t.Fatalf("got %q want abc-2", got)
		}
	})
	t.Run("已有 -2 时顺延到 -3", func(t *testing.T) {
		list := []Account{
			{PlayerID: "abc"},
			{PlayerID: "abc", CopyKey: "abc-2"},
		}
		if got := nextCopyKey(list, "abc"); got != "abc-3" {
			t.Fatalf("got %q want abc-3", got)
		}
	})
	t.Run("副本键与别的账号互不干扰", func(t *testing.T) {
		list := []Account{
			{PlayerID: "abc"},
			{PlayerID: "other", CopyKey: "other-2"},
		}
		if got := nextCopyKey(list, "abc"); got != "abc-2" {
			t.Fatalf("got %q want abc-2", got)
		}
	})
}

func TestResolveAccountKeyWithCopies(t *testing.T) {
	list := []Account{
		{PlayerID: "abc"},
		{PlayerID: "abc", CopyKey: "abc-2"},
	}
	t.Run("副本键直取", func(t *testing.T) {
		if got := resolveAccountKey(list, "abc-2"); got != "abc-2" {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("PlayerID 解析到原始行", func(t *testing.T) {
		if got := resolveAccountKey(list, "abc"); got != "abc" {
			t.Fatalf("got %q want abc（原始行）", got)
		}
	})
}

func TestSaveAccountCopyIsolation(t *testing.T) {
	root := t.TempDir()
	dataDirFn = func() string { return root }
	defer func() { dataDirFn = defaultDataDir }()

	orig := Account{Channel: "netease", PlayerID: "abc", UserID: "abc", Name: "原始", MpayToken: "1-t0"}
	if err := saveAccount(orig); err != nil {
		t.Fatal(err)
	}
	dup := orig
	dup.CopyKey = "abc-2"
	dup.Name = "原始 · 副本2"
	if err := saveAccount(dup); err != nil {
		t.Fatal(err)
	}

	// 原始行重新登录（换新 token）：只更新原始行，副本的键不被顶掉
	relogin := orig
	relogin.MpayToken = "1-t1"
	if err := saveAccount(relogin); err != nil {
		t.Fatal(err)
	}

	list, err := loadAccounts()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("应有 2 条记录，实际 %d", len(list))
	}
	var d *Account
	for i := range list {
		if list[i].CopyKey == "abc-2" {
			d = &list[i]
		} else if list[i].CopyKey == "" && list[i].MpayToken != "1-t1" {
			t.Fatalf("原始行没拿到新 token: %+v", list[i])
		}
	}
	if d == nil {
		t.Fatal("副本丢了")
	}
	// 凭证按 PlayerID 同步：副本也该拿到新 token
	if d.MpayToken != "1-t1" {
		t.Fatalf("副本 token 未同步: %q", d.MpayToken)
	}
}

// 老文件里的随机 row_id（洛伦茨方案残留）读入时转成 "PlayerID-2" 后缀键，
// current.txt 里指向旧键的"当前账号"一起迁移。
func TestLegacyRowIDConversion(t *testing.T) {
	root := t.TempDir()
	dataDirFn = func() string { return root }
	defer func() { dataDirFn = defaultDataDir }()

	old := []map[string]any{
		{"channel": "netease", "player_id": "abc", "user_id": "abc", "name": "原始"},
		{"channel": "netease", "player_id": "abc", "user_id": "abc", "name": "旧副本", "row_id": "deadbeef00112233"},
	}
	raw, _ := json.Marshal(old)
	if err := os.WriteFile(accountsPath(), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(currentPath(), []byte("deadbeef00112233"), 0o600); err != nil {
		t.Fatal(err)
	}

	list, err := loadAccounts()
	if err != nil {
		t.Fatal(err)
	}
	if list[1].CopyKey != "abc-2" {
		t.Fatalf("旧副本键未转换: %+v", list[1])
	}
	cur, _ := os.ReadFile(currentPath())
	if string(cur) != "abc-2" {
		t.Fatalf("current.txt 未迁移: %q", cur)
	}
	// 再读一次应幂等（copy_key 不再触发转换）
	list2, err := loadAccounts()
	if err != nil {
		t.Fatal(err)
	}
	if list2[1].CopyKey != "abc-2" || list2[0].CopyKey != "" {
		t.Fatalf("二次读取不幂等: %+v", list2)
	}
}

// 回归：并发批量删除多个账号时不能触发 accounts.json 写入竞争（成功一个失败一个或丢更新）。
func TestDeleteAccountConcurrent(t *testing.T) {
	root := t.TempDir()
	dataDirFn = func() string { return root }
	defer func() { dataDirFn = defaultDataDir }()

	const total = 6
	const delCount = 4
	initList := make([]Account, 0, total)
	for i := 0; i < total; i++ {
		id := fmt.Sprintf("acc-%d", i)
		initList = append(initList, Account{
			Channel:  "vivo",
			PlayerID: id,
			UserID:   id,
			Name:     fmt.Sprintf("账号%d", i),
		})
	}
	if err := saveList(initList); err != nil {
		t.Fatalf("saveList: %v", err)
	}
	if err := setCurrent("acc-0"); err != nil {
		t.Fatalf("setCurrent: %v", err)
	}

	var wg sync.WaitGroup
	errs := make([]error, delCount)
	for i := 0; i < delCount; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs[idx] = deleteAccount(fmt.Sprintf("acc-%d", idx))
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("并发删除 acc-%d 失败: %v", i, err)
		}
	}

	remain, err := loadAccounts()
	if err != nil {
		t.Fatalf("loadAccounts: %v", err)
	}
	if len(remain) != total-delCount {
		t.Fatalf("剩余账号数=%d，期望=%d，实际=%+v", len(remain), total-delCount, remain)
	}
	if remain[0].PlayerID != "acc-4" || remain[1].PlayerID != "acc-5" {
		t.Fatalf("剩余账号不符预期: %+v", remain)
	}
}
