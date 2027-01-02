package app

import (
	"testing"
	"time"
)

func TestShouldTriggerAltGuard(t *testing.T) {
	cases := []struct {
		name              string
		altDown           bool
		comboOtherDown    bool
		fgIsSky           bool
		fgIsOwnUI         bool
		cursorVisible     bool
		cursorPinnedToSky bool
		want              bool
	}{
		{"未按 Alt 不触发", false, false, true, false, false, true, false},
		{"其他应用正常按 Alt（光标可见、非游戏前台）绝不触发", true, false, false, false, true, false, false},
		{"游戏内按 Alt+Tab 切窗不干扰", true, true, true, false, false, true, false},
		{"前景为光遇按 Alt 触发释鼠守护", true, false, true, false, true, false, true},
		{"前景为容器按 Alt 触发后台释鼠", true, false, false, true, true, false, true},
		{"外部应用但光标仍被游戏隐藏锁定，按 Alt 触发救急释放", true, false, false, false, false, false, true},
		{"外部应用但光标被后台游戏钉死在中心，按 Alt 触发救急释放", true, false, false, false, true, true, true},
	}

	for _, tc := range cases {
		got := shouldTriggerAltGuard(
			tc.altDown, tc.comboOtherDown,
			tc.fgIsSky, tc.fgIsOwnUI,
			tc.cursorVisible, tc.cursorPinnedToSky,
		)
		if got != tc.want {
			t.Errorf("%s: got=%v want=%v", tc.name, got, tc.want)
		}
	}
}

func TestMouseGuardModesAndShortenAfterEnter(t *testing.T) {
	now := time.Now().UnixNano()
	in3Min := now + int64(3*time.Minute)
	past := now - int64(time.Second)

	// 关闭时恒为 false
	if mouseGuardActiveAt(false, true, in3Min, now) {
		t.Fatalf("关闭状态不应激活")
	}
	// 全程守护忽略截止时刻
	if !mouseGuardActiveAt(true, true, 0, now) || !mouseGuardActiveAt(true, true, past, now) {
		t.Fatalf("全程守护应无视截止时刻持续激活")
	}
	// 默认限时守护：未到期激活、到期停止
	if !mouseGuardActiveAt(true, false, in3Min, now) {
		t.Fatalf("3 分钟上限内应处于激活态")
	}
	if mouseGuardActiveAt(true, false, past, now) {
		t.Fatalf("超过截止时刻应自动停止")
	}

	// 验证全部进入后 10 秒提前收紧（只缩不延）
	oldOn := mouseGuardOn.Load()
	oldAlways := mouseGuardAlways.Load()
	oldUntil := arbiterUntil.Load()
	oldShort := arbiterShortened.Load()
	defer func() {
		mouseGuardOn.Store(oldOn)
		mouseGuardAlways.Store(oldAlways)
		arbiterUntil.Store(oldUntil)
		arbiterShortened.Store(oldShort)
	}()

	SyncMouseGuardConfig(true, 3)
	arbiterShortened.Store(false)
	arbiterUntil.Store(time.Now().Add(3 * time.Minute).UnixNano())
	ShortenMouseGuardAfterEnter(10 * time.Second)
	rem := time.Until(time.Unix(0, arbiterUntil.Load()))
	if rem <= 5*time.Second || rem > 11*time.Second {
		t.Fatalf("全部进入后应将剩余时间收紧到约 10 秒，实际=%v", rem)
	}

	// 全程模式下 ShortenMouseGuardAfterEnter 不应写入截止时刻
	SyncMouseGuardConfig(true, -1)
	arbiterShortened.Store(false)
	arbiterUntil.Store(0)
	ShortenMouseGuardAfterEnter(10 * time.Second)
	if arbiterUntil.Load() != 0 {
		t.Fatalf("全程守护模式不应被收紧截止时刻")
	}
}
