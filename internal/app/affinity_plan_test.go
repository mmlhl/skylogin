package app

import (
	"fmt"
	"testing"

	"skylogin/internal/win"
)

// 打印本机在各批量下实际会绑的掩码（机器相关，只记日志）。
func TestAffinityPlanOnThisMachine(t *testing.T) {
	topo, ok := win.DetectCPUTopology()
	if !ok {
		t.Skip("拿不到 CPU 拓扑")
	}
	if topo.PerformanceMask == topo.AllMask {
		t.Skip("非混合架构，不会绑核")
	}
	t.Logf("本机：物理 P 核 %d 个，P 线程 %d 个，P 掩码 %b，全部掩码 %b",
		len(topo.PerformanceGroups), len(topo.PerformanceThreads), topo.PerformanceMask, topo.AllMask)
	for _, total := range []int{1, 2, 3, 6, 7, 12, 16} {
		masks := make([]string, 0, 3)
		for _, order := range []int{0, 1, total - 1} {
			if order < 0 {
				continue
			}
			masks = append(masks, fmt.Sprintf("槽%d=%b", order, pickAffinityMask(
				topo.PerformanceGroups, topo.PerformanceThreads,
				topo.PerformanceMask, topo.AllMask, total, order)))
		}
		t.Logf("  %2d 开 → %v", total, masks)
	}
}
