package app

// 多开启动期把客户端绑到性能核（P 核），启动窗口结束后解绑。
//
// 背景见 .ai/19：混合架构上 E 核吞吐只有 P 核的四成，而游戏启动阶段
// （登记 + 一次约 1.1GB 的加载）有内部时限；落在 E 核上的实例会被拖到超时后
// 自行退出（实测 2 开里绑 E 核的那个 6.6 秒就退出）。绑 P 核能直接消掉这个死因，
// 解绑是为了让进游戏后的渲染线程重新用满所有核。

import (
	"sync"
	"sync/atomic"
	"time"

	"skylogin/internal/fever"
	"skylogin/internal/win"
)

const (
	// affinityReleaseAfter 启动期绑核的持续时间。加载/登记窗口在 15 秒内结束，
	// 30 秒解绑留足余量；解绑晚了只会让渲染线程多挤一会儿，不会掉号。
	affinityReleaseAfter = 30 * time.Second
)

var (
	topologyOnce sync.Once
	topology     win.CPUTopology
	topologyOK   bool

	// launchBatchSize 本轮多开的实例总数：launchMany / 启动组在拉起前写入，
	// launchAt 里按它决定"独占物理核"还是"全部绑 P 核"。
	launchBatchSize atomic.Int32

	pinWarnOnce sync.Once
)

// cpuTopology 懒加载一次处理器拓扑（进程生命周期内不变）。
func cpuTopology() (win.CPUTopology, bool) {
	topologyOnce.Do(func() { topology, topologyOK = win.DetectCPUTopology() })
	return topology, topologyOK
}

// pickAffinityMask 决定某个槽位要绑哪个掩码，0 表示不绑。纯函数，便于单测。
//
//	实例数 ≥2 且 ≤ 物理 P 核数        → 每个实例独占一个物理 P 核（同核两线程）
//	实例数 >  物理 P 核数但 ≤ P 线程数 → 每个实例独占一个 P 逻辑线程
//	实例数 >  P 线程数                → 全部绑"全部 P 核"（不退回 E 核）
//	单开                              → 绑"全部 P 核"（混合架构上只排除 E 核）
//	非混合架构（perfMask == allMask）  → 不绑，保持系统默认调度
//
// "独占逻辑线程"这一档来自实测：16 开时给每个实例独占一个逻辑 CPU，
// 存活率 94%（基线 71%）；都是"全员绑 P 核"则互相抢核，退化回基线。
func pickAffinityMask(groups, threads []uintptr, perfMask, allMask uintptr, total, order int) uintptr {
	if perfMask == 0 || allMask == 0 || len(groups) == 0 || order < 0 {
		return 0
	}
	if perfMask == allMask {
		return 0
	}
	if total >= 2 && total <= len(groups) {
		return groups[order%len(groups)]
	}
	if total >= 2 && len(threads) > 0 && total <= len(threads) {
		return threads[order%len(threads)]
	}
	return perfMask
}

// pinClientAffinity 在客户端刚拉起时把它绑到 P 核，并安排一次解绑。
// 任何一步失败都只记一次日志并保持系统默认调度，不影响启动流程。
func pinClientAffinity(pid uint32, order int64, multi bool) {
	if pid == 0 || !loadConfig().PinPCoresEnabled() {
		return
	}
	topo, ok := cpuTopology()
	if !ok {
		return
	}
	total := 1
	if multi {
		total = int(launchBatchSize.Load())
		if total < 2 {
			total = 2 // 批次数量未知时按多开处理
		}
	}
	slot := int(order)
	if slot < 0 {
		slot = 0
	}
	mask := pickAffinityMask(topo.PerformanceGroups, topo.PerformanceThreads, topo.PerformanceMask, topo.AllMask, total, slot)
	if mask == 0 {
		return
	}
	if err := win.SetProcessAffinity(pid, mask); err != nil {
		pinWarnOnce.Do(func() {
			logf("启动期绑核失败（%v），本次按系统默认调度", err)
		})
		return
	}
	go func(p uint32, all uintptr) {
		time.Sleep(affinityReleaseAfter)
		if fever.ProcessAlive(p) {
			// 解绑失败（进程刚好退出/权限）无所谓，忽略。
			_ = win.SetProcessAffinity(p, all)
		}
	}(pid, topo.AllMask)
}

// logAffinityPlan 每批多开记一行，方便现场确认这次到底绑了多少核。
func logAffinityPlan(total int, multi bool) {
	if !loadConfig().PinPCoresEnabled() {
		return
	}
	topo, ok := cpuTopology()
	if !ok || topo.PerformanceMask == topo.AllMask {
		return
	}
	n := len(topo.PerformanceGroups)
	if multi && total > 0 {
		launchBatchSize.Store(int32(total))
	}
	threads := len(topo.PerformanceThreads)
	if multi && total >= 2 && total <= n {
		logf("多开：%d 个实例按 P 核绑定（物理 P 核 %d 个，启动期每实例独占一核，%v 后解绑）",
			total, n, affinityReleaseAfter)
		return
	}
	if multi && total > n && threads > 0 && total <= threads {
		logf("多开：%d 个实例按 P 核绑定（物理 P 核 %d 个 / P 线程 %d 个，启动期每实例独占一个线程，%v 后解绑）",
			total, n, threads, affinityReleaseAfter)
		return
	}
	logf("多开：实例绑到全部 P 核（物理 P 核 %d 个 / P 线程 %d 个，共 %d 个逻辑核，%v 后解绑）",
		n, threads, bitsCount(topo.PerformanceMask), affinityReleaseAfter)
}

// bitsCount 数掩码里的 1（只用于日志，不需要极致性能）。
func bitsCount(m uintptr) int {
	n := 0
	for m != 0 {
		n += int(m & 1)
		m >>= 1
	}
	return n
}
