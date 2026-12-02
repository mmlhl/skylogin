package app

import (
	"sync"
	"time"

	"skylogin/internal/fever"
	"skylogin/internal/win"
)

const (
	errorDialogWatchTimeout = 120 * time.Second
	errorDialogPollInterval = 1500 * time.Millisecond
	errorDialogMaxClicks    = 5
)

// errorDialogClickMu 串行化兜底鼠标点击，避免多开并发弹窗时互相争抢光标。
var errorDialogClickMu sync.Mutex

// startErrorDialogWatch 启动协程监视指定游戏进程是否弹出原生服务器/网络错误模态框。
// 最长监视 120 秒；当客户端被停止、进程退出或累计自动确认 5 次后提前结束。
func startErrorDialogWatch(pid uint32, label string, logf func(string, ...any)) {
	if pid == 0 {
		return
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	go watchErrorDialogs(pid, label, logf)
}

func watchErrorDialogs(pid uint32, label string, logf func(string, ...any)) {
	deadline := time.Now().Add(errorDialogWatchTimeout)
	clicks := 0
	loggedUnknown := false

	clickFn := func(hwnd uintptr, w, h int32) error {
		errorDialogClickMu.Lock()
		defer errorDialogClickMu.Unlock()
		holdWallPassthrough(true)
		defer holdWallPassthrough(false)
		win.ClickClientPoint(hwnd, w/2, h/2)
		return nil
	}

	for time.Now().Before(deadline) {
		time.Sleep(errorDialogPollInterval)
		if isErrorDialogClientStopped(pid) || !fever.ProcessAlive(pid) {
			return
		}
		clicked, summary, err := win.DismissErrorDialog(pid, clickFn)
		if err != nil {
			continue
		}
		if clicked {
			clicks++
			logf("自动确认弹窗（%s，pid=%d）：%s", label, pid, summary)
			if clicks >= errorDialogMaxClicks {
				return
			}
			continue
		}
		if summary != "" && !loggedUnknown {
			loggedUnknown = true
			logf("检测到未识别模态框（%s，pid=%d）：%s", label, pid, summary)
		}
	}
}

func isErrorDialogClientStopped(pid uint32) bool {
	clientsMu.Lock()
	s := clients[pid]
	stopped := s != nil && s.stopped
	clientsMu.Unlock()
	return stopped
}
