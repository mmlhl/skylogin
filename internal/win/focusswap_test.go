package win

import (
	"sync"
	"testing"
	"time"
)

// 这些单测只验证"该换谁"的决策：ApplySwap 被替换成 mock，不碰任何真实窗口。
// 统一用 250ms 默认防抖，等待窗口取 450ms，留够调度抖动余量。

// swapRecorder 记录 ApplySwap 的调用（定时器在别的 goroutine 上回调，必须加锁）。
type swapRecorder struct {
	mu    sync.Mutex
	calls [][2]SwapSlot
	ch    chan [2]SwapSlot
}

func newSwapRecorder() *swapRecorder {
	return &swapRecorder{ch: make(chan [2]SwapSlot, 16)}
}

func (r *swapRecorder) apply(a, b SwapSlot) {
	r.mu.Lock()
	r.calls = append(r.calls, [2]SwapSlot{a, b})
	r.mu.Unlock()
	select {
	case r.ch <- [2]SwapSlot{a, b}:
	default:
	}
}

func (r *swapRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

// waitOne 等一次换位；超时即失败。
func (r *swapRecorder) waitOne(t *testing.T, timeout time.Duration) [2]SwapSlot {
	t.Helper()
	select {
	case p := <-r.ch:
		return p
	case <-time.After(timeout):
		t.Fatalf("等了 %v 仍没有换位回调", timeout)
		return [2]SwapSlot{}
	}
}

// expectNone 断言此后一段时间内不再有换位回调（用来验"不该换"）。
func (r *swapRecorder) expectNone(t *testing.T, wait time.Duration, why string) {
	t.Helper()
	select {
	case p := <-r.ch:
		t.Fatalf("%s，却发生了换位：%d -> %d", why, p[0].PID, p[1].PID)
	case <-time.After(wait):
	}
}

// TestFocusSwapDebounceMergesBurst 测试 1：辅位快速连续激活多次，
// 250ms 防抖合并成一次换位。
func TestFocusSwapDebounceMergesBurst(t *testing.T) {
	slots := []SwapSlot{
		{PID: 1, AccountKey: "aux", Rect: TargetRect{X: 0, W: 640, H: 360}},
		{PID: 2, AccountKey: "prim", Rect: TargetRect{X: 700, W: 640, H: 360}, IsPrimary: true, LastActive: time.Now().Add(-time.Hour)},
	}
	rec := newSwapRecorder()
	c := NewFocusSwapController(slots, true, rec.apply)
	defer c.Stop()

	if c.Debounce != 250*time.Millisecond {
		t.Fatalf("默认防抖应为 250ms，得到 %v", c.Debounce)
	}
	// 连续 6 次激活，间隔远小于防抖：只有最后一次该生效
	for i := 0; i < 6; i++ {
		c.OnActivated(1)
		time.Sleep(20 * time.Millisecond)
	}
	got := rec.waitOne(t, 2*time.Second)
	if got[0].PID != 1 || got[1].PID != 2 {
		t.Fatalf("换位方向不对：新主位=%d 新辅位=%d", got[0].PID, got[1].PID)
	}
	// 再等一个防抖周期，确认被合并掉的那 5 次不会补发
	rec.expectNone(t, 450*time.Millisecond, "防抖应合并连续激活")
	if n := rec.count(); n != 1 {
		t.Fatalf("连续激活应只换位 1 次，实际 %d 次", n)
	}
}

// TestFocusSwapLRUReplacesStalestPrimary 测试 2：两个主位时，辅位顶掉
// 更早活跃的那个（LRU），矩形与主位标记互换。
func TestFocusSwapLRUReplacesStalestPrimary(t *testing.T) {
	slots := []SwapSlot{
		{PID: 1, AccountKey: "A", Rect: TargetRect{X: 10, Y: 20, W: 640, H: 360, ZOrder: 1}, IsPrimary: true},
		{PID: 2, AccountKey: "B", Rect: TargetRect{X: 700, Y: 20, W: 640, H: 360, ZOrder: 2}, IsPrimary: true},
		{PID: 3, AccountKey: "C", Rect: TargetRect{X: 1400, Y: 20, W: 640, H: 360, ZOrder: 3}},
	}
	rec := newSwapRecorder()
	c := NewFocusSwapController(slots, true, rec.apply)
	defer c.Stop()

	// 先激活主位 A、再激活主位 B：A 的活跃时间更早
	c.OnActivated(1)
	time.Sleep(10 * time.Millisecond)
	c.OnActivated(2)
	// 切到辅位 C：应顶掉 A（更久没看过的那个），而不是 B
	c.OnActivated(3)

	got := rec.waitOne(t, 2*time.Second)
	if got[0].PID != 3 {
		t.Fatalf("新主位应是 C(3)，得到 %d", got[0].PID)
	}
	if got[1].PID != 1 {
		t.Fatalf("被顶掉的应是更早活跃的 A(1)，得到 %d", got[1].PID)
	}
	// 矩形互换：C 拿到 A 的格子，A 挪到 C 的格子
	if got[0].Rect.X != 10 || got[0].Rect.ZOrder != 1 {
		t.Fatalf("C 应继承 A 的矩形，得到 %+v", got[0].Rect)
	}
	if got[1].Rect.X != 1400 || got[1].Rect.ZOrder != 3 {
		t.Fatalf("A 应拿到 C 的矩形，得到 %+v", got[1].Rect)
	}
	// 内部状态：3=主位、1=辅位、2 仍是主位且没被碰过
	snap := c.Slots()
	byPID := map[uint32]SwapSlot{}
	for _, s := range snap {
		byPID[s.PID] = s
	}
	if !byPID[3].IsPrimary || byPID[1].IsPrimary || !byPID[2].IsPrimary {
		t.Fatalf("主位归属不对：%+v", snap)
	}
	if byPID[1].Rect.X != 1400 || byPID[3].Rect.X != 10 {
		t.Fatalf("槽位矩形没互换：%+v", snap)
	}
}

// TestFocusSwapManualPinWithoutAutoSwap 测试 3：关掉自动换位后，激活不换位，
// 但点 ★ 仍然立刻换位。
func TestFocusSwapManualPinWithoutAutoSwap(t *testing.T) {
	slots := []SwapSlot{
		{PID: 1, Rect: TargetRect{X: 0}, IsPrimary: true},
		{PID: 2, Rect: TargetRect{X: 800}},
	}
	rec := newSwapRecorder()
	c := NewFocusSwapController(slots, false, rec.apply)
	defer c.Stop()

	c.OnActivated(2)
	rec.expectNone(t, 450*time.Millisecond, "AutoSwap=false 时激活不应换位")

	c.PinPrimary(2)
	got := rec.waitOne(t, 2*time.Second)
	if got[0].PID != 2 || got[1].PID != 1 {
		t.Fatalf("手动置主方向不对：新主位=%d 新辅位=%d", got[0].PID, got[1].PID)
	}
	if !c.Slots()[1].IsPrimary || c.Slots()[0].IsPrimary {
		t.Fatalf("手动置主后槽位标记没更新：%+v", c.Slots())
	}
}

// TestFocusSwapPrimaryItselfNoSwap 测试 4：主位本身的激活/置主只刷新活跃时间，
// 不产生换位。
func TestFocusSwapPrimaryItselfNoSwap(t *testing.T) {
	stale := time.Now().Add(-time.Hour)
	slots := []SwapSlot{
		{PID: 1, Rect: TargetRect{X: 0}, IsPrimary: true, LastActive: stale},
		{PID: 2, Rect: TargetRect{X: 800}, IsPrimary: true, LastActive: stale},
	}
	rec := newSwapRecorder()
	c := NewFocusSwapController(slots, true, rec.apply)
	defer c.Stop()

	c.OnActivated(1)
	rec.expectNone(t, 450*time.Millisecond, "主位激活不应换位")
	if got := c.Slots()[0].LastActive; !got.After(stale) {
		t.Fatalf("主位激活应刷新活跃时间，得到 %v", got)
	}

	c.PinPrimary(1)
	rec.expectNone(t, 100*time.Millisecond, "对已是主位的窗口点 ★ 不应换位")
	if n := rec.count(); n != 0 {
		t.Fatalf("全程不应有换位，实际 %d 次", n)
	}
}

// TestFocusSwapForegroundRecheck 测试 5：防抖到期时若已不是前台（只是被
// Alt+Tab 划过去），不换位；仍在前台才换。
// 两种情形各用一个控制器：IsForeground 在启动前注入，避免和定时器 goroutine 抢写。
func TestFocusSwapForegroundRecheck(t *testing.T) {
	freshSlots := func() []SwapSlot {
		return []SwapSlot{
			{PID: 1, Rect: TargetRect{X: 0}, IsPrimary: true, LastActive: time.Now().Add(-time.Hour)},
			{PID: 2, Rect: TargetRect{X: 800}},
		}
	}

	// 情形一：到期时已不是前台 → 不换位，槽位原封不动
	rec := newSwapRecorder()
	c := NewFocusSwapController(freshSlots(), true, rec.apply)
	c.IsForeground = func(pid uint32) bool { return false }
	defer c.Stop()
	c.OnActivated(2)
	rec.expectNone(t, 450*time.Millisecond, "到期时已不是前台不应换位")
	if c.Slots()[1].IsPrimary {
		t.Fatalf("复核不过时槽位不应变动：%+v", c.Slots())
	}

	// 情形二：到期时仍是前台 → 正常换位
	rec2 := newSwapRecorder()
	c2 := NewFocusSwapController(freshSlots(), true, rec2.apply)
	c2.IsForeground = func(pid uint32) bool { return pid == 2 }
	defer c2.Stop()
	c2.OnActivated(2)
	got := rec2.waitOne(t, 2*time.Second)
	if got[0].PID != 2 || got[1].PID != 1 {
		t.Fatalf("复核通过后换位方向不对：%d -> %d", got[0].PID, got[1].PID)
	}
}

// TestFocusSwapPinCancelsPending 额外覆盖：手动置主会取消挂起的防抖，
// 不会在随后又补一次换位（否则两个窗口会互相弹回去）。
func TestFocusSwapPinCancelsPending(t *testing.T) {
	slots := []SwapSlot{
		{PID: 1, Rect: TargetRect{X: 0}, IsPrimary: true, LastActive: time.Now().Add(-time.Hour)},
		{PID: 2, Rect: TargetRect{X: 800}},
	}
	rec := newSwapRecorder()
	c := NewFocusSwapController(slots, true, rec.apply)
	defer c.Stop()

	c.OnActivated(2) // 起防抖
	c.PinPrimary(2)  // 立刻换位并取消挂起
	got := rec.waitOne(t, 2*time.Second)
	if got[0].PID != 2 {
		t.Fatalf("手动置主应立刻生效：%+v", got)
	}
	rec.expectNone(t, 450*time.Millisecond, "手动置主应取消挂起的防抖")
	if n := rec.count(); n != 1 {
		t.Fatalf("应只有 1 次换位，实际 %d 次", n)
	}
}

// TestActiveFocusSwapGlobal 全局入口：Set/Trigger/Notify/Clear 的接线。
func TestActiveFocusSwapGlobal(t *testing.T) {
	slots := []SwapSlot{
		{PID: 7, Rect: TargetRect{X: 0}, IsPrimary: true},
		{PID: 8, Rect: TargetRect{X: 800}},
	}
	rec := newSwapRecorder()
	c := NewFocusSwapController(slots, true, rec.apply)
	SetActiveFocusSwap(c)
	defer ClearActiveFocusSwap()

	TriggerPinPrimary(8)
	got := rec.waitOne(t, 2*time.Second)
	if got[0].PID != 8 {
		t.Fatalf("全局置主入口没生效：%+v", got)
	}

	// Clear 之后入口应变成空操作（不 panic、不换位）
	ClearActiveFocusSwap()
	NotifyWindowActivated(7)
	TriggerPinPrimary(7)
	rec.expectNone(t, 350*time.Millisecond, "控制器摘掉后不应再有换位")
	if currentFocusSwap() != nil {
		t.Fatalf("ClearActiveFocusSwap 后不应还留着控制器")
	}
}

// userClickActivation：只有「左键按着 + 光标在窗口里」才算用户点了这个窗口。
// 启动期自动进入的提前台（左键松开）、光标在别处的按键，都不算。
func TestUserClickActivation(t *testing.T) {
	r := windowRect{left: 100, top: 200, right: 500, bottom: 600}
	inside := point{X: 300, Y: 400}
	cases := []struct {
		name              string
		lbDown, hasCursor bool
		cursor            point
		want              bool
	}{
		{"左键按着且光标在窗口里", true, true, inside, true},
		{"左键松开（提前台后再按键的合成点击）", false, true, inside, false},
		{"左键按着但光标在窗口外", true, true, point{X: 50, Y: 400}, false},
		{"左键按着但光标读不到", true, false, inside, false},
		{"右下角开区间外", true, true, point{X: 500, Y: 600}, false},
	}
	for _, c := range cases {
		if got := userClickActivation(c.lbDown, c.cursor, c.hasCursor, r); got != c.want {
			t.Fatalf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	if ActivatedByUserClick(0) {
		t.Fatal("空句柄不应算用户点击")
	}
}
