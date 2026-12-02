package app

// 后台省资源：多开时只有前台那个客户端用满速，其余切到 Windows 后台模式
// （PROCESS_MODE_BACKGROUND_BEGIN / EcoQoS），并定期压缩工作集。
//
// 不做"挂起进程/挂起线程"：游戏在后台也要跑心跳和渲染，挂起会掉线、甚至
// 崩，代价比省下来的 CPU 大。这里只调优先级和内存，随时可逆。
//
// 切回前台立刻恢复（3 秒巡检 + 焦点事件各触发一次），否则会有人觉得
// "切过去怎么卡一下"。

import (
	"runtime"
	"sync"
	"time"

	"skylogin/internal/win"
)

const (
	idlePowerSweep = 3 * time.Second // 巡检间隔
	// bootGrace 启动保护期：客户端从启动到进入大厅的这段最吃资源的窗口期，
	// 期间绝不限流、不压内存，否则会卡顿甚至掉号（掉号=票据链路被打断）。
	bootGrace = 60 * time.Second
)

func numCPU() int { return runtime.NumCPU() }

var (
	idlePowerMu sync.Mutex
	idleMode    = map[uint32]bool{}      // 已进入后台模式的 pid
	idleTrimAt  = map[uint32]time.Time{} // 上次压缩工作集的时间
	idleJobs    = map[uint32]*win.CPUJob{}
	idleJobFail = map[uint32]bool{} // 放不进 Job 的只记一次
)

// StartPowerSaver 常驻巡检 goroutine（客户端少于 2 个时空转）。
func StartPowerSaver() {
	go func() {
		for {
			win.SleepMs(int(idlePowerSweep / time.Millisecond))
			powerCycle()
		}
	}()
}

// powerCycle 按前台状态调整每个客户端。
func powerCycle() {
	pids := runningPids()
	if len(pids) == 0 {
		idlePowerMu.Lock()
		idleMode = map[uint32]bool{}
		idleTrimAt = map[uint32]time.Time{}
		idlePowerMu.Unlock()
		return
	}

	cfg := loadConfig()
	if !cfg.IdlePowerSaveEnabled() {
		for _, pid := range pids {
			powerSet(pid, false)
		}
		return
	}

	_, fgPid := win.ForegroundWindow()
	if fgPid == 0 {
		return // 前台读不清，这一轮不动手（避免把正在玩的切到后台）
	}
	// 只有一个客户端时不折腾：它就是用户唯一在用的那个。
	if len(pids) < 2 {
		powerSet(pids[0], false)
		return
	}

	trimEvery := cfg.IdleTrimInterval()
	cpuPercent := cfg.IdleCPUPercent()
	for _, pid := range pids {
		background := pid != fgPid
		// 启动保护期内的客户端（或还没发过票的）绝不折腾：不切后台、
		// 不设 CPU 上限、不压工作集；如果之前已经在后台，先恢复前台。
		createdAt, ticketSent := slotTimes(pid)
		if !shouldThrottleClient(time.Now(), createdAt, ticketSent) {
			powerSet(pid, false)
			powerCap(pid, false, 0)
			continue
		}
		powerSet(pid, background)
		powerCap(pid, background, cpuPercent)
		if background && trimEvery > 0 {
			maybeTrim(pid, trimEvery)
		}
	}
}

// shouldThrottleClient 判断一个客户端是否允许被后台省资源手段"限流"。
//
// 纯函数，方便单测。规则：
//   - 还没发过票（ticketSent 为零值）→ 不限流：票据链路没走通之前游戏
//     卡在最敏感的登录阶段，任何压制都可能直接导致掉号；
//   - 没有启动时间（createdAt 为零值，比如是老版本启动的进程）→ 不限流，
//     宁可少省资源也不能误伤；
//   - 启动不满 bootGrace（60 秒）→ 不限流：加载期的 CPU 高占用是正常现象。
//   - 其余情况 → 可以限流。
func shouldThrottleClient(now, createdAt, ticketSent time.Time) bool {
	if ticketSent.IsZero() || createdAt.IsZero() {
		return false
	}
	return now.Sub(createdAt) > bootGrace
}

// slotTimes 返回某个 pid 对应客户端的启动时间和首票时间；查不到都返回零值。
func slotTimes(pid uint32) (createdAt, ticketSent time.Time) {
	clientsMu.Lock()
	defer clientsMu.Unlock()
	slot, ok := clients[pid]
	if !ok || slot == nil {
		return time.Time{}, time.Time{}
	}
	return slot.createdAt, slot.ticketSent
}

// powerSet 只在状态变化时调用系统接口，并记一行日志。
func powerSet(pid uint32, background bool) {
	idlePowerMu.Lock()
	old, seen := idleMode[pid]
	idlePowerMu.Unlock()
	if seen && old == background {
		return
	}
	if err := win.SetBackgroundMode(pid, background); err != nil {
		// 进程刚退出 / 权限不足：不记录状态，下一轮再试
		return
	}
	idlePowerMu.Lock()
	idleMode[pid] = background
	idlePowerMu.Unlock()
	if background {
		logf("省资源：%s 转入后台模式（CPU / 磁盘优先级降低）", displayNameOfPid(pid))
	} else if seen {
		logf("省资源：%s 恢复前台模式", displayNameOfPid(pid))
	}
}

// powerCap 用 Job 的 CPU 速率控制给后台客户端设硬上限；前台解除。
//
// 光靠优先级压不住一直在渲染的游戏（机器没跑满时低优先级照样吃满空余核），
// 所以这里用 JOB_OBJECT_CPU_RATE_CONTROL + HARD_CAP 真正扣住。
func powerCap(pid uint32, background bool, percent int) {
	idlePowerMu.Lock()
	job := idleJobs[pid]
	idlePowerMu.Unlock()

	if !background {
		if job != nil {
			_ = job.SetCap(0)
		}
		return
	}
	if percent <= 0 {
		return // 配置成 0 = 不限制
	}
	if job == nil {
		idlePowerMu.Lock()
		failed := idleJobFail[pid]
		idlePowerMu.Unlock()
		if failed {
			return
		}
		j, err := win.NewCPUJob(pid, percent)
		if err != nil {
			idlePowerMu.Lock()
			idleJobFail[pid] = true
			idlePowerMu.Unlock()
			logf("省资源：%s 放不进 CPU 限制（%v），只用后台优先级", displayNameOfPid(pid), err)
			return
		}
		idlePowerMu.Lock()
		idleJobs[pid] = j
		idlePowerMu.Unlock()
		logf("省资源：%s 后台 CPU 上限 %d%%（约 %.2f 核）", displayNameOfPid(pid), percent, float64(percent)*float64(numCPU())/100)
		return
	}
	_ = job.SetCap(percent)
}

// maybeTrim 每隔 interval 压缩一次后台客户端的工作集。
func maybeTrim(pid uint32, interval time.Duration) {
	idlePowerMu.Lock()
	last := idleTrimAt[pid]
	if time.Since(last) < interval {
		idlePowerMu.Unlock()
		return
	}
	idleTrimAt[pid] = time.Now()
	idlePowerMu.Unlock()
	_ = win.TrimWorkingSet(pid)
}

// forgetPowerState 客户端退出时清掉记录（pid 会被系统复用）。
func forgetPowerState(pid uint32) {
	idlePowerMu.Lock()
	job := idleJobs[pid]
	delete(idleMode, pid)
	delete(idleTrimAt, pid)
	delete(idleJobs, pid)
	delete(idleJobFail, pid)
	idlePowerMu.Unlock()
	job.Close()
}
