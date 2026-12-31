package fever

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// queryProcessImagePath 通过标准 Win32 API 查询指定 PID 的完整可执行文件路径。
// 进程已退出或权限不足时返回空串。
func queryProcessImagePath(pid uint32) string {
	if pid == 0 {
		return ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)

	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:size])
}

// isImageBaseMatch 判断镜像路径的文件基名（忽略大小写）是否命中任一允许列表。
func isImageBaseMatch(imagePath string, allowed ...string) bool {
	if strings.TrimSpace(imagePath) == "" {
		return false
	}
	base := filepath.Base(imagePath)
	for _, want := range allowed {
		if strings.EqualFold(base, want) {
			return true
		}
	}
	return false
}

// isSkyProcess 判断目标 PID 当前是否确认为光遇主程序（sky.exe），用于防 PID 复用误杀。
func isSkyProcess(pid uint32) bool {
	return isImageBaseMatch(queryProcessImagePath(pid), "sky.exe")
}

// terminateIfImage 在终止前先校验目标 PID 的镜像基名（忽略大小写），不匹配则安全跳过避免 PID 复用误杀。
func terminateIfImage(pid uint32, allowed ...string) (bool, error) {
	if pid == 0 || !isImageBaseMatch(queryProcessImagePath(pid), allowed...) {
		return false, nil
	}
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return false, err
	}
	defer windows.CloseHandle(h)
	if err := windows.TerminateProcess(h, 1); err != nil {
		return false, err
	}
	return true, nil
}

// terminateIfSkyProcess 仅当目标 PID 对应进程确认为 sky.exe 时才打开并终止该进程，不匹配则安全跳过。
func terminateIfSkyProcess(pid uint32) (bool, error) {
	return terminateIfImage(pid, "sky.exe")
}
