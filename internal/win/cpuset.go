package win

// 多开绑核：识别性能核（P 核）并给指定进程设 CPU 亲和性。
//
// 为什么需要：混合架构（Intel 12 代以后）里 E 核单线程吞吐只有 P 核的四成，
// 而游戏启动阶段（登记 + 一次约 1.1GB 的加载）有内部时限。实测把 2 开中的
// 一个实例绑到 E 核，它 6.6 秒就自己退出；绑 P 核的正常加载进游戏。
// 完整背景与实测数据见 .ai/19-多开掉号-根因与绑核方案.md。

import (
	"fmt"
	"sort"
	"unsafe"

	"golang.org/x/sys/windows"
)

const cpuSetInformationClass = 0 // SystemCpuSetInformation

var (
	kernel32                       = windows.NewLazySystemDLL("kernel32.dll")
	procGetSystemCpuSetInformation = kernel32.NewProc("GetSystemCpuSetInformation")
	procSetProcessAffinityMask     = kernel32.NewProc("SetProcessAffinityMask")
)

// cpuSetEntry 对应 SYSTEM_CPU_SET_INFORMATION（每项 32 字节，含 8 字节对齐）。
type cpuSetEntry struct {
	Size                  uint32
	Type                  uint32
	Id                    uint32
	Group                 uint16
	LogicalProcessorIndex uint8
	CoreIndex             uint8
	LastLevelCacheIndex   uint8
	NumaNodeIndex         uint8
	EfficiencyClass       uint8
	Flags                 uint8
	Reserved              uint32
	AllocationTag         uint64
}

// CPUTopology 是本机处理器拓扑的快照（只含 Group 0）。
type CPUTopology struct {
	// PerformanceGroups 每个性能核"物理核"的逻辑线程掩码，按掩码排序。
	PerformanceGroups []uintptr
	// PerformanceThreads 每个性能核"逻辑线程"的单比特掩码，按掩码排序。
	PerformanceThreads []uintptr
	// PerformanceMask 全部性能核逻辑处理器的掩码。
	PerformanceMask uintptr
	// AllMask Group 0 全部逻辑处理器的掩码（解绑时用）。
	AllMask uintptr
}

// DetectCPUTopology 读取处理器拓扑并识别性能核：EfficiencyClass 最大的一档。
//
// 注意方向：Intel 混合架构的 CPUID（leaf 0x1A）把性能核标成**更高的**效率等级，
// 本机实测 i5-13490F 是 P 核 eff=1、E 核 eff=0（用逐核吞吐验证过：eff=1 的
// 0~11 号线程吞吐 ~1.0，eff=0 的 12~15 号只有 0.4）。所以取 max 才是 P 核。
//
// 非混合架构上所有核的效率等级相同，PerformanceMask 会等于 AllMask，
// 上层据此保持系统默认调度（不做任何绑定）。拿不到信息时返回 false。
func DetectCPUTopology() (CPUTopology, bool) {
	var out CPUTopology
	entries, err := readCPUSets()
	if err != nil || len(entries) == 0 {
		return out, false
	}

	// 只处理 Group 0：SetProcessAffinityMask 的掩码不能跨处理器组。
	maxEff := uint8(0)
	var group0 []cpuSetEntry
	for _, e := range entries {
		if e.Group != 0 {
			continue
		}
		group0 = append(group0, e)
		if e.EfficiencyClass > maxEff {
			maxEff = e.EfficiencyClass
		}
	}
	if len(group0) == 0 {
		return out, false
	}

	coreMasks := map[uint8]uintptr{}
	for _, e := range group0 {
		bit := uintptr(1) << uint(e.LogicalProcessorIndex)
		out.AllMask |= bit
		if e.EfficiencyClass != maxEff {
			continue
		}
		out.PerformanceMask |= bit
		out.PerformanceThreads = append(out.PerformanceThreads, bit)
		coreMasks[e.CoreIndex] |= bit
	}
	if out.PerformanceMask == 0 || out.AllMask == 0 {
		return out, false
	}
	for _, m := range coreMasks {
		out.PerformanceGroups = append(out.PerformanceGroups, m)
	}
	// map 遍历无序，排序保证同一台机器每次分配稳定（也便于单测）。
	sort.Slice(out.PerformanceGroups, func(i, j int) bool {
		return out.PerformanceGroups[i] < out.PerformanceGroups[j]
	})
	sort.Slice(out.PerformanceThreads, func(i, j int) bool {
		return out.PerformanceThreads[i] < out.PerformanceThreads[j]
	})
	return out, true
}

// readCPUSets 调 GetSystemCpuSetInformation 读出全部 CPU set 项。
func readCPUSets() ([]cpuSetEntry, error) {
	var needed uint32
	// 第一次调用只为拿所需缓冲区大小（此时必然返回 0 并留下 needed）。
	procGetSystemCpuSetInformation.Call(0, 0, uintptr(unsafe.Pointer(&needed)), 0, 0)
	if needed == 0 {
		return nil, fmt.Errorf("GetSystemCpuSetInformation 不可用")
	}
	buf := make([]byte, needed)
	var returned uint32
	r, _, callErr := procGetSystemCpuSetInformation.Call(
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)),
		uintptr(unsafe.Pointer(&returned)), 0, 0)
	if r == 0 {
		return nil, fmt.Errorf("GetSystemCpuSetInformation 失败: %v", callErr)
	}

	entrySize := int(unsafe.Sizeof(cpuSetEntry{}))
	var out []cpuSetEntry
	for off := 0; off+entrySize <= int(returned); {
		ent := (*cpuSetEntry)(unsafe.Pointer(&buf[off]))
		if ent.Size == 0 {
			break
		}
		if ent.Type == 0 { // CpuSetInformation
			out = append(out, *ent)
		}
		off += int(ent.Size)
	}
	return out, nil
}

// SetProcessAffinity 给指定进程设 CPU 亲和性掩码（对它的所有线程生效）。
func SetProcessAffinity(pid uint32, mask uintptr) error {
	if pid == 0 || mask == 0 {
		return nil
	}
	h, err := windows.OpenProcess(
		windows.PROCESS_SET_INFORMATION|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	if r, _, callErr := procSetProcessAffinityMask.Call(uintptr(h), mask); r == 0 {
		return fmt.Errorf("SetProcessAffinityMask: %v", callErr)
	}
	return nil
}
