package app

// 多开启动失败熔断器：连续多次启动失败（进程拉起报错或启动观察期内未发票即闪退）后，
// 在场上仍有运行实例时暂停继续新开，防止显存/内存过载与级联闪退；
// 任意实例发票成功、用户停止释放资源、全部实例退出或超过冷却窗口后自动解除。

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultMaxLaunchFailures 默认连续启动失败熔断阈值（达到后在已有运行实例时暂停继续新开）。
	DefaultMaxLaunchFailures = 3
	// launchFailureResetWindow 无新失败超过该窗口后自动衰减重置熔断状态。
	launchFailureResetWindow = 3 * time.Minute
)

// ErrLaunchCircuitOpen 表示已触发多开连续启动失败熔断保护。
var ErrLaunchCircuitOpen = errors.New("launch circuit breaker open")

// NormalizeMaxLaunchFailures 规范化多开失败熔断阈值：
// 0 = 默认 3 次；负数 = 0（关闭熔断）；正数钳制在 1~10 次。
func NormalizeMaxLaunchFailures(raw int) int {
	if raw < 0 {
		return 0
	}
	if raw == 0 {
		return DefaultMaxLaunchFailures
	}
	if raw > 10 {
		return 10
	}
	return raw
}

type launchCircuitBreaker struct {
	mu                  sync.Mutex
	consecutiveFailures int
	lastFailureAt       time.Time
	lastReason          string
	recordedPIDs        map[uint32]bool
	nowFn               func() time.Time
}

func newLaunchCircuitBreaker() *launchCircuitBreaker {
	return &launchCircuitBreaker{
		recordedPIDs: make(map[uint32]bool),
		nowFn:        time.Now,
	}
}

var launchBreaker = newLaunchCircuitBreaker()

func (b *launchCircuitBreaker) now() time.Time {
	if b.nowFn != nil {
		return b.nowFn()
	}
	return time.Now()
}

// Check 判断当前是否已触发多开失败熔断。
// 仅在场上已有运行中实例（liveCount > 0）且连续失败达到阈值时拦截继续新开，
// 场上无运行实例时永不拦截单开排障；超冷却窗口自动衰减重置。
func (b *launchCircuitBreaker) Check(liveCount, limit int) error {
	if limit <= 0 || liveCount <= 0 {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.consecutiveFailures == 0 {
		return nil
	}
	if !b.lastFailureAt.IsZero() && b.now().Sub(b.lastFailureAt) > launchFailureResetWindow {
		b.resetLocked()
		return nil
	}
	if b.consecutiveFailures >= limit {
		reason := strings.TrimSpace(b.lastReason)
		if reason != "" {
			return fmt.Errorf("%w：已连续 %d 次启动失败（%s），为避免内存/显存过载已暂停继续新开（当前运行 %d 个）；请先停止部分游戏后再试",
				ErrLaunchCircuitOpen, b.consecutiveFailures, reason, liveCount)
		}
		return fmt.Errorf("%w：已连续 %d 次启动失败，为避免内存/显存过载已暂停继续新开（当前运行 %d 个）；请先停止部分游戏后再试",
			ErrLaunchCircuitOpen, b.consecutiveFailures, liveCount)
	}
	return nil
}

// RecordFailure 记录一次启动失败；传入非 0 pid 时自动去重，避免同一进程被重复计数。
func (b *launchCircuitBreaker) RecordFailure(pid uint32, reason string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if !b.lastFailureAt.IsZero() && now.Sub(b.lastFailureAt) > launchFailureResetWindow {
		b.resetLocked()
	}
	if pid != 0 {
		if b.recordedPIDs[pid] {
			return b.consecutiveFailures
		}
		b.recordedPIDs[pid] = true
	}
	b.consecutiveFailures++
	b.lastFailureAt = now
	if r := strings.TrimSpace(reason); r != "" {
		b.lastReason = r
	}
	return b.consecutiveFailures
}

// RecordSuccess 任意实例启动成功后立即清零连续失败计数。
func (b *launchCircuitBreaker) RecordSuccess() {
	b.mu.Lock()
	b.resetLocked()
	b.mu.Unlock()
}

// Reset 主动解除熔断状态（如用户停止游戏释放资源、或全部实例已退出）。
func (b *launchCircuitBreaker) Reset() {
	b.mu.Lock()
	b.resetLocked()
	b.mu.Unlock()
}

func (b *launchCircuitBreaker) resetLocked() {
	b.consecutiveFailures = 0
	b.lastFailureAt = time.Time{}
	b.lastReason = ""
	if len(b.recordedPIDs) > 0 {
		b.recordedPIDs = make(map[uint32]bool)
	}
}

func checkLaunchBreaker() error {
	return launchBreaker.Check(liveClients(), loadConfig().MaxLaunchFailures())
}
