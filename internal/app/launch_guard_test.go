package app

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestNormalizeMaxLaunchFailures(t *testing.T) {
	if got := NormalizeMaxLaunchFailures(0); got != DefaultMaxLaunchFailures {
		t.Fatalf("0 应返回默认阈值 %d, got=%d", DefaultMaxLaunchFailures, got)
	}
	if got := NormalizeMaxLaunchFailures(-1); got != 0 {
		t.Fatalf("负数应关闭熔断返回 0, got=%d", got)
	}
	if got := NormalizeMaxLaunchFailures(25); got != 10 {
		t.Fatalf("过大阈值应钳制为 10, got=%d", got)
	}
	if got := NormalizeMaxLaunchFailures(4); got != 4 {
		t.Fatalf("正常值应原样返回 4, got=%d", got)
	}
}

func TestLaunchCircuitBreakerLifecycle(t *testing.T) {
	now := time.Date(2026, 12, 31, 19, 0, 0, 0, time.UTC)
	b := newLaunchCircuitBreaker()
	b.nowFn = func() time.Time { return now }

	// 连续失败 2 次未达阈值 3，不熔断
	if n := b.RecordFailure(101, "提前退出"); n != 1 {
		t.Fatalf("第 1 次失败计数异常: got=%d", n)
	}
	// 同一 PID 不应重复计数
	if n := b.RecordFailure(101, "重复上报"); n != 1 {
		t.Fatalf("同 PID 重复上报不应增加计数: got=%d", n)
	}
	if n := b.RecordFailure(102, "提前退出"); n != 2 {
		t.Fatalf("第 2 次失败计数异常: got=%d", n)
	}
	if err := b.Check(3, 3); err != nil {
		t.Fatalf("未达阈值不应熔断: %v", err)
	}

	// 第 3 次失败后：场上已有实例时应熔断，但场上无实例时允许单开排障
	if n := b.RecordFailure(103, "显存不足"); n != 3 {
		t.Fatalf("第 3 次失败计数异常: got=%d", n)
	}
	err := b.Check(3, 3)
	if err == nil || !errors.Is(err, ErrLaunchCircuitOpen) {
		t.Fatalf("达到阈值且已有运行实例时应触发 ErrLaunchCircuitOpen: got=%v", err)
	}
	if err := b.Check(0, 3); err != nil {
		t.Fatalf("场上无运行实例时不应拦截单开: %v", err)
	}
	if err := b.Check(3, 0); err != nil {
		t.Fatalf("关闭熔断（limit=0）时不应拦截: %v", err)
	}

	// 超过冷却窗口后自动衰减解除
	now = now.Add(launchFailureResetWindow + time.Second)
	if err := b.Check(3, 3); err != nil {
		t.Fatalf("超过冷却窗口后应自动解除熔断: %v", err)
	}

	// 重新触发后，成功或 Reset 均应立即解除
	b.RecordFailure(201, "失败1")
	b.RecordFailure(202, "失败2")
	if err := b.Check(2, 2); err == nil {
		t.Fatal("达到阈值 2 时应触发熔断")
	}
	b.RecordSuccess()
	if err := b.Check(2, 2); err != nil {
		t.Fatalf("任意实例启动成功后应清零解除熔断: %v", err)
	}

	b.RecordFailure(301, "失败A")
	b.RecordFailure(302, "失败B")
	if err := b.Check(2, 2); err == nil {
		t.Fatal("达到阈值 2 时应再次触发熔断")
	}
	b.Reset()
	if err := b.Check(2, 2); err != nil {
		t.Fatalf("Reset 后应立即解除熔断: %v", err)
	}
}

func TestExecuteGroupBatchStopsOnCircuitBreaker(t *testing.T) {
	oldStagger := launchStaggerFn
	launchStaggerFn = func() time.Duration { return 0 }
	defer func() { launchStaggerFn = oldStagger }()

	plan := groupLaunchPlan{
		picked: []Account{
			{Channel: "netease", UserID: "u1", Username: "A1"},
			{Channel: "netease", UserID: "u2", Username: "A2"},
			{Channel: "netease", UserID: "u3", Username: "A3"},
			{Channel: "netease", UserID: "u4", Username: "A4"},
		},
	}

	calls := 0
	started, err := executeGroupBatch(plan, groupBatchOps{
		precheck: func(in []Account) ([]Account, []string, []string, int) {
			return in, []string{"t1", "t2", "t3", "t4"}, []string{"netease", "netease", "netease", "netease"}, 0
		},
		before:  func() error { return nil },
		prepare: func(a Account) (string, error) { return `C:\mock\` + a.UserID + `\sky.exe`, nil },
		start: func(a Account, path, tk, ch string, order int64) error {
			calls++
			if calls == 2 {
				return fmt.Errorf("%w：已连续 3 次启动失败", ErrLaunchCircuitOpen)
			}
			return nil
		},
	})
	if err == nil || !errors.Is(err, ErrLaunchCircuitOpen) {
		t.Fatalf("触发熔断应返回包装了 ErrLaunchCircuitOpen 的错误，实际: %v", err)
	}
	if calls != 2 {
		t.Fatalf("第 2 个触发熔断后应立即中止后续拉起，实际调用次数=%d", calls)
	}
	if len(started) != 1 {
		t.Fatalf("应返回已成功拉起的 1 个账号，实际=%d", len(started))
	}
}
