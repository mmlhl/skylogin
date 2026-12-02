package win

// 后台省资源用到的两个系统能力。
//
//  1. 后台模式（PROCESS_MODE_BACKGROUND_BEGIN）：Win10 1809+ 的 EcoQoS，
//     进程的 CPU 调度、磁盘/网络优先级都会被压到很低，前台完全不受影响；
//     切回前台时用 PROCESS_MODE_BACKGROUND_END 恢复。
//  2. EmptyWorkingSet：把工作集尽量换出到页面文件，任务管理器里的内存
//     占用立刻下降；切回前台时靠缺页重新读回来（会有一点加载感）。
//
// 刻意不做"挂起进程/挂起线程"：游戏在后台也在跑心跳和渲染，挂起会掉线
// 甚至崩，代价比省下来的 CPU 大得多。

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	psapiDLL            = windows.NewLazySystemDLL("psapi.dll")
	procEmptyWorkingSet = psapiDLL.NewProc("EmptyWorkingSet")
)

// SetBackgroundMode 把进程切到后台模式（background=true）或恢复前台模式。
//
// 跨进程打不开句柄（进程刚退出）或权限不足时会返回错误：上层（app 层的
// powerSet）安全忽略即可，下一轮巡检会再试，这里不需要重试逻辑。
// 保持签名不变，tools/powertest 依赖它编译。
func SetBackgroundMode(pid uint32, background bool) error {
	h, err := windows.OpenProcess(
		windows.PROCESS_SET_INFORMATION|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	class := uint32(windows.PROCESS_MODE_BACKGROUND_END)
	if background {
		class = windows.PROCESS_MODE_BACKGROUND_BEGIN
	}
	return windows.SetPriorityClass(h, class)
}

// TrimWorkingSet 压缩进程工作集（内存换出）。失败通常是没有权限，忽略即可。
func TrimWorkingSet(pid uint32) error {
	h, err := windows.OpenProcess(
		windows.PROCESS_QUERY_INFORMATION|windows.PROCESS_SET_QUOTA, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	if r, _, callErr := procEmptyWorkingSet.Call(uintptr(h)); r == 0 {
		return callErr
	}
	return nil
}

// ── CPU 硬上限（Job Object） ────────────────────────────────────
//
// 只调优先级并不会让一个"一直在渲染"的游戏少用 CPU：机器没跑满时，
// 低优先级照样能拿到空余的核。真正能压住的是 Job 的 CPU 速率控制：
// 把进程放进一个只有一个成员的 Job，设 HARD_CAP，超出就被调度器扣住。

const (
	jobCPUEnable  = 0x1
	jobCPUHardCap = 0x4
)

// jobCPURateControl 对应 JOBOBJECT_CPU_RATE_CONTROL_INFORMATION。
type jobCPURateControl struct {
	ControlMask uint32
	Rate        uint32 // 与 Weight/MinRate/MaxRate 共用，这里只用 Rate
}

// CPUJob 是一个只装一个客户端的 Job。
type CPUJob struct{ h windows.Handle }

// NewCPUJob 建 Job、把进程放进去，并按 percent（占整机 CPU 的百分比）限速。
func NewCPUJob(pid uint32, percent int) (*CPUJob, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	defer windows.CloseHandle(h)
	if err := windows.AssignProcessToJobObject(job, h); err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	j := &CPUJob{h: job}
	if err := j.SetCap(percent); err != nil {
		j.Close()
		return nil, err
	}
	return j, nil
}

// SetCap 设置上限；percent<=0 表示解除限制（改成不启用速率控制）。
func (j *CPUJob) SetCap(percent int) error {
	if j == nil || j.h == 0 {
		return nil
	}
	info := jobCPURateControl{}
	if percent > 0 {
		if percent > 100 {
			percent = 100
		}
		info.ControlMask = jobCPUEnable | jobCPUHardCap
		info.Rate = uint32(percent * 100) // 单位是 1/100 百分比
	}
	_, err := windows.SetInformationJobObject(j.h, windows.JobObjectCpuRateControlInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	return err
}

// Close 关掉 Job 句柄（不会杀进程；进程会留在已销毁的 Job 语义里继续跑）。
func (j *CPUJob) Close() {
	if j != nil && j.h != 0 {
		windows.CloseHandle(j.h)
		j.h = 0
	}
}