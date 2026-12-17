package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// ctlBody 把 parseCtl 产物的请求体转成通用值，和期望 JSON 比对（不依赖键的顺序）；nil = 不带请求体。
func ctlBody(t *testing.T, r ctlRequest) any {
	t.Helper()
	if r.Body == nil {
		return nil
	}
	b, err := json.Marshal(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// parseCtl 把「动词 + 位置参数」翻成 HTTP 请求；每个动词一条正确解析。
func TestParseCtl(t *testing.T) {
	cases := []struct {
		verb    string
		args    []string
		method  string
		path    string
		body    string // 请求体 JSON；空 = 不带请求体
		allDoks bool
		rawJSON bool
	}{
		{"ping", nil, http.MethodGet, "/api/ctl/ping", "", false, false},
		{"groups", nil, http.MethodGet, "/api/ctl/groups", "", false, false},
		{"groups", []string{"json"}, http.MethodGet, "/api/ctl/groups", "", false, true},
		{"launch", []string{"g12"}, http.MethodPost, "/api/groups/launch", `{"id":"g12"}`, false, false},
		{"docks", nil, http.MethodGet, "/api/ctl/docks", "", false, false},
		{"docks", []string{"json"}, http.MethodGet, "/api/ctl/docks", "", false, true},
		{"dock-rect", []string{"dock-1", "10", "20", "800", "600"}, http.MethodPost, "/api/ctl/dock-cmd",
			`{"dockId":"dock-1","cmd":{"op":"setRect","x":10,"y":20,"w":800,"h":600}}`, false, false},
		{"slot", []string{"dock-1", "1234", "top"}, http.MethodPost, "/api/ctl/dock-cmd",
			`{"dockId":"dock-1","cmd":{"op":"moveSlot","pid":1234,"zone":"top"}}`, false, false},
		{"side", []string{"dock-1", "right", "300"}, http.MethodPost, "/api/ctl/dock-cmd",
			`{"dockId":"dock-1","cmd":{"op":"resizeSidebar","side":"right","sizePx":300}}`, false, false},
		{"weights", []string{"dock-1", "top", "1,2,3"}, http.MethodPost, "/api/ctl/dock-cmd",
			`{"dockId":"dock-1","cmd":{"op":"setWeights","side":"top","weights":[1,2,3]}}`, false, false},
		{"save", []string{"dock-1"}, http.MethodPost, "/api/ctl/dock-cmd",
			`{"dockId":"dock-1","cmd":{"op":"save"}}`, false, false},
		{"reset", []string{"*"}, http.MethodPost, "/api/ctl/dock-cmd",
			`{"dockId":"*","cmd":{"op":"reset"}}`, true, false},
		{"merge", []string{"dock-a", "dock-b", "right"}, http.MethodPost, "/api/dock/merge",
			`{"sourceDockId":"dock-a","targetDockId":"dock-b","targetSide":"right"}`, false, false},
		{"merge", []string{"dock-a", "dock-b"}, http.MethodPost, "/api/dock/merge",
			`{"sourceDockId":"dock-a","targetDockId":"dock-b","targetSide":""}`, false, false},
		{"close", []string{"dock-1"}, http.MethodPost, "/api/dock/close-container",
			`{"dockId":"dock-1","stopGames":true}`, false, false},
		{"close", []string{"dock-1", "stop=0"}, http.MethodPost, "/api/dock/close-container",
			`{"dockId":"dock-1","stopGames":false}`, false, false},
		{"close", []string{"*", "stop=0"}, http.MethodPost, "/api/dock/close-container",
			`{"dockId":"*","stopGames":false}`, true, false},
		{"stop", nil, http.MethodPost, "/api/ctl/stop", "", false, false},
	}
	for _, c := range cases {
		reqs, err := parseCtl(c.verb, c.args)
		if err != nil {
			t.Fatalf("%s %v 解析失败: %v", c.verb, c.args, err)
		}
		if len(reqs) != 1 {
			t.Fatalf("%s %v 应得到 1 条请求，实际 %d", c.verb, c.args, len(reqs))
		}
		r := reqs[0]
		if r.Method != c.method || r.Path != c.path || r.AllDocks != c.allDoks || r.RawJSON != c.rawJSON {
			t.Fatalf("%s %v → %s %s all=%v raw=%v；期望 %s %s all=%v raw=%v",
				c.verb, c.args, r.Method, r.Path, r.AllDocks, r.RawJSON, c.method, c.path, c.allDoks, c.rawJSON)
		}
		var want any
		if c.body != "" {
			if err := json.Unmarshal([]byte(c.body), &want); err != nil {
				t.Fatal(err)
			}
		}
		if got := ctlBody(t, r); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s %v 请求体不对:\n got %#v\nwant %s", c.verb, c.args, got, c.body)
		}
	}
}

// preset 动词：走容器预设接口 /api/dock/preset（请求体 dockId + preset 两个平级字段），
// "*" 展开成逐容器下发；非法预设名报错。
func TestParseCtlPreset(t *testing.T) {
	reqs, err := parseCtl("preset", []string{"dock-1", "right"})
	if err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 1 || reqs[0].Method != http.MethodPost {
		t.Fatalf("preset 应解析成 1 条 POST: %+v", reqs)
	}
	if reqs[0].Path != "/api/dock/preset" {
		t.Fatalf("preset 应走 /api/dock/preset：%q", reqs[0].Path)
	}
	b, _ := json.Marshal(reqs[0].Body)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil || m["dockId"] != "dock-1" {
		t.Fatalf("preset 请求体不对: %s", b)
	}
	if p, ok := m["preset"]; !ok || p != "right" {
		t.Fatalf("preset 请求体里找不到预设名: %s", b)
	}
	// "*" 目标：dockId 是占位，由 RunCtl 展开成逐容器下发
	all, err := parseCtl("preset", []string{"*", "grid"})
	if err != nil {
		t.Fatal(err)
	}
	if !all[0].AllDocks {
		t.Fatalf("preset 目标为 * 时应展开： %+v", all[0])
	}
	if _, err := parseCtl("preset", []string{"dock-1", "nope"}); err == nil {
		t.Fatal("非法预设名应报错")
	}
}

// 参数不对（缺参数、非数字、未知动词）都要报错，不能带着半截参数去发请求。
func TestParseCtlErrors(t *testing.T) {
	bad := [][]string{
		{"launch"}, {"dock-rect", "dock-1", "1", "2", "3"}, {"dock-rect", "dock-1", "a", "2", "3", "4"},
		{"slot", "dock-1", "x", "top"}, {"slot", "dock-1", "12", "nowhere"}, {"side", "dock-1", "up", "10"},
		{"weights", "dock-1", "top", "1,x"}, {"merge", "dock-a"}, {"merge", "dock-a", "dock-b", "up"},
		{"save"}, {"reset", "dock-1", "extra"},
		{"close", "dock-1", "stop=maybe"}, {"nope"}, {""},
	}
	for _, a := range bad {
		if _, err := parseCtl(a[0], a[1:]); err == nil {
			t.Fatalf("%v 应报错", a)
		}
	}
}

// ctl.json：写进去能读回；ping 回来的 pid 与文件不一致时 CtlEndpoint 报「登录器没在运行」。
func TestCtlFileAndEndpoint(t *testing.T) {
	setupStore(t, nil)

	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ctl/ping" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"ok":true,"pid":%d}`, os.Getpid())
	}))
	defer good.Close()
	if err := writeCtlFile(good.URL + "/"); err != nil {
		t.Fatal(err)
	}
	url, pid, err := readCtlEndpoint()
	if err != nil || url != good.URL+"/" || pid != os.Getpid() {
		t.Fatalf("读回不对: url=%q pid=%d err=%v", url, pid, err)
	}
	if got, err := CtlEndpoint(); err != nil || got != good.URL+"/" {
		t.Fatalf("CtlEndpoint 应成功: got=%q err=%v", got, err)
	}

	// 另一个实例的 pid：文件已过期
	stale := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"pid":1}`)
	}))
	defer stale.Close()
	if err := writeCtlFile(stale.URL + "/"); err != nil {
		t.Fatal(err)
	}
	if _, err := CtlEndpoint(); err == nil {
		t.Fatal("pid 不一致时 CtlEndpoint 应报错")
	}
}

// maskDisplay：名字里的邮箱只留前两位、手机号遮中间四位，其余原样。
func TestMaskDisplay(t *testing.T) {
	cases := map[string]string{
		"demo53580@example.com": "de***@example.com",
		"ab@x.cn":               "**@x.cn",
		"13800138000":           "138****8000",
		"测试容器":                  "测试容器",
		"应用宝 RXTRJ4":            "应用宝 RXTRJ4",
		"小号 13800138000 备用":     "小号 138****8000 备用",
		"":                      "",
	}
	for in, want := range cases {
		if got := maskDisplay(in); got != want {
			t.Fatalf("maskDisplay(%q) = %q，期望 %q", in, got, want)
		}
	}
}

// workspace：整份排列从文件读出来原样下发（文件 = docks json 里 layoutJson 那种结构）。
func TestParseCtlWorkspace(t *testing.T) {
	layout := `{"dockId":"dock-1","centerSlots":[{"accountKey":"k1"}],"sidebars":{"top":{"slots":[{"accountKey":"k2"}],"weights":[1]}}}`
	path := filepath.Join(t.TempDir(), "ws.json")
	if err := os.WriteFile(path, []byte(layout), 0o600); err != nil {
		t.Fatal(err)
	}
	reqs, err := parseCtl("workspace", []string{"dock-1", path})
	if err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 1 || reqs[0].Method != http.MethodPost || reqs[0].Path != "/api/ctl/dock-cmd" {
		t.Fatalf("workspace 应解析成 1 条 POST /api/ctl/dock-cmd: %+v", reqs)
	}
	var want any
	_ = json.Unmarshal([]byte(`{"dockId":"dock-1","cmd":{"op":"workspace","ws":`+layout+`}}`), &want)
	if got := ctlBody(t, reqs[0]); !reflect.DeepEqual(got, want) {
		t.Fatalf("workspace 请求体不对:\n got %#v\nwant %v", got, want)
	}

	// 参数个数不对 / 文件读不到 / 不是排列 JSON
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte(`{"foo":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"dock-1"},
		{"dock-1", filepath.Join(t.TempDir(), "nope.json")},
		{"dock-1", bad},
	} {
		if _, err := parseCtl("workspace", args); err == nil {
			t.Fatalf("workspace %v 应报错", args)
		}
	}
}
