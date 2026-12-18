package win

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procCreateMutexW           = kernel32dll.NewProc("CreateMutexW")
	procFindWindowW            = user32dll.NewProc("FindWindowW")
	procSetForeground          = user32dll.NewProc("SetForegroundWindow")
	procShowWindow             = user32dll.NewProc("ShowWindow")
	procIsIconic               = user32dll.NewProc("IsIconic")
	procAllowSetForegroundWin  = user32dll.NewProc("AllowSetForegroundWindow")
)

const (
	errorAlreadyExists = 183
	swRestore          = 9
	swMaximize         = 3
)

var (
	mutexMu     sync.Mutex
	mutexHandle uintptr
)

// TryAcquireSingleInstance 创建一个命名互斥量。
// 返回 false 表示已有实例在运行（此时应激活旧窗口并退出）。
//
// 注意：判断"已存在"必须用 Call 自己返回的 errno。
// 单独再调一次 GetLastError 是不行的——两次调用之间 Go 运行时可能已经
// 做了别的系统调用，把 last error 冲掉了（这里踩过坑）。
func TryAcquireSingleInstance(name string) bool {
	namePtr, _ := syscall.UTF16PtrFromString(name)
	h, _, callErr := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(namePtr)))
	if h == 0 {
		return true // 创建失败就不拦，宁可多开也不要打不开
	}
	if errno, ok := callErr.(syscall.Errno); ok && errno == errorAlreadyExists {
		_ = windows.CloseHandle(windows.Handle(h))
		return false
	}
	mutexMu.Lock()
	if mutexHandle != 0 {
		_ = windows.CloseHandle(windows.Handle(mutexHandle))
	}
	mutexHandle = h
	mutexMu.Unlock()
	return true
}

// ReleaseSingleInstance 线程安全地释放当前进程持有的单实例互斥量，
// 供自更新重启前主动释放锁，避免新实例误判为已有实例正在运行。
func ReleaseSingleInstance() {
	mutexMu.Lock()
	h := mutexHandle
	mutexHandle = 0
	mutexMu.Unlock()
	if h != 0 {
		_ = windows.CloseHandle(windows.Handle(h))
	}
}

// LaunchDetached 以独立进程组启动指定可执行文件并立即分离进程句柄，
// 适用于自更新后拉起新版本 GUI 实例。workDir 为空时默认使用 exePath 所在目录。
func LaunchDetached(exePath string, args []string, workDir string) error {
	if strings.TrimSpace(exePath) == "" {
		return errors.New("启动路径不能为空")
	}
	if workDir == "" {
		workDir = filepath.Dir(exePath)
	}
	cmd := exec.Command(exePath, args...)
	cmd.Dir = workDir
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP,
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if cmd.Process != nil {
		return cmd.Process.Release()
	}
	return nil
}

// FocusWindowByTitle 找到标题匹配的窗口并置前；成功返回 true。
func FocusWindowByTitle(title string) bool {
	t, _ := syscall.UTF16PtrFromString(title)
	h, _, _ := procFindWindowW.Call(0, uintptr(unsafe.Pointer(t)))
	if h == 0 {
		return false
	}
	if iconic, _, _ := procIsIconic.Call(h); iconic != 0 {
		procShowWindow.Call(h, swRestore)
	}
	procSetForeground.Call(h)
	return true
}

// AllowSetForegroundWindow 显式允许指定 pid 的运行中实例把自己的窗口带到前台。
// 普通权限的新进程唤醒已有管理员实例时必须先调用它，否则 Windows 前台锁会拦住 SetForegroundWindow。
func AllowSetForegroundWindow(pid uint32) {
	if pid == 0 {
		return
	}
	_, _, _ = procAllowSetForegroundWin.Call(uintptr(pid))
}
