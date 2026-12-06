//go:build windows

package win

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/jpeg"
	"runtime"
	"sync"
	"time"
	"unsafe"
)

const (
	snapPwRenderFullContent = 2
	snapMaxWidth            = 480
	snapJPEGQuality         = 72
)

var (
	snapProcPrintWindow      = user32dll.NewProc("PrintWindow")
	snapProcGetWindowDC      = user32dll.NewProc("GetWindowDC")
	snapProcCreateDIBSection = gdi32.NewProc("CreateDIBSection")
)

type snapBitmapInfoHeader struct {
	size          uint32
	width         int32
	height        int32
	planes        uint16
	bitCount      uint16
	compression   uint32
	sizeImage     uint32
	xPelsPerMeter int32
	yPelsPerMeter int32
	clrUsed       uint32
	clrImportant  uint32
}

type snapBitmapInfo struct {
	header snapBitmapInfoHeader
	colors [3]uint32
}

// encodeBGRADownscaleToJPEGDataURL 将自上而下的 BGRA 像素缓冲按 maxW 等比缩小并编码为 JPEG Data URL。
func encodeBGRADownscaleToJPEGDataURL(bgra []byte, srcW, srcH, maxW int) string {
	if srcW <= 0 || srcH <= 0 || len(bgra) < srcW*srcH*4 {
		return ""
	}
	dw, dh := scaleSnapshotSize(int32(srcW), int32(srcH), int32(maxW))
	dstW, dstH := int(dw), int(dh)
	if dstW <= 0 || dstH <= 0 {
		return ""
	}
	img := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	pix := img.Pix
	for y := 0; y < dstH; y++ {
		sy := y * srcH / dstH
		srcRow := sy * srcW * 4
		dstRow := y * dstW * 4
		for x := 0; x < dstW; x++ {
			sx := x * srcW / dstW
			si := srcRow + sx*4
			di := dstRow + x*4
			pix[di] = bgra[si+2]   // R
			pix[di+1] = bgra[si+1] // G
			pix[di+2] = bgra[si]   // B
			pix[di+3] = 255        // A
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: snapJPEGQuality}); err != nil {
		return ""
	}
	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

func isBGRABufferAllZero(bgra []byte) bool {
	n := len(bgra) / 4
	if n == 0 {
		return true
	}
	step := n / 64
	if step < 1 {
		step = 1
	}
	for i := 0; i < n; i += step {
		p := i * 4
		if bgra[p] != 0 || bgra[p+1] != 0 || bgra[p+2] != 0 {
			return false
		}
	}
	return true
}

// captureWindowJPEGDataURL 单次抓取窗口当前画面（优先 PrintWindow，黑屏时回退桌面 BitBlt），
// 返回轻量 480px 宽 JPEG Data URL，供拖拽缩放期间实时跟随拉伸。
func captureWindowJPEGDataURL(hwnd uintptr, screenRc windowRect, maxW int32) string {
	if hwnd == 0 || !frameAlive(hwnd) {
		return ""
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if g, ok := enterPhysicalPixels(); ok {
		defer g.restore()
	}

	var wr windowRect
	if ok := func() bool {
		r, okG := getWindowRect(hwnd)
		if okG {
			wr = r
			return true
		}
		return false
	}(); !ok {
		wr = screenRc
	}
	w := int(wr.right - wr.left)
	h := int(wr.bottom - wr.top)
	if w <= 20 || h <= 20 || w > 8192 || h > 8192 {
		return ""
	}

	hdc, _, _ := snapProcGetWindowDC.Call(hwnd)
	if hdc == 0 {
		return ""
	}
	defer dockProcReleaseDC.Call(hwnd, hdc)

	memDC, _, _ := procCreateCompatibleDC.Call(hdc)
	if memDC == 0 {
		return ""
	}
	defer procDeleteDC.Call(memDC)

	var bi snapBitmapInfo
	bi.header.size = uint32(unsafe.Sizeof(bi.header))
	bi.header.width = int32(w)
	bi.header.height = -int32(h) // 自上而下
	bi.header.planes = 1
	bi.header.bitCount = 32

	var bits unsafe.Pointer
	dib, _, _ := snapProcCreateDIBSection.Call(hdc, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if dib == 0 || bits == nil {
		return ""
	}
	defer procDeleteObject.Call(dib)

	old, _, _ := procSelectObject.Call(memDC, dib)
	defer procSelectObject.Call(memDC, old)

	ret, _, _ := snapProcPrintWindow.Call(hwnd, memDC, snapPwRenderFullContent)
	raw := unsafe.Slice((*byte)(bits), w*h*4)
	if ret == 0 || isBGRABufferAllZero(raw) {
		screenDC, _, _ := dockProcGetDC.Call(0)
		if screenDC == 0 {
			return ""
		}
		procBitBlt.Call(
			memDC, 0, 0, uintptr(w), uintptr(h),
			screenDC, uintptr(wr.left), uintptr(wr.top),
			srcCopy,
		)
		dockProcReleaseDC.Call(0, screenDC)
	}

	copied := make([]byte, len(raw))
	copy(copied, raw)
	return encodeBGRADownscaleToJPEGDataURL(copied, w, h, int(maxW))
}

// captureVisibleSlotSnapshots 并发抓取当前所有可见槽位的单帧冻结缩略图（总超时 150ms），
// 返回 JSON 字符串：{"<pid>":"data:image/jpeg;base64,..."}。
func (rt *dockHostRuntime) captureVisibleSlotSnapshots() string {
	rt.mu.Lock()
	type item struct {
		pid  uint32
		hwnd uintptr
		rc   windowRect
	}
	items := make([]item, 0, len(rt.slots))
	for _, sl := range rt.slots {
		if sl.visible && sl.hwnd != 0 && sl.pid != 0 && frameAlive(sl.hwnd) {
			items = append(items, item{pid: sl.pid, hwnd: sl.hwnd, rc: sl.screenRc})
		}
	}
	rt.mu.Unlock()
	if len(items) == 0 {
		return "{}"
	}

	out := make(map[string]string, len(items))
	var outMu sync.Mutex
	var wg sync.WaitGroup
	done := make(chan struct{})
	for _, it := range items {
		wg.Add(1)
		go func(it item) {
			defer wg.Done()
			url := captureWindowJPEGDataURL(it.hwnd, it.rc, snapMaxWidth)
			if url != "" {
				outMu.Lock()
				out[formatUint32(it.pid)] = url
				outMu.Unlock()
			}
		}(it)
	}
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(150 * time.Millisecond):
	}
	outMu.Lock()
	b, err := json.Marshal(out)
	outMu.Unlock()
	if err != nil {
		return "{}"
	}
	return string(b)
}
