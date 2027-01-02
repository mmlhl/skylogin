package app

import (
	"testing"
)

// TestSetScanHostAndNoneConstant 验证实时更新扫码寄宿策略（不寄宿 / 指定宿主 / 自动挑）。
func TestSetScanHostAndNoneConstant(t *testing.T) {
	scanMu.Lock()
	old := scanHost
	scanMu.Unlock()
	t.Cleanup(func() { SetScanHost(old) })

	SetScanHost("  " + ScanHostNone + "  ")
	scanMu.Lock()
	got := scanHost
	scanMu.Unlock()
	if got != ScanHostNone {
		t.Fatalf("期望 %q，实际 %q", ScanHostNone, got)
	}

	SetScanHost("host-uid-1")
	scanMu.Lock()
	got = scanHost
	scanMu.Unlock()
	if got != "host-uid-1" {
		t.Fatalf("期望 host-uid-1，实际 %q", got)
	}
}

// TestHostPoolStatusDeduplicatesCopies 验证同一网易账号的原件与副本不会在寄宿池里重复出现。
func TestHostPoolStatusDeduplicatesCopies(t *testing.T) {
	setupStore(t, []Account{
		{Channel: "netease", PlayerID: "p600", UserID: "p600", Name: "主号安卓", Region: "android"},
		{Channel: "netease", PlayerID: "p600", UserID: "p600", CopyKey: "p600-2", Name: "主号iOS副本", Region: "ios"},
		{Channel: "huawei", PlayerID: "h600", UserID: "h600", Name: "华为号"},
	})

	pool := HostPoolStatus()
	if len(pool.Hosts) != 1 {
		t.Fatalf("同一网易号含副本应只计 1 个宿主条目，实际 %d: %+v", len(pool.Hosts), pool.Hosts)
	}
	if pool.Hosts[0].AccountID != "p600" {
		t.Fatalf("宿主 AccountID 应为 p600，实际 %q", pool.Hosts[0].AccountID)
	}
}

// TestPickHostSlotExplicitMissingDoesNotFallback 验证用户显式指定不存在/不可用的宿主时，
// PickHostSlot 必须返回错误，绝不静默去顶掉其他宿主的槽位。
func TestPickHostSlotExplicitMissingDoesNotFallback(t *testing.T) {
	setupStore(t, []Account{
		{Channel: "netease", PlayerID: "p700", UserID: "p700", Name: "普通号"},
	})

	_, _, err := PickHostSlot("non-existent-host")
	if err == nil {
		t.Fatal("显式指定不可用宿主时应返回错误")
	}
}
