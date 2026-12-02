// 对已经在跑的进程试一下 CPU 硬上限，量前后占用。
package main

import (
	"flag"
	"fmt"
	"runtime"
	"time"

	"golang.org/x/sys/windows"

	"skylogin/internal/win"
)

func cpuPercent(pid uint32, d time.Duration) float64 {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return -1
	}
	defer windows.CloseHandle(h)
	var c, e, k1, u1, k2, u2 windows.Filetime
	_ = windows.GetProcessTimes(h, &c, &e, &k1, &u1)
	t0 := time.Now()
	time.Sleep(d)
	_ = windows.GetProcessTimes(h, &c, &e, &k2, &u2)
	k := time.Duration(k2.Nanoseconds() - k1.Nanoseconds())
	u := time.Duration(u2.Nanoseconds() - u1.Nanoseconds())
	return float64(k+u) / float64(time.Since(t0)) / float64(runtime.NumCPU()) * 100
}

func main() {
	pid := flag.Uint("pid", 0, "目标进程")
	cap := flag.Int("cap", 2, "CPU 上限（整机百分比）")
	sec := flag.Int("sec", 5, "每次测量秒数")
	flag.Parse()
	if *pid == 0 {
		fmt.Println("需要 -pid")
		return
	}
	p := uint32(*pid)
	before := cpuPercent(p, time.Duration(*sec)*time.Second)
	fmt.Printf("限制前：%.2f%%（整机，约 %.2f 核）\n", before, before*float64(runtime.NumCPU())/100)

	job, err := win.NewCPUJob(p, *cap)
	if err != nil {
		fmt.Println("建 Job / 放进程失败:", err)
		return
	}
	defer job.Close()
	time.Sleep(700 * time.Millisecond)
	after := cpuPercent(p, time.Duration(*sec)*time.Second)
	fmt.Printf("限制后（%d%%）：%.2f%%（整机，约 %.2f 核）\n", *cap, after, after*float64(runtime.NumCPU())/100)

	if err := job.SetCap(0); err != nil {
		fmt.Println("解除失败:", err)
	}
	time.Sleep(500 * time.Millisecond)
	rel := cpuPercent(p, time.Duration(*sec)*time.Second)
	fmt.Printf("解除后：%.2f%%（整机，约 %.2f 核）\n", rel, rel*float64(runtime.NumCPU())/100)
}
