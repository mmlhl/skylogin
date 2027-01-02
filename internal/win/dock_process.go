//go:build windows

package win

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"unsafe"
)

// WebDockProcessOpts 启动独立 WebView2 容器子进程的参数。
type WebDockProcessOpts struct {
	DockID   string
	URL      string
	Title    string
	X, Y     int
	W, H     int
	DataRoot string
	// OnExit 子进程退出后的回调：不管怎么退的都会调（包括被 StopWebDockProcess 结束）。
	OnExit func()
}

var (
	dockProcMu    sync.Mutex
	dockProcesses = map[string]*exec.Cmd{}
)

// LaunchWebDockProcess 拉起（或重启）一个 --dock-window 容器子进程。
// 每个容器对应唯一一个 WebView2 窗口进程，避免阻塞主界面消息循环。
func LaunchWebDockProcess(opts WebDockProcessOpts) error {
	if opts.DockID == "" || opts.URL == "" {
		return fmt.Errorf("LaunchWebDockProcess 缺少 DockID 或 URL")
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("定位可执行文件失败: %w", err)
	}
	title := opts.Title
	if title == "" {
		title = "游戏容器"
	}
	w, h := opts.W, opts.H
	if w <= 0 {
		w = 1280
	}
	if h <= 0 {
		h = 760
	}
	args := []string{
		"--dock-window",
		"--dock-id", opts.DockID,
		"--dock-url", opts.URL,
		"--dock-title", title,
		"--dock-x", fmt.Sprintf("%d", opts.X),
		"--dock-y", fmt.Sprintf("%d", opts.Y),
		"--dock-w", fmt.Sprintf("%d", w),
		"--dock-h", fmt.Sprintf("%d", h),
		"--dock-data", filepath.Clean(opts.DataRoot),
	}

	StopWebDockProcess(opts.DockID)

	cmd := exec.Command(exe, args...)
	// 严禁设置 HideWindow: true：skylogin.exe 已以 -H=windowsgui 编译无控制台黑窗，
	// 设 HideWindow 会把 STARTUPINFO.wShowWindow 置为 SW_HIDE，导致 WebView2 建窗后直接隐身。
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动容器子进程失败: %w", err)
	}

	dockProcMu.Lock()
	dockProcesses[opts.DockID] = cmd
	dockProcMu.Unlock()

	go func(id string, c *exec.Cmd, onExit func()) {
		_ = c.Wait()
		dockProcMu.Lock()
		if dockProcesses[id] == c {
			delete(dockProcesses, id)
		}
		dockProcMu.Unlock()
		if onExit != nil {
			onExit()
		}
	}(opts.DockID, cmd, opts.OnExit)

	return nil
}

// StopWebDockProcess 结束指定容器的子进程。
func StopWebDockProcess(dockID string) {
	if dockID == "" {
		return
	}
	dockProcMu.Lock()
	cmd := dockProcesses[dockID]
	delete(dockProcesses, dockID)
	dockProcMu.Unlock()

	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// StopAllWebDockProcesses 结束所有正在运行的容器子进程（退出或重新编排时调用）。
func StopAllWebDockProcesses() {
	dockProcMu.Lock()
	cmds := make([]*exec.Cmd, 0, len(dockProcesses))
	for id, cmd := range dockProcesses {
		cmds = append(cmds, cmd)
		delete(dockProcesses, id)
	}
	dockProcMu.Unlock()

	for _, cmd := range cmds {
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	}
}

// HasWebDockProcess 查询指定容器子进程是否仍在托管表中。
func HasWebDockProcess(dockID string) bool {
	dockProcMu.Lock()
	defer dockProcMu.Unlock()
	_, ok := dockProcesses[dockID]
	return ok
}

// WebDockProcessPID 返回容器子进程的 pid；容器不在托管表里（已关闭 / 从未拉起）时 ok=false。
func WebDockProcessPID(dockID string) (int, bool) {
	dockProcMu.Lock()
	cmd := dockProcesses[dockID]
	dockProcMu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return 0, false
	}
	return cmd.Process.Pid, true
}

// IsWebDockProcessPID 判断指定 PID 是否属于当前托管中的任意 WebView2 容器子进程。
func IsWebDockProcessPID(pid uint32) bool {
	if pid == 0 {
		return false
	}
	dockProcMu.Lock()
	defer dockProcMu.Unlock()
	for _, cmd := range dockProcesses {
		if cmd != nil && cmd.Process != nil && uint32(cmd.Process.Pid) == pid {
			return true
		}
	}
	return false
}

// WebDockWindowRect 容器窗口的实测矩形（物理像素）。
// pid → 主窗口 → 取窗口矩形；容器没在跑或窗口找不到时 ok=false。
func WebDockWindowRect(dockID string) (TargetRect, bool) {
	pid, ok := WebDockProcessPID(dockID)
	if !ok || pid <= 0 {
		return TargetRect{}, false
	}
	r, _, ok := WindowRectOfPID(uint32(pid))
	return r, ok
}

// WebDockClientRect 容器窗口客户区的屏幕矩形（物理像素）。容器进程吸附游戏窗口时
// 用的就是这块区域（ClientToScreen + GetClientRect）；--ctl docks 算期望位置要用同一
// 基准，拿带边框的窗口矩形去算会偏。
func WebDockClientRect(dockID string) (TargetRect, bool) {
	pid, ok := WebDockProcessPID(dockID)
	if !ok || pid <= 0 {
		return TargetRect{}, false
	}
	g, _ := enterPhysicalPixels()
	defer g.restore()
	h := MainWindowOfPID(uint32(pid))
	if h == 0 {
		return TargetRect{}, false
	}
	var cr windowRect
	var origin point
	if r1, _, _ := procGetClientRect.Call(h, uintptr(unsafe.Pointer(&cr))); r1 == 0 || cr.right <= cr.left || cr.bottom <= cr.top {
		return TargetRect{}, false
	}
	if r2, _, _ := procClientToScreen.Call(h, uintptr(unsafe.Pointer(&origin))); r2 == 0 {
		return TargetRect{}, false
	}
	return TargetRect{X: int(origin.X), Y: int(origin.Y), W: int(cr.right - cr.left), H: int(cr.bottom - cr.top)}, true
}
