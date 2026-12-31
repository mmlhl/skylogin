//go:build windows

package win

import (
	"runtime"
	"time"
	"unsafe"
)

const (
	dockDwmwaForceIconicRep          = 7
	dockDwmwaHasIconicBitmap         = 10
	dockWmDwmSendIconicThumbnail     = 0x0323
	dockWmDwmSendIconicLivePreview   = 0x0326
	dockStretchHalftone              = 4
	dockPreviewBgColorBGR            = 0x00121010 // #101012
	dockPreviewHeaderColorBGR        = 0x00181414 // #141418
	dockPreviewTitlebarPx            = 34
	dockPreviewInvalidateIntervalSec = 2
)

var (
	dockProcDwmSetIconicThumb    = dwm32.NewProc("DwmSetIconicThumbnail")
	dockProcDwmSetIconicLivePrev = dwm32.NewProc("DwmSetIconicLivePreviewBitmap")
	dockProcDwmInvalidateIconic  = dwm32.NewProc("DwmInvalidateIconicBitmaps")
)

type dockPreviewCache struct {
	w, h int
	bgra []byte
}

// enableTaskbarPreview 为容器窗口启用 DWM 自定义缩略图与实时预览，
// 使任务栏悬停预览与 Alt+Tab 能合成显示容器内的实时游戏画面，而非空白 HTML 底色。
func (rt *dockHostRuntime) enableTaskbarPreview() {
	rt.mu.Lock()
	hwnd := rt.hwnd
	rt.mu.Unlock()
	if hwnd == 0 {
		return
	}
	on := uint32(1)
	procDwmSetWindowAttribute.Call(hwnd, dockDwmwaForceIconicRep, uintptr(unsafe.Pointer(&on)), unsafe.Sizeof(on))
	procDwmSetWindowAttribute.Call(hwnd, dockDwmwaHasIconicBitmap, uintptr(unsafe.Pointer(&on)), unsafe.Sizeof(on))
	dockProcDwmInvalidateIconic.Call(hwnd)
}

// invalidateTaskbarPreview 通知 DWM 缩略图已过期；仅在用户实际打开任务栏预览或 Alt+Tab 时 DWM 才会回调重绘，平时零开销。
func (rt *dockHostRuntime) invalidateTaskbarPreview() {
	rt.mu.Lock()
	hwnd := rt.hwnd
	rt.mu.Unlock()
	if hwnd != 0 {
		dockProcDwmInvalidateIconic.Call(hwnd)
	}
}

// cacheTaskbarPreviewBeforeMinimize 在最小化前抓一帧清晰画面缓存，确保最小化后悬停任务栏仍可见游戏内容。
func (rt *dockHostRuntime) cacheTaskbarPreviewBeforeMinimize() {
	rt.mu.Lock()
	hwnd := rt.hwnd
	if hwnd == 0 || rt.minimized {
		rt.mu.Unlock()
		return
	}
	slots := append([]dockAttachedSlot(nil), rt.slots...)
	rt.mu.Unlock()

	if bgra, w, h, ok := dockCompositePreviewBGRA(hwnd, slots, 360, 220, false); ok {
		rt.mu.Lock()
		rt.previewCache = &dockPreviewCache{w: w, h: h, bgra: bgra}
		rt.mu.Unlock()
		dockProcDwmInvalidateIconic.Call(hwnd)
	}
}

// handleSendIconicThumbnail 异步响应 WM_DWMSENDICONICTHUMBNAIL，生成贴合任务栏预览框比例的 32 位位图。
func (rt *dockHostRuntime) handleSendIconicThumbnail(maxW, maxH int) {
	if maxW <= 0 || maxH <= 0 {
		return
	}
	if !rt.thumbRenderBusy.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer rt.thumbRenderBusy.Store(false)
		rt.renderAndSubmitPreview(maxW, maxH, false)
	}()
}

// handleSendIconicLivePreview 异步响应 WM_DWMSENDICONICLIVEPREVIEWBITMAP（Aero Peek 全尺寸预览）。
func (rt *dockHostRuntime) handleSendIconicLivePreview() {
	if !rt.livePrevBusy.CompareAndSwap(false, true) {
		return
	}
	rt.lastLivePrevAt.Store(time.Now().UnixMilli())
	go func() {
		defer rt.livePrevBusy.Store(false)
		rt.renderAndSubmitPreview(0, 0, true)
	}()
}

func (rt *dockHostRuntime) renderAndSubmitPreview(maxW, maxH int, livePreview bool) {
	rt.mu.Lock()
	hwnd := rt.hwnd
	minimized := rt.minimized
	slots := append([]dockAttachedSlot(nil), rt.slots...)
	cached := rt.previewCache
	rt.mu.Unlock()
	if hwnd == 0 || !frameAlive(hwnd) {
		return
	}

	var bgra []byte
	var dstW, dstH int
	var ok bool

	if minimized {
		if cached != nil && len(cached.bgra) == cached.w*cached.h*4 {
			if livePreview {
				dstW, dstH = cached.w, cached.h
				bgra = cached.bgra
			} else {
				dstW, dstH = dockFitAspect(cached.w, cached.h, maxW, maxH)
				bgra = dockScaleBGRA(cached.bgra, cached.w, cached.h, dstW, dstH)
			}
			ok = len(bgra) == dstW*dstH*4
		}
	} else {
		bgra, dstW, dstH, ok = dockCompositePreviewBGRA(hwnd, slots, maxW, maxH, livePreview)
		if ok && !livePreview {
			cp := make([]byte, len(bgra))
			copy(cp, bgra)
			rt.mu.Lock()
			rt.previewCache = &dockPreviewCache{w: dstW, h: dstH, bgra: cp}
			rt.mu.Unlock()
		}
	}
	if !ok || dstW <= 0 || dstH <= 0 {
		return
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if px, switched := enterPhysicalPixels(); switched {
		defer px.restore()
	}

	hbmp, cleanup := dockCreateDIBFromBGRA(bgra, dstW, dstH)
	if hbmp == 0 {
		return
	}
	defer cleanup()

	if livePreview {
		dockProcDwmSetIconicLivePrev.Call(hwnd, hbmp, 0, 0)
	} else {
		dockProcDwmSetIconicThumb.Call(hwnd, hbmp, 0)
	}
}

// dockFitAspect 在不超出 (maxW, maxH) 的前提下按原始宽高比等比缩放，至少返回 1×1。
func dockFitAspect(srcW, srcH, maxW, maxH int) (int, int) {
	if srcW <= 0 || srcH <= 0 || maxW <= 0 || maxH <= 0 {
		return 0, 0
	}
	w, h := srcW, srcH
	if w > maxW {
		h = h * maxW / w
		w = maxW
	}
	if h > maxH {
		w = w * maxH / h
		h = maxH
	}
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	return w, h
}

// dockCompositePreviewBGRA 纯离屏合成容器 UI 与所有可见游戏窗口的实时画面：
// 绝不使用桌面 GetDC(0) 抓屏，避免 Aero Peek 悬停时录到自身预览产生无限套娃与桌面透底；
// 先用 PrintWindow(containerHwnd) 抓取完整容器边框/顶栏/各槽位标题栏与文字，
// 再按各槽位视口坐标用 PrintWindow(sl.hwnd) 叠加每个游戏的实时画面。
func dockCompositePreviewBGRA(containerHwnd uintptr, slots []dockAttachedSlot, maxW, maxH int, livePreview bool) ([]byte, int, int, bool) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if px, switched := enterPhysicalPixels(); switched {
		defer px.restore()
	}

	container, ok := dockClientRect(containerHwnd)
	if !ok {
		return nil, 0, 0, false
	}
	winW := int(container.right - container.left)
	winH := int(container.bottom - container.top)
	if winW <= 20 || winH <= 20 || winW > 8192 || winH > 8192 {
		return nil, 0, 0, false
	}

	var dstW, dstH int
	if livePreview || maxW <= 0 || maxH <= 0 {
		// Aero Peek 要求与窗口客户区 1:1 对齐，否则 DWM 会缩到左上角。
		dstW, dstH = winW, winH
	} else {
		dstW, dstH = dockFitAspect(winW, winH, maxW, maxH)
	}
	if dstW <= 0 || dstH <= 0 {
		return nil, 0, 0, false
	}

	screenDC, _, _ := dockProcGetDC.Call(0)
	if screenDC == 0 {
		return nil, 0, 0, false
	}
	defer dockProcReleaseDC.Call(0, screenDC)

	dstDC, _, _ := procCreateCompatibleDC.Call(screenDC)
	if dstDC == 0 {
		return nil, 0, 0, false
	}
	defer procDeleteDC.Call(dstDC)

	var bi snapBitmapInfo
	bi.header.size = uint32(unsafe.Sizeof(bi.header))
	bi.header.width = int32(dstW)
	bi.header.height = -int32(dstH)
	bi.header.planes = 1
	bi.header.bitCount = 32

	var bits unsafe.Pointer
	dib, _, _ := snapProcCreateDIBSection.Call(screenDC, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if dib == 0 || bits == nil {
		return nil, 0, 0, false
	}
	defer procDeleteObject.Call(dib)

	old, _, _ := procSelectObject.Call(dstDC, dib)
	defer procSelectObject.Call(dstDC, old)

	dockProcSetStretchBltMode.Call(dstDC, dockStretchHalftone)
	dockProcSetBrushOrgEx.Call(dstDC, 0, 0, 0)

	// 1. 先绘制底色兜底，并用 PrintWindow 离屏抓取容器自身的完整 WebView2 壳层（顶栏、边框、槽位标题与文字）。
	dockFillSolidDC(dstDC, dstW, dstH, dockPreviewBgColorBGR)
	if !dockBlitWindowIntoDC(containerHwnd, dstDC, 0, 0, dstW, dstH) {
		barH := dockPreviewTitlebarPx * dstH / winH
		if barH < 4 {
			barH = 4
		}
		dockFillSolidRectDC(dstDC, 0, 0, dstW, barH, dockPreviewHeaderColorBGR)
	}

	// 2. 将每个可见游戏窗口的离屏渲染画面精确贴入对应槽位视口（不覆盖槽位标题栏与外框）。
	for _, sl := range slots {
		if !sl.visible || sl.hwnd == 0 || !frameAlive(sl.hwnd) {
			continue
		}
		if iconic, _, _ := procIsIconic.Call(sl.hwnd); iconic != 0 {
			continue
		}
		dx := int(sl.localRc.left) * dstW / winW
		dy := int(sl.localRc.top) * dstH / winH
		dw := int(sl.localRc.right-sl.localRc.left) * dstW / winW
		dh := int(sl.localRc.bottom-sl.localRc.top) * dstH / winH
		if dw < 4 || dh < 4 {
			continue
		}
		dockBlitWindowIntoDC(sl.hwnd, dstDC, dx, dy, dw, dh)
	}

	raw := unsafe.Slice((*byte)(bits), dstW*dstH*4)
	out := make([]byte, len(raw))
	copy(out, raw)
	// DWM 要求 32 位位图 alpha=255，否则 GDI 默认写 0 会导致预览全透明。
	for i := 3; i < len(out); i += 4 {
		out[i] = 255
	}
	return out, dstW, dstH, true
}

func dockBlitWindowIntoDC(hwnd, dstDC uintptr, dx, dy, dw, dh int) bool {
	wr, ok := getWindowRect(hwnd)
	if !ok {
		return false
	}
	sw := int(wr.right - wr.left)
	sh := int(wr.bottom - wr.top)
	if sw <= 20 || sh <= 20 || sw > 8192 || sh > 8192 {
		return false
	}
	hdc, _, _ := snapProcGetWindowDC.Call(hwnd)
	if hdc == 0 {
		return false
	}
	defer dockProcReleaseDC.Call(hwnd, hdc)

	srcDC, _, _ := procCreateCompatibleDC.Call(hdc)
	if srcDC == 0 {
		return false
	}
	defer procDeleteDC.Call(srcDC)

	var bi snapBitmapInfo
	bi.header.size = uint32(unsafe.Sizeof(bi.header))
	bi.header.width = int32(sw)
	bi.header.height = -int32(sh)
	bi.header.planes = 1
	bi.header.bitCount = 32

	var bits unsafe.Pointer
	dib, _, _ := snapProcCreateDIBSection.Call(hdc, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if dib == 0 || bits == nil {
		return false
	}
	defer procDeleteObject.Call(dib)

	old, _, _ := procSelectObject.Call(srcDC, dib)
	defer procSelectObject.Call(srcDC, old)

	ret, _, _ := snapProcPrintWindow.Call(hwnd, srcDC, snapPwRenderFullContent)
	if ret == 0 {
		return false
	}
	raw := unsafe.Slice((*byte)(bits), sw*sh*4)
	if isBGRABufferAllZero(raw) {
		return false
	}
	dockProcStretchBlt.Call(
		dstDC, uintptr(dx), uintptr(dy), uintptr(dw), uintptr(dh),
		srcDC, 0, 0, uintptr(sw), uintptr(sh),
		srcCopy,
	)
	return true
}

func dockFillSolidDC(dc uintptr, w, h int, bgr uint32) {
	dockFillSolidRectDC(dc, 0, 0, w, h, bgr)
}

func dockFillSolidRectDC(dc uintptr, x, y, w, h int, bgr uint32) {
	br, _, _ := procCreateSolidBr.Call(uintptr(bgr))
	if br == 0 {
		return
	}
	defer procDeleteObject.Call(br)
	rc := windowRect{left: int32(x), top: int32(y), right: int32(x + w), bottom: int32(y + h)}
	procFillRect.Call(dc, uintptr(unsafe.Pointer(&rc)), br)
}

func dockCreateDIBFromBGRA(bgra []byte, w, h int) (uintptr, func()) {
	if w <= 0 || h <= 0 || len(bgra) < w*h*4 {
		return 0, func() {}
	}
	screenDC, _, _ := dockProcGetDC.Call(0)
	if screenDC == 0 {
		return 0, func() {}
	}
	defer dockProcReleaseDC.Call(0, screenDC)

	var bi snapBitmapInfo
	bi.header.size = uint32(unsafe.Sizeof(bi.header))
	bi.header.width = int32(w)
	bi.header.height = -int32(h)
	bi.header.planes = 1
	bi.header.bitCount = 32

	var bits unsafe.Pointer
	dib, _, _ := snapProcCreateDIBSection.Call(screenDC, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if dib == 0 || bits == nil {
		return 0, func() {}
	}
	dst := unsafe.Slice((*byte)(bits), w*h*4)
	copy(dst, bgra[:w*h*4])
	return dib, func() {
		procDeleteObject.Call(dib)
	}
}

func dockScaleBGRA(src []byte, srcW, srcH, dstW, dstH int) []byte {
	if srcW <= 0 || srcH <= 0 || dstW <= 0 || dstH <= 0 || len(src) < srcW*srcH*4 {
		return nil
	}
	if srcW == dstW && srcH == dstH {
		out := make([]byte, len(src))
		copy(out, src)
		return out
	}
	out := make([]byte, dstW*dstH*4)
	for y := 0; y < dstH; y++ {
		sy := y * srcH / dstH
		sRow := sy * srcW * 4
		dRow := y * dstW * 4
		for x := 0; x < dstW; x++ {
			sx := x * srcW / dstW
			si := sRow + sx*4
			di := dRow + x*4
			out[di] = src[si]
			out[di+1] = src[si+1]
			out[di+2] = src[si+2]
			out[di+3] = 255
		}
	}
	return out
}

// startPreviewRefreshTicker 启动周期性 DWM 缩略图失效标记：
// 不悬停任务栏时 DWM 完全忽略（零截图、零 CPU），悬停任务栏时自动拉取最新实时帧；
// 若刚触发 Aero Peek 大图预览则暂缓 3 秒，避免全屏大图频繁重绘。
func (rt *dockHostRuntime) startPreviewRefreshTicker(stop <-chan struct{}) {
	go func() {
		ticker := time.NewTicker(dockPreviewInvalidateIntervalSec * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if last := rt.lastLivePrevAt.Load(); last > 0 && time.Now().UnixMilli()-last < 3000 {
					continue
				}
				rt.mu.Lock()
				hwnd := rt.hwnd
				skip := hwnd == 0 || rt.minimized || rt.dragBusy || rt.coverMode || len(rt.slots) == 0
				rt.mu.Unlock()
				if !skip {
					dockProcDwmInvalidateIconic.Call(hwnd)
				}
			}
		}
	}()
}
