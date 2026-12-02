package app

import (
	"testing"
	"time"
)

// ── Config 默认值：后台省资源默认关，避免未显式开启时强限 CPU/换出内存 ──

func TestIdlePowerSaveDefaults(t *testing.T) {
	var c Config
	if c.IdlePowerSaveEnabled() {
		t.Fatalf("IdlePowerSaveEnabled 未配置时应默认 false（关），实际 true")
	}
	if got := c.IdleTrimInterval(); got != 0 {
		t.Fatalf("IdleTrimInterval 未配置时应默认 0（不压缩工作集），实际 %v", got)
	}
	if got := c.IdleCPUPercent(); got != 0 {
		t.Fatalf("IdleCPUPercent 未配置时应默认 0（不设 CPU 硬上限），实际 %d", got)
	}
}

func TestIdlePowerSaveExplicitConfig(t *testing.T) {
	// 显式关闭/开启都要生效。
	off := false
	c := Config{IdlePowerSave: &off}
	if c.IdlePowerSaveEnabled() {
		t.Fatalf("显式配置 false 时 IdlePowerSaveEnabled 应为 false")
	}
	on := true
	c = Config{IdlePowerSave: &on}
	if !c.IdlePowerSaveEnabled() {
		t.Fatalf("显式配置 true 时 IdlePowerSaveEnabled 应为 true")
	}

	// 显式配置正数 IdleTrimSec 才生效。
	c = Config{IdleTrimSec: 30}
	if got := c.IdleTrimInterval(); got != 30*time.Second {
		t.Fatalf("IdleTrimSec=30 应返回 30s，实际 %v", got)
	}
	// 负数不压缩（返回 0）。
	c = Config{IdleTrimSec: -5}
	if got := c.IdleTrimInterval(); got != 0 {
		t.Fatalf("IdleTrimSec=-5 应返回 0，实际 %v", got)
	}

	// IdleCPUCap=3 会被钳位到最小 15%。
	c = Config{IdleCPUCap: 3}
	if got := c.IdleCPUPercent(); got != 15 {
		t.Fatalf("IdleCPUCap=3 应钳位到 15，实际 %d", got)
	}
	// 正常值原样生效。
	c = Config{IdleCPUCap: 40}
	if got := c.IdleCPUPercent(); got != 40 {
		t.Fatalf("IdleCPUCap=40 应返回 40，实际 %d", got)
	}
	// 超过 100 钳到 100。
	c = Config{IdleCPUCap: 200}
	if got := c.IdleCPUPercent(); got != 100 {
		t.Fatalf("IdleCPUCap=200 应钳位到 100，实际 %d", got)
	}
}

// ── 启动保护期：60 秒内（或还没发过票）绝不限流 ──

func TestShouldThrottleClient(t *testing.T) {
	now := time.Now()

	// 还没发过票（ticketSent 零值）：即便启动超过 60 秒也不限流。
	createdAt := now.Add(-2 * time.Hour)
	ticketSent := time.Time{}
	if shouldThrottleClient(now, createdAt, ticketSent) {
		t.Fatalf("ticketSent 为零值时应返回 false（不限流）")
	}

	// 启动保护期内（< 60 秒）且已发票：不限流。
	ticketSent = now.Add(-30 * time.Second)
	young := now.Add(-30 * time.Second)
	if shouldThrottleClient(now, young, ticketSent) {
		t.Fatalf("启动 30 秒（< bootGrace）时应返回 false")
	}
	// 恰好 60 秒边界：还未超过保护期，不限流。
	boundary := now.Add(-bootGrace)
	if shouldThrottleClient(now, boundary, ticketSent) {
		t.Fatalf("启动恰好 60 秒时应返回 false（须严格超过保护期）")
	}

	// 启动超过 60 秒且已发票：允许限流。
	old := now.Add(-5 * time.Minute)
	if !shouldThrottleClient(now, old, ticketSent) {
		t.Fatalf("启动超过 bootGrace 且已发票时应返回 true")
	}

	// 没有启动时间（createdAt 零值）：宁可不省资源也不误伤。
	if shouldThrottleClient(now, time.Time{}, ticketSent) {
		t.Fatalf("createdAt 为零值时应返回 false（不限流）")
	}
}
