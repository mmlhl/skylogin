package win

// 原生错误弹窗自动确认：巡检指定游戏进程弹出的"服务器繁忙/服务器错误/网络异常"等
// 原生模态框，并自动点击确认/确定/重试按钮，避免多开挂机或启动期间被弹窗卡住。

import (
	"fmt"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	procEnumChildWindows = user32dll.NewProc("EnumChildWindows")
	procIsWindowEnabled  = user32dll.NewProc("IsWindowEnabled")
)

const (
	bmClick               = 0x00F5
	bmClickCloseWait      = 150 * time.Millisecond
	bmClickPollInterval   = 30 * time.Millisecond
	bmClickSendTimeoutMs  = 500
	dialogSummaryMaxRunes = 40
)

// 枚举顶层与子窗口共用静态回调，避免反复调用 syscall.NewCallback 耗尽回调槽位。
var (
	dialogEnumMu       sync.Mutex
	dialogEnumPID      uint32
	dialogEnumExclude  uintptr
	dialogEnumTopList  []uintptr
	dialogEnumChildren []uintptr
)

var dialogEnumTopCb = syscall.NewCallback(func(h, _ uintptr) uintptr {
	if h == dialogEnumExclude {
		return 1
	}
	if vis, _, _ := procIsWindowVisible.Call(h); vis == 0 {
		return 1
	}
	var pid uint32
	_, _, _ = procGetWindowThreadProcessID.Call(h, uintptr(unsafe.Pointer(&pid)))
	if pid != dialogEnumPID {
		return 1
	}
	dialogEnumTopList = append(dialogEnumTopList, h)
	return 1
})

var dialogEnumChildCb = syscall.NewCallback(func(h, _ uintptr) uintptr {
	dialogEnumChildren = append(dialogEnumChildren, h)
	return 1
})

type dialogCandidate struct {
	hwnd   uintptr
	title  string
	class  string
	isTool bool
	hasBox bool
}

// DismissErrorDialog 查找并自动确认指定进程弹出的服务器/网络错误原生模态框。
//
// 优先向确认按钮发送 BM_CLICK（不抢焦点、不动鼠标）；若 150ms 内弹窗仍未关闭，
// 则回退到 clickFn（为 nil 时默认用 ClickClientPoint 点击按钮中心）。
// 若主窗带 WS_DISABLED 且存在未匹配的可见顶层弹窗，返回 clicked=false 与诊断摘要。
func DismissErrorDialog(pid uint32, clickFn func(hwnd uintptr, w, h int32) error) (clicked bool, summary string, err error) {
	if pid == 0 {
		return false, "", nil
	}
	mainHwnd := MainWindowOfPID(pid)
	topWins := enumVisibleTopWindowsOfPID(pid, mainHwnd)
	if len(topWins) == 0 {
		return false, "", nil
	}

	var unrecognized []dialogCandidate
	for _, dlgHwnd := range topWins {
		title := windowText(dlgHwnd)
		cls := windowClassName(dlgHwnd)
		children := enumChildWindows(dlgHwnd)

		texts := make([]string, 0, 1+len(children))
		if strings.TrimSpace(title) != "" {
			texts = append(texts, title)
		}

		var btnHwnd uintptr
		var btnText string
		var firstBodyText string
		for _, ch := range children {
			chText := windowText(ch)
			chCls := windowClassName(ch)
			if trimmed := strings.TrimSpace(chText); trimmed != "" {
				texts = append(texts, trimmed)
				if firstBodyText == "" && !isButtonClass(chCls) {
					firstBodyText = trimmed
				}
			}
			if btnHwnd != 0 {
				continue
			}
			if !isWindowVisibleAndEnabled(ch) {
				continue
			}
			if isButtonClass(chCls) && isConfirmButtonText(chText) {
				btnHwnd = ch
				btnText = strings.TrimSpace(chText)
			}
		}

		if isServerErrorDialogText(texts) && btnHwnd != 0 {
			if err := clickDialogConfirmButton(dlgHwnd, btnHwnd, clickFn); err != nil {
				return false, "", err
			}
			return true, formatClickedDialogSummary(title, firstBodyText, cls, btnText), nil
		}

		exStyle, _, _ := procGetWindowLongW.Call(dlgHwnd, gwlExStyle)
		_, hasBox := getWindowRect(dlgHwnd)
		unrecognized = append(unrecognized, dialogCandidate{
			hwnd:   dlgHwnd,
			title:  title,
			class:  cls,
			isTool: exStyle&wsExToolWindow != 0,
			hasBox: hasBox,
		})
	}

	if mainHwnd != 0 && len(unrecognized) > 0 && isWindowDisabled(mainHwnd) {
		cand := pickDiagnosticCandidate(unrecognized)
		return false, formatUnrecognizedModalSummary(cand.class, cand.title), nil
	}
	return false, "", nil
}

// enumVisibleTopWindowsOfPID 枚举 pid 下除 exclude 之外的全部可见顶层窗口（按 Z 序）。
func enumVisibleTopWindowsOfPID(pid uint32, exclude uintptr) []uintptr {
	dialogEnumMu.Lock()
	defer dialogEnumMu.Unlock()
	dialogEnumPID = pid
	dialogEnumExclude = exclude
	dialogEnumTopList = nil
	_, _, _ = procEnumWindows.Call(dialogEnumTopCb, 0)
	out := make([]uintptr, len(dialogEnumTopList))
	copy(out, dialogEnumTopList)
	dialogEnumTopList = nil
	return out
}

// enumChildWindows 枚举指定父窗口下的所有子控件句柄。
func enumChildWindows(parent uintptr) []uintptr {
	dialogEnumMu.Lock()
	defer dialogEnumMu.Unlock()
	dialogEnumChildren = nil
	_, _, _ = procEnumChildWindows.Call(parent, dialogEnumChildCb, 0)
	out := make([]uintptr, len(dialogEnumChildren))
	copy(out, dialogEnumChildren)
	dialogEnumChildren = nil
	return out
}

// clickDialogConfirmButton 先发 BM_CLICK，若 150ms 内窗口未消失再走真实鼠标点击兜底。
func clickDialogConfirmButton(dlgHwnd, btnHwnd uintptr, clickFn func(hwnd uintptr, w, h int32) error) error {
	var res uintptr
	_, _, _ = wallSendMessageTimeout.Call(
		btnHwnd,
		bmClick,
		0,
		0,
		uintptr(smtoAbortIfHung),
		uintptr(bmClickSendTimeoutMs),
		uintptr(unsafe.Pointer(&res)),
	)
	if waitDialogClosed(dlgHwnd, bmClickCloseWait) {
		return nil
	}

	var cr windowRect
	if ret, _, _ := procGetClientRect.Call(btnHwnd, uintptr(unsafe.Pointer(&cr))); ret == 0 {
		return nil
	}
	w, h := cr.right-cr.left, cr.bottom-cr.top
	if w <= 0 || h <= 0 {
		return nil
	}
	if clickFn != nil {
		return clickFn(btnHwnd, w, h)
	}
	ClickClientPoint(btnHwnd, w/2, h/2)
	return nil
}

func waitDialogClosed(dlgHwnd uintptr, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if !isDialogStillVisible(dlgHwnd) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(bmClickPollInterval)
	}
}

func isDialogStillVisible(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	if ok, _, _ := procIsWindow.Call(hwnd); ok == 0 {
		return false
	}
	vis, _, _ := procIsWindowVisible.Call(hwnd)
	return vis != 0
}

func isWindowVisibleAndEnabled(hwnd uintptr) bool {
	if vis, _, _ := procIsWindowVisible.Call(hwnd); vis == 0 {
		return false
	}
	en, _, _ := procIsWindowEnabled.Call(hwnd)
	return en != 0
}

func isWindowDisabled(hwnd uintptr) bool {
	style, _, _ := procGetWindowLongW.Call(hwnd, gwlStyle)
	return style&wsDisabled != 0
}

func windowText(hwnd uintptr) string {
	var buf [512]uint16
	n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	if int(n) >= len(buf) {
		n = uintptr(len(buf) - 1)
	}
	return syscall.UTF16ToString(buf[:n])
}

func windowClassName(hwnd uintptr) string {
	var buf [128]uint16
	n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	if int(n) >= len(buf) {
		n = uintptr(len(buf) - 1)
	}
	return syscall.UTF16ToString(buf[:n])
}

func isButtonClass(cls string) bool {
	return strings.Contains(strings.ToLower(cls), "button")
}

// isServerErrorDialogText 判断弹窗文本是否属于可自动确认的服务器/网络错误提示。
// 含有破坏性或无关操作关键词时一律拒判，避免误点退出/卸载/删除等确认框。
func isServerErrorDialogText(texts []string) bool {
	errorKeywords := []string{
		"服务器繁忙",
		"服务器错误",
		"网络异常",
		"连接服务器",
		"请求超时",
		"连接超时",
		"通信失败",
	}
	blockedKeywords := []string{
		"退出",
		"卸载",
		"删除",
	}

	matchedError := false
	for _, raw := range texts {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		for _, bad := range blockedKeywords {
			if strings.Contains(t, bad) {
				return false
			}
		}
		if !matchedError {
			for _, kw := range errorKeywords {
				if strings.Contains(t, kw) {
					matchedError = true
					break
				}
			}
		}
	}
	return matchedError
}

// isConfirmButtonText 判断按钮文本是否为常见的确认/确定/重试动作。
func isConfirmButtonText(text string) bool {
	s := strings.TrimSpace(strings.ReplaceAll(text, "&", ""))
	if s == "" {
		return false
	}
	switch s {
	case "确认", "确定", "重试":
		return true
	}
	for _, prefix := range []string{"确认", "确定", "重试"} {
		if strings.HasPrefix(s, prefix) {
			rest := strings.TrimSpace(s[len(prefix):])
			switch strings.ToUpper(rest) {
			case "(OK)", "(O)", "(R)", "(RETRY)", "(Y)":
				return true
			}
		}
	}
	return false
}

func pickDiagnosticCandidate(cands []dialogCandidate) dialogCandidate {
	for _, c := range cands {
		if !c.isTool && c.hasBox {
			return c
		}
	}
	for _, c := range cands {
		if c.hasBox {
			return c
		}
	}
	return cands[0]
}

func formatClickedDialogSummary(title, body, cls, btnText string) string {
	head := strings.TrimSpace(title)
	if head == "" {
		head = strings.TrimSpace(body)
	}
	if head == "" {
		head = strings.TrimSpace(cls)
	}
	head = truncateRunes(head, dialogSummaryMaxRunes)
	if head == "" {
		return fmt.Sprintf("[%s]", btnText)
	}
	return fmt.Sprintf("%s [%s]", head, btnText)
}

func formatUnrecognizedModalSummary(cls, title string) string {
	detail := strings.TrimSpace(strings.TrimSpace(cls) + " " + strings.TrimSpace(title))
	if detail == "" {
		return "未识别模态框"
	}
	return "未识别模态框: " + detail
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "…"
}
