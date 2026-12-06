//go:build windows

package win

import (
	"runtime"
	"unsafe"
)

func lockThreadAndRunTaskbar(ch <-chan taskbarOp) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	obj, err := initTaskbarList()
	for op := range ch {
		if obj == nil {
			obj, err = initTaskbarList()
		}
		var callErr error
		if err != nil {
			callErr = err
		} else if !frameAlive(op.hwnd) {
			callErr = nil
		} else {
			callErr = applyTaskbarTab(obj, op.hwnd, op.hide)
		}
		if op.done != nil {
			op.done <- callErr
		}
	}
	if obj != nil && obj.vtbl != nil {
		_, _, _ = procTaskbarCoUninitialize.Call()
	}
	_ = unsafe.Sizeof(0)
}
