package win

import (
	"fmt"
	"testing"
)

// 打印检测到的处理器拓扑（j 机器相关，所以只记日志，不断言具体数值）。
func TestDetectCPUTopologyDump(t *testing.T) {
	entries, err := readCPUSets()
	if err != nil {
		t.Skipf("拿不到 CPU set：%v", err)
	}
	t.Logf("CPU set 条目 %d 个", len(entries))
	for _, e := range entries {
		t.Logf("  group=%d lp=%d core=%d eff=%d id=%d", e.Group, e.LogicalProcessorIndex, e.CoreIndex, e.EfficiencyClass, e.Id)
	}
	topo, ok := DetectCPUTopology()
	t.Logf("拓扑: ok=%v groups=%d perfMask=%b allMask=%b", ok, len(topo.PerformanceGroups), topo.PerformanceMask, topo.AllMask)
	for i, g := range topo.PerformanceGroups {
		t.Logf("  性能核组 %d: %b", i, g)
	}
	_ = fmt.Sprint()
}
