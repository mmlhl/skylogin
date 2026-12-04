//go:build windows

package win

import "sync"

const (
	// 拖拽/调整大小期间将真实游戏窗异步停放到虚拟桌面之外，避免 DX/Vulkan 画面残留在原处。
	parkedOffscreenX     = -32000
	parkedOffscreenY     = -32000
	dockColorOnColorMode = 3
)

var (
	dockProcGetDC             = user32dll.NewProc("GetDC")
	dockProcReleaseDC         = user32dll.NewProc("ReleaseDC")
	dockProcUpdateWindow      = user32dll.NewProc("UpdateWindow")
	dockProcStretchBlt        = gdi32.NewProc("StretchBlt")
	dockProcSetStretchBltMode = gdi32.NewProc("SetStretchBltMode")
	dockProcSetBrushOrgEx     = gdi32.NewProc("SetBrushOrgEx")

	parkedMu    sync.Mutex
	parkedGames = make(map[uintptr]windowRect)
)

// scaleSnapshotSize 将截图尺寸按 maxW 等比缩小，用于缩放拖拽时的轻量预览。
// 当 maxW <= 0 或 w <= maxW 时保持原尺寸。
func scaleSnapshotSize(w, h, maxW int32) (int32, int32) {
	if w <= 0 || h <= 0 {
		return 0, 0
	}
	if maxW <= 0 || w <= maxW {
		return w, h
	}
	scaledH := int32(int64(h) * int64(maxW) / int64(w))
	if scaledH < 1 {
		scaledH = 1
	}
	return maxW, scaledH
}

// parkGameOffscreen 记录游戏窗原矩形，并将其异步移到屏幕外停放，避免阻挡快照预览或跨进程卡死拖拽。
func parkGameOffscreen(hwnd uintptr, orig windowRect) {
	if hwnd == 0 {
		return
	}
	parkedMu.Lock()
	if _, exists := parkedGames[hwnd]; !exists {
		parkedGames[hwnd] = orig
	}
	parkedMu.Unlock()

	ox := int32(parkedOffscreenX)
	oy := int32(parkedOffscreenY)
	procSetWindowPos.Call(
		hwnd, 0,
		uintptr(ox), uintptr(oy), 0, 0,
		swpNoSize|swpNoZOrder|swpNoActivate|swpNoSendChanging|swpAsyncWindowPos,
	)
}

// unparkGameToRect 结束停放并将游戏窗强制还原到目标矩形。
func unparkGameToRect(hwnd uintptr, x, y, w, h int32) {
	if hwnd == 0 {
		return
	}
	parkedMu.Lock()
	delete(parkedGames, hwnd)
	parkedMu.Unlock()

	moveWindowForce(hwnd, x, y, w, h)
}

// restoreParkedGameIfAny 当窗格或容器在拖拽中途销毁时，将仍处于停放状态的游戏窗恢复到原位。
func restoreParkedGameIfAny(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	parkedMu.Lock()
	orig, ok := parkedGames[hwnd]
	if ok {
		delete(parkedGames, hwnd)
	}
	parkedMu.Unlock()
	if !ok {
		return
	}
	w := orig.right - orig.left
	h := orig.bottom - orig.top
	if w > 0 && h > 0 {
		moveWindowForce(hwnd, orig.left, orig.top, w, h)
	}
}

// isGameParkedForDrag 判断游戏窗是否正因容器/小窗拖拽被临时停放到屏幕外。
func isGameParkedForDrag(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	parkedMu.Lock()
	_, ok := parkedGames[hwnd]
	parkedMu.Unlock()
	return ok
}

// captureScreenRegionBitmap 从桌面屏幕抓取指定区域位图；若指定 maxW 且宽于 maxW，则预缩放到轻量预览尺寸。
func captureScreenRegionBitmap(x, y, w, h, maxW int32) (bmp uintptr, bw, bh int32) {
	if w <= 0 || h <= 0 {
		return 0, 0, 0
	}
	screenDC, _, _ := dockProcGetDC.Call(0)
	if screenDC == 0 {
		return 0, 0, 0
	}
	defer dockProcReleaseDC.Call(0, screenDC)

	dstW, dstH := scaleSnapshotSize(w, h, maxW)
	memDC, _, _ := procCreateCompatibleDC.Call(screenDC)
	if memDC == 0 {
		return 0, 0, 0
	}
	defer procDeleteDC.Call(memDC)

	bmp, _, _ = procCreateCompatibleBitmap.Call(screenDC, uintptr(dstW), uintptr(dstH))
	if bmp == 0 {
		return 0, 0, 0
	}
	old, _, _ := procSelectObject.Call(memDC, bmp)
	defer procSelectObject.Call(memDC, old)

	if dstW == w && dstH == h {
		procBitBlt.Call(
			memDC, 0, 0, uintptr(dstW), uintptr(dstH),
			screenDC, uintptr(x), uintptr(y),
			srcCopy,
		)
	} else {
		dockProcSetStretchBltMode.Call(memDC, dockColorOnColorMode)
		dockProcStretchBlt.Call(
			memDC, 0, 0, uintptr(dstW), uintptr(dstH),
			screenDC, uintptr(x), uintptr(y), uintptr(w), uintptr(h),
			srcCopy,
		)
	}
	return bmp, dstW, dstH
}

// blitBitmapFast 将缓存的位图快速绘制到目标 DC 的矩形区域；尺寸一致时走 1:1 BitBlt，否则走 COLORONCOLOR StretchBlt。
func blitBitmapFast(dstDC uintptr, dst windowRect, bmp uintptr, bw, bh int32) {
	if dstDC == 0 || bmp == 0 || bw <= 0 || bh <= 0 {
		return
	}
	dw := dst.right - dst.left
	dh := dst.bottom - dst.top
	if dw <= 0 || dh <= 0 {
		return
	}
	memDC, _, _ := procCreateCompatibleDC.Call(dstDC)
	if memDC == 0 {
		return
	}
	defer procDeleteDC.Call(memDC)

	old, _, _ := procSelectObject.Call(memDC, bmp)
	defer procSelectObject.Call(memDC, old)

	if dw == bw && dh == bh {
		procBitBlt.Call(
			dstDC, uintptr(dst.left), uintptr(dst.top), uintptr(dw), uintptr(dh),
			memDC, 0, 0,
			srcCopy,
		)
		return
	}
	dockProcSetStretchBltMode.Call(dstDC, dockColorOnColorMode)
	dockProcStretchBlt.Call(
		dstDC, uintptr(dst.left), uintptr(dst.top), uintptr(dw), uintptr(dh),
		memDC, 0, 0, uintptr(bw), uintptr(bh),
		srcCopy,
	)
}

// deleteBitmap 安全释放 GDI 位图句柄。
func deleteBitmap(bmp uintptr) {
	if bmp != 0 {
		procDeleteObject.Call(bmp)
	}
}
