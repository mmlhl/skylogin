package app

import (
	"encoding/json"
	"strings"
	"testing"

	"skylogin/internal/win"
)

// dockExpectRect：页面 CSS 矩形换算到屏幕，和容器进程吸附窗口用的算法一致。
func TestDockExpectRect(t *testing.T) {
	vp := WebDockViewport{CssW: 1600, CssH: 960}
	client := win.TargetRect{X: 20, Y: 20, W: 2000, H: 1200} // 125% 缩放

	// (100, 40) 800x600 按 1.25 倍换算，再加上客户区原点
	got, ok := dockExpectRect(vp, client, WebDockSlotRect{PID: 1, Visible: true, X: 100, Y: 40, W: 800, H: 600})
	if !ok || got != (win.TargetRect{X: 145, Y: 70, W: 1000, H: 750}) {
		t.Fatalf("got %+v ok=%v", got, ok)
	}
	// 超出页面的部分钳制在客户区内
	got, ok = dockExpectRect(vp, client, WebDockSlotRect{PID: 1, Visible: true, X: 1500, Y: 900, W: 500, H: 500})
	if !ok || got != (win.TargetRect{X: 1895, Y: 1145, W: 125, H: 75}) {
		t.Fatalf("钳制到客户区: got %+v ok=%v", got, ok)
	}
	// 不可见 / 退化的矩形没有期望位置
	for _, s := range []WebDockSlotRect{
		{PID: 1, Visible: false, X: 100, Y: 40, W: 800, H: 600},
		{PID: 1, Visible: true, X: 0, Y: 0, W: 10, H: 10},
	} {
		if _, ok := dockExpectRect(vp, client, s); ok {
			t.Fatalf("%+v 不应有期望位置", s)
		}
	}
	// 页面尺寸还没报上来（0）时不能拿 0 去除
	if _, ok := dockExpectRect(WebDockViewport{}, client, WebDockSlotRect{Visible: true, X: 1, Y: 1, W: 800, H: 600}); ok {
		t.Fatal("页面尺寸没报上来时不应有期望位置")
	}
}

// 页面报了槽位矩形后，--ctl docks 给每个窗口标出期望位置；实测和期望对不上时给出偏移，
// 窗口叠在一起 / 空一格时能直接看出是谁没到位。
func TestListWebDocksReportsExpectAndDrift(t *testing.T) {
	hubTestEnv(t)
	SetWebDocks(hubTestDocks(), hubTestCells(), true, "g42")
	oldClient := dockClientRectFn
	dockClientRectFn = func(string) (win.TargetRect, bool) { return win.TargetRect{X: 0, Y: 0, W: 1600, H: 900}, true }
	t.Cleanup(func() { dockClientRectFn = oldClient })

	// 页面 1600x900（和客户区一样大，不缩放）；pid 101 的格子 (8, 70) 600x820，pid 102 的格子 (1000, 70) 590x820
	if err := SaveWebDockSlots("dock-1", `{"cssW":1600,"cssH":900,"slots":[
		{"pid":101,"hwnd":1101,"visible":true,"x":8,"y":70,"w":600,"h":820},
		{"pid":102,"hwnd":1102,"visible":true,"x":1000,"y":70,"w":590,"h":820}]}`); err != nil {
		t.Fatal(err)
	}
	// pid 101 正好待在格子里；pid 102 被挤到 101 的格子上（两个窗口叠在一起）
	rects := map[uint32]win.TargetRect{
		101: {X: 8, Y: 70, W: 600, H: 820},
		102: {X: 8, Y: 70, W: 600, H: 820},
	}
	dockSlotRectFn = func(pid uint32) (win.TargetRect, bool) {
		r, ok := rects[pid]
		return r, ok
	}

	var dock1 map[string]any
	for _, d := range ListWebDocks() {
		if d["id"] == "dock-1" {
			dock1 = d
		}
	}
	slots, _ := dock1["slots"].([]map[string]any)
	if len(slots) != 2 {
		t.Fatalf("dock-1 应有 2 个槽位，实际 %d", len(slots))
	}
	expectOf := func(m map[string]any) win.TargetRect {
		e, _ := m["expect"].(map[string]any)
		return win.TargetRect{X: anyInt(e["x"]), Y: anyInt(e["y"]), W: anyInt(e["w"]), H: anyInt(e["h"])}
	}
	if exp := expectOf(slots[0]); exp != (win.TargetRect{X: 8, Y: 70, W: 600, H: 820}) {
		t.Fatalf("pid 101 期望位置不对: %+v", exp)
	}
	if drift, _ := slots[0]["drift"].(int); drift != 0 {
		t.Fatalf("pid 101 在格子里，偏移应为 0，实际 %d", drift)
	}
	if exp := expectOf(slots[1]); exp != (win.TargetRect{X: 1000, Y: 70, W: 590, H: 820}) {
		t.Fatalf("pid 102 期望位置不对: %+v", exp)
	}
	if drift, _ := slots[1]["drift"].(int); drift != 992 {
		t.Fatalf("pid 102 偏移应为 992（x 差 992 最大），实际 %d", drift)
	}

	// 文本输出：只有偏移超过 4px 的窗口标「偏移Npx」。
	// CLI 进程里拿到的是 JSON 解码后的结果（切片是 []any、数字是 float64），这里同样过一遍 JSON。
	raw, err := json.Marshal([]map[string]any{dock1})
	if err != nil {
		t.Fatal(err)
	}
	var decoded []any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	text := formatCtlDocks(decoded)
	if !strings.Contains(text, "#2 102 right 8,70 600x820 偏移992px") {
		t.Fatalf("应在 #2 上标出偏移，实际输出：\n%s", text)
	}
	if strings.Count(text, "偏移") != 1 {
		t.Fatalf("在格子里的窗口不应标偏移，实际输出：\n%s", text)
	}

	// 页面没报矩形的容器（dock-2）不报期望位置
	if err := SaveWebDockSlots("dock-nope", `{"cssW":1600,"cssH":900,"slots":[]}`); err == nil {
		t.Fatal("不存在的容器应报错")
	}
	if err := SaveWebDockSlots("dock-1", `not json`); err == nil {
		t.Fatal("非法 JSON 应报错")
	}
}

// --ctl launch 的应答里带着账号名，输出前同样打码。
func TestPrintCtlResultMasksMessages(t *testing.T) {
	const msg = "已启动 2 个客户端：mumu53580@163.com、小号 13812345678"
	want := "已启动 2 个客户端：mu***@163.com、小号 138****5678"
	if got := printCtlResult("/api/groups/launch", "", map[string]any{"message": msg}); got != want {
		t.Fatalf("launch 应答打码后 = %q，期望 %q", got, want)
	}
	if got := printCtlResult("/api/ctl/close", "", map[string]any{"message": msg}); got != want {
		t.Fatalf("通用应答打码后 = %q，期望 %q", got, want)
	}
}
