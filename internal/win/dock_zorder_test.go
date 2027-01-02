//go:build windows

package win

import "testing"

func TestDockInsertAfterAboveVisible(t *testing.T) {
	// 模拟 Z 序链（从顶到底）：topmost(10) -> edge(20) -> g1(30) -> g2(31) -> container(40) -> notepad(50)
	nextMap := map[uintptr]uintptr{
		10: 20,
		20: 30,
		30: 31,
		31: 40,
		40: 50,
	}
	nextOf := func(h uintptr) uintptr { return nextMap[h] }
	isTopmost := func(h uintptr) bool { return h == 10 }
	visSet := map[uintptr]bool{30: true, 31: true}
	const container uintptr = 40

	cases := []struct {
		name        string
		insertAfter uintptr
		want        bool
	}{
		{"HWND_TOP 会盖住可见游戏", 0, true},
		{"HWND_TOPMOST 会盖住可见游戏", ^uintptr(0), true},
		{"HWND_NOTOPMOST 会盖住可见游戏", ^uintptr(1), true},
		{"最低置顶窗(如任务栏/悬浮工具)作为 insertAfter 会盖住可见游戏", 10, true},
		{"外部窗口位于可见游戏上方会盖住可见游戏", 20, true},
		{"插在首个可见游戏之后会盖住后续副游戏", 30, true},
		{"插在最底可见游戏之后安全不盖游戏", 31, false},
		{"插在容器下方窗口之后安全不盖游戏", 50, false},
		{"HWND_BOTTOM 安全不盖游戏", 1, false},
	}

	for _, tc := range cases {
		got := dockInsertAfterAboveVisible(tc.insertAfter, nextOf, isTopmost, container, visSet)
		if got != tc.want {
			t.Errorf("%s: insertAfter=%v 期望=%v 实际=%v", tc.name, tc.insertAfter, tc.want, got)
		}
	}
}
