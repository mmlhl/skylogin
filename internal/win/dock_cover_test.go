//go:build windows

package win

import "testing"

// coverAnchor：盖住模式要把容器提到「最高的本组游戏窗」上面；上面只有置顶窗就
// 用 HWND_TOP（0），别拿置顶窗当插入点（会被系统提成置顶）；容器上面没有本组
// 游戏窗就不用动。
func TestCoverAnchor(t *testing.T) {
	const g1, g2, g3 = uintptr(101), uintptr(102), uintptr(103)
	const other, top1, top2 = uintptr(300), uintptr(200), uintptr(201)
	inGroup := map[uintptr]bool{g1: true, g2: true, g3: true}
	topmost := func(h uintptr) bool { return h == top1 || h == top2 }

	cases := []struct {
		name  string
		above []uintptr // 从容器往上（紧挨容器的打头）
		want  uintptr
		need  bool
	}{
		{"垫在游戏窗下面，上面只有置顶窗", []uintptr{g3, g2, g1, top1, top2}, 0, true},
		{"上面还有别的程序的窗口：插到它后面", []uintptr{g3, g2, g1, other}, other, true},
		{"游戏窗之间夹着别的窗口：仍提到最高那个上面", []uintptr{g3, other, g2, g1}, 0, true},
		{"置顶窗夹在中间：跳过它取非置顶窗", []uintptr{g3, g2, top1, other}, other, true},
		{"紧挨容器的是折叠窗：照样提到可见游戏窗上面", []uintptr{uintptr(104), g3, g2}, 0, true},
		{"容器已经在游戏窗上面", []uintptr{other}, 0, false},
		{"上面什么都没有", nil, 0, false},
	}
	for _, c := range cases {
		got, need := coverAnchor(c.above, inGroup, topmost)
		if got != c.want || need != c.need {
			t.Fatalf("%s: got (anchor=%d need=%v)，期望 (anchor=%d need=%v)", c.name, got, need, c.want, c.need)
		}
	}
}

// groupAbove：看门狗用的判断——容器上面（往上数的序列里）出现本组游戏窗就是容器压住了它。
func TestGroupAbove(t *testing.T) {
	games := []uintptr{101, 102, 103}
	if groupAbove(nil, games) || groupAbove([]uintptr{300, 200}, games) || groupAbove([]uintptr{101}, nil) {
		t.Fatal("容器上面没有本组游戏窗时不应报压住")
	}
	if !groupAbove([]uintptr{300, 102, 200}, games) {
		t.Fatal("容器上面夹着本组游戏窗时应报压住")
	}
	if !groupAbove([]uintptr{101}, games) {
		t.Fatal("紧挨着的就是本组游戏窗时应报压住")
	}
}
