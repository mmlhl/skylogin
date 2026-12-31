package win

// 游戏主窗启动期标题守卫：仅在客户端启动阶段按需运行，完成改名后立即退出，运行期零常驻开销。
//
// 原理：光遇 PC 的单实例检测是 FindWindowW("TgcMainWindow", "光·遇")，且只在启动阶段
// 建窗并检查一次，建窗改名后不会重置标题。因此无需安装全局常驻 WinEventHook，只需：
//  1. 每次拉起新进程前同步扫查一次桌面上的 TgcMainWindow（EnsureAllSkyTitlesRenamed），
//     把任何仍叫「光·遇」的窗口改名；
//  2. 新进程拉起后向 WatchSkyWindowTitleOnce 登记 PID，启动单个按需短轮询协程（30ms 间隔），
//     一旦该 PID 的 TgcMainWindow 出现并完成改名（或进程退出 / 超出 30s 启动期）即移出队列；
//     队列清空后协程自动退出，游戏正常运行期间零钩子、零线程、零 CPU 占用。

import (
	"fmt"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	// SkyWindowClass 光遇 PC 主窗口类名。
	SkyWindowClass = "TgcMainWindow"
	// SkyDefaultTitle 光遇 PC 引擎创建的默认主窗口标题（单实例检测锚点）。
	SkyDefaultTitle = "光·遇"

	titleWatchPollInterval = 30 * time.Millisecond
	titleWatchMaxDuration  = 30 * time.Second
)

var procGetWindowTextWTG = user32dll.NewProc("GetWindowTextW")

type pendingTitleWatch struct {
	title    string
	deadline time.Time
}

var titleWatch = struct {
	mu      sync.Mutex
	pending map[uint32]pendingTitleWatch
	running bool
	stopCh  chan struct{}
}{
	pending: map[uint32]pendingTitleWatch{},
}

// FormatClientWindowTitle 统一生成客户端窗口标题（与排列及重启恢复 parseClientTitle 格式一致）。
func FormatClientWindowTitle(label string, slot int) string {
	if slot <= 0 {
		slot = 1
	}
	label = strings.TrimSpace(label)
	if label == "" || label == SkyDefaultTitle {
		return fmt.Sprintf("%d · 光遇", slot)
	}
	return fmt.Sprintf("%d · %s", slot, label)
}

// needsSkyTitleRename 判断当前窗口标题是否会触发光遇单实例检测（默认标题或空标题）。
func needsSkyTitleRename(cur string) bool {
	return cur == "" || cur == SkyDefaultTitle
}

// resolveGuardedTitle 根据已登记标题或兜底规则生成绝对不会等于「光·遇」的新标题。
func resolveGuardedTitle(pid uint32, registered string, fallback func(uint32) string) string {
	if t := strings.TrimSpace(registered); t != "" && t != SkyDefaultTitle {
		return t
	}
	if fallback != nil {
		if t := strings.TrimSpace(fallback(pid)); t != "" && t != SkyDefaultTitle {
			return t
		}
	}
	return fmt.Sprintf("Sky · %d", pid)
}

// WatchSkyWindowTitleOnce 在进程启动期盯住该 PID 的 TgcMainWindow，一旦出现并改名即自动退场。
// 多个进程并发或错峰启动时共用同一个按需协程；全部完成后协程自动退出，平时零常驻开销。
func WatchSkyWindowTitleOnce(pid uint32, title string) {
	if pid == 0 {
		return
	}
	t := strings.TrimSpace(title)
	if t == "" || t == SkyDefaultTitle {
		t = fmt.Sprintf("Sky · %d", pid)
	}

	titleWatch.mu.Lock()
	titleWatch.pending[pid] = pendingTitleWatch{
		title:    t,
		deadline: time.Now().Add(titleWatchMaxDuration),
	}
	if !titleWatch.running {
		titleWatch.running = true
		stopCh := make(chan struct{})
		titleWatch.stopCh = stopCh
		go runSkyTitleWatchLoop(stopCh)
	}
	titleWatch.mu.Unlock()
}

// ForgetSkyWindowTitle 进程提前退出时立即从启动期观察队列移除。
func ForgetSkyWindowTitle(pid uint32) {
	if pid == 0 {
		return
	}
	titleWatch.mu.Lock()
	delete(titleWatch.pending, pid)
	titleWatch.mu.Unlock()
}

// StopTitleGuard 停止可能正在运行中的启动期改名协程（启动器退出时调用）。
func StopTitleGuard() {
	titleWatch.mu.Lock()
	titleWatch.pending = map[uint32]pendingTitleWatch{}
	ch := titleWatch.stopCh
	titleWatch.stopCh = nil
	titleWatch.running = false
	titleWatch.mu.Unlock()
	if ch != nil {
		select {
		case <-ch:
		default:
			close(ch)
		}
	}
}

// EnsureAllSkyTitlesRenamed 同步扫查桌面上全部 TgcMainWindow 窗口，把所有标题仍为「光·遇」
// （或空标题）的窗口立即改名，防止新拉起的光遇进程被 FindWindowW 拦下。
// 返回本次实际改名的窗口数。
func EnsureAllSkyTitlesRenamed(titleForPID func(pid uint32) string) int {
	titleWatch.mu.Lock()
	regCopy := make(map[uint32]string, len(titleWatch.pending))
	for pid, entry := range titleWatch.pending {
		regCopy[pid] = entry.title
	}
	titleWatch.mu.Unlock()

	renamed := 0
	var donePIDs []uint32
	for _, hwnd := range enumerateSkyMainWindows() {
		cur := getWindowTitleRaw(hwnd)
		pid := windowPIDRaw(hwnd)
		if !needsSkyTitleRename(cur) {
			if _, ok := regCopy[pid]; ok {
				donePIDs = append(donePIDs, pid)
			}
			continue
		}
		want := resolveGuardedTitle(pid, regCopy[pid], titleForPID)
		if setWindowTitleRaw(hwnd, want) {
			renamed++
			if _, ok := regCopy[pid]; ok {
				donePIDs = append(donePIDs, pid)
			}
		}
	}
	if len(donePIDs) > 0 {
		titleWatch.mu.Lock()
		for _, pid := range donePIDs {
			delete(titleWatch.pending, pid)
		}
		titleWatch.mu.Unlock()
	}
	return renamed
}

func runSkyTitleWatchLoop(stopCh chan struct{}) {
	ticker := time.NewTicker(titleWatchPollInterval)
	defer ticker.Stop()

	for {
		if stepSkyTitleWatch() {
			return
		}
		select {
		case <-stopCh:
			return
		case <-ticker.C:
		}
	}
}

// stepSkyTitleWatch 执行一轮启动期扫描；当队列清空时置 running=false 并返回 true 退出协程。
func stepSkyTitleWatch() bool {
	now := time.Now()
	titleWatch.mu.Lock()
	if len(titleWatch.pending) == 0 {
		titleWatch.running = false
		titleWatch.stopCh = nil
		titleWatch.mu.Unlock()
		return true
	}
	// 先清理已超时或已退出的 PID
	for pid, entry := range titleWatch.pending {
		if now.After(entry.deadline) || !pidAliveRaw(pid) {
			delete(titleWatch.pending, pid)
		}
	}
	if len(titleWatch.pending) == 0 {
		titleWatch.running = false
		titleWatch.stopCh = nil
		titleWatch.mu.Unlock()
		return true
	}
	snap := make(map[uint32]string, len(titleWatch.pending))
	for pid, entry := range titleWatch.pending {
		snap[pid] = entry.title
	}
	titleWatch.mu.Unlock()

	var donePIDs []uint32
	for _, hwnd := range enumerateSkyMainWindows() {
		pid := windowPIDRaw(hwnd)
		want, ok := snap[pid]
		if !ok {
			continue
		}
		cur := getWindowTitleRaw(hwnd)
		if !needsSkyTitleRename(cur) {
			donePIDs = append(donePIDs, pid)
			continue
		}
		if setWindowTitleRaw(hwnd, want) {
			donePIDs = append(donePIDs, pid)
		}
	}
	if len(donePIDs) == 0 {
		return false
	}

	titleWatch.mu.Lock()
	for _, pid := range donePIDs {
		delete(titleWatch.pending, pid)
	}
	empty := len(titleWatch.pending) == 0
	if empty {
		titleWatch.running = false
		titleWatch.stopCh = nil
	}
	titleWatch.mu.Unlock()
	return empty
}

func pidAliveRaw(pid uint32) bool {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	ev, err := windows.WaitForSingleObject(h, 0)
	return err == nil && ev == uint32(windows.WAIT_TIMEOUT)
}

var (
	skyEnumMu   sync.Mutex
	skyEnumList []uintptr
	skyEnumCb   = syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
		if windowClassRaw(hwnd) == SkyWindowClass {
			skyEnumList = append(skyEnumList, hwnd)
		}
		return 1
	})
)

func enumerateSkyMainWindows() []uintptr {
	skyEnumMu.Lock()
	defer skyEnumMu.Unlock()
	skyEnumList = skyEnumList[:0]
	_, _, _ = procEnumWindows.Call(skyEnumCb, 0)
	out := make([]uintptr, len(skyEnumList))
	copy(out, skyEnumList)
	return out
}

func windowPIDRaw(hwnd uintptr) uint32 {
	var pid uint32
	_, _, _ = procGetWindowThreadProcessID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	return pid
}

func windowClassRaw(hwnd uintptr) string {
	var buf [128]uint16
	n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}

func getWindowTitleRaw(hwnd uintptr) string {
	var buf [256]uint16
	n, _, _ := procGetWindowTextWTG.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}

func setWindowTitleRaw(hwnd uintptr, title string) bool {
	t, err := syscall.UTF16PtrFromString(title)
	if err != nil {
		return false
	}
	r, _, _ := procSetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(t)))
	return r != 0
}
