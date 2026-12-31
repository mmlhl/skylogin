//go:build windows

package win

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"github.com/jchv/go-webview2/pkg/edge"
)

// 登录子窗（--weblogin / --channellogin 非静默可见模式）的纯 GDI 无边框深色自绘标题栏。
// 采用 WS_POPUP + WS_THICKFRAME 父窗自绘顶栏与 1px 外框，并在客户区 (1, th) 下方
// 挂载子宿主窗托管 edge.Chromium，避免系统默认标题栏在浅色系统主题下拖动/失活反白。
// 严禁对任何 WebView2 相关窗口发送 WM_SETICON（图标由内嵌 rsrc.syso 提供）。

var (
	loginProcGetModuleHandleW   = kernel32dll.NewProc("GetModuleHandleW")
	loginProcRegisterClassExW   = user32dll.NewProc("RegisterClassExW")
	loginProcCreateWindowExW    = user32dll.NewProc("CreateWindowExW")
	loginProcDestroyWindow      = user32dll.NewProc("DestroyWindow")
	loginProcPostQuitMessage    = user32dll.NewProc("PostQuitMessage")
	loginProcGetMessageW        = user32dll.NewProc("GetMessageW")
	loginProcTranslateMessage   = user32dll.NewProc("TranslateMessage")
	loginProcDispatchMessageW   = user32dll.NewProc("DispatchMessageW")
	loginProcUpdateWindow       = user32dll.NewProc("UpdateWindow")

	loginFrameClsOnce sync.Once
	loginHostClsOnce  sync.Once
	loginWinMu        sync.RWMutex
	loginWinMap       = map[uintptr]*loginWinState{}
)

const (
	wmLoginMove        = 0x0003
	wmLoginActivate    = 0x0006
	wmLoginMoving      = 0x0216
	wmLoginDispatch    = 0x8001
	wsChildLogin       = 0x40000000
	htLoginClient      = 1
	colorWinFrameBrush = 5
	dtLoginNoPrefix    = 0x0800
	loginBtnNone       = 0
	loginBtnMin        = 1
	loginBtnClose      = 2

	loginTitleBarDesignPx = 36
	loginButtonDesignPx   = 46
	loginResizeBorderPx   = 6
)

type loginWinMsg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
}

type loginRPCMessage struct {
	ID     int               `json:"id"`
	Method string            `json:"method"`
	Params []json.RawMessage `json:"params"`
}

type loginWinState struct {
	hwnd       uintptr
	webHost    uintptr
	chromium   *edge.Chromium
	mu         sync.Mutex
	queue      []func()
	closed     atomic.Bool
	titleMu    sync.Mutex
	title      string
	hoverBtn   int
	mouseTrack bool
}

const loginBindPayloadJS = `(function() {
  var name = "__skyloginPayload";
  var RPC = window._rpc = (window._rpc || { nextSeq: 1 });
  window[name] = function() {
    var seq = RPC.nextSeq++;
    var promise = new Promise(function(resolve, reject) {
      RPC[seq] = { resolve: resolve, reject: reject };
    });
    window.external.invoke(JSON.stringify({
      id: seq,
      method: name,
      params: Array.prototype.slice.call(arguments),
    }));
    return promise;
  };
})();`

func (s *loginWinState) dispatch(fn func()) {
	if s == nil || s.closed.Load() || s.hwnd == 0 {
		return
	}
	s.mu.Lock()
	s.queue = append(s.queue, fn)
	s.mu.Unlock()
	_, _, _ = procPostMessageW.Call(s.hwnd, wmLoginDispatch, 0, 0)
}

func (s *loginWinState) drainQueue() {
	for {
		s.mu.Lock()
		if len(s.queue) == 0 {
			s.mu.Unlock()
			return
		}
		fn := s.queue[0]
		s.queue = s.queue[1:]
		s.mu.Unlock()
		fn()
	}
}

func registerLoginState(hwnd uintptr, st *loginWinState) {
	loginWinMu.Lock()
	loginWinMap[hwnd] = st
	loginWinMu.Unlock()
}

func unregisterLoginState(hwnd uintptr) {
	loginWinMu.Lock()
	delete(loginWinMap, hwnd)
	loginWinMu.Unlock()
}

func lookupLoginState(hwnd uintptr) *loginWinState {
	loginWinMu.RLock()
	st := loginWinMap[hwnd]
	loginWinMu.RUnlock()
	return st
}

// mergeAdditionalBrowserArgs 在保留原有 WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS 的基础上，
// 安全追加缺失的浏览器启动参数（如 --disable-blink-features=AutomationControlled），避免重复拼接。
func mergeAdditionalBrowserArgs(existing string, extra ...string) string {
	cur := strings.TrimSpace(existing)
	for _, rawArg := range extra {
		arg := strings.TrimSpace(rawArg)
		if arg == "" {
			continue
		}
		if strings.HasPrefix(arg, "--disable-blink-features=") {
			feat := strings.TrimPrefix(arg, "--disable-blink-features=")
			merged, handled := mergeDisableBlinkFeature(cur, feat)
			if handled {
				cur = merged
				continue
			}
		}
		if hasBrowserArgToken(cur, arg) {
			continue
		}
		if cur == "" {
			cur = arg
		} else {
			cur += " " + arg
		}
	}
	return cur
}

func hasBrowserArgToken(args, target string) bool {
	for _, tok := range strings.Fields(args) {
		if tok == target {
			return true
		}
	}
	return false
}

func mergeDisableBlinkFeature(args, feature string) (string, bool) {
	if feature == "" {
		return args, true
	}
	const prefix = "--disable-blink-features="
	idx := strings.Index(args, prefix)
	if idx < 0 {
		return args, false
	}
	// 仅当 prefix 位于参数开头或空白之后时才视为独立开关，避免误改其他参数的值。
	if idx > 0 && args[idx-1] != ' ' && args[idx-1] != '\t' {
		return args, false
	}
	end := idx + len(prefix)
	for end < len(args) && args[end] != ' ' && args[end] != '\t' {
		end++
	}
	val := args[idx+len(prefix) : end]
	for _, item := range strings.Split(val, ",") {
		if strings.TrimSpace(item) == feature {
			return args, true
		}
	}
	if val == "" {
		return args[:idx+len(prefix)] + feature + args[end:], true
	}
	return args[:end] + "," + feature + args[end:], true
}

func loginWindowDPI(hwnd uintptr) int32 {
	if hwnd != 0 {
		if d, _, _ := procGetDpiForWin.Call(hwnd); d >= 96 {
			return int32(d)
		}
	}
	return 96
}

func loginScalePx(px, dpi int32) int32 {
	if dpi < 96 {
		dpi = 96
	}
	v := (px*dpi + 48) / 96
	if v < 1 {
		return 1
	}
	return v
}

func loginTitleBarHeightForDPI(dpi int32) int32 {
	return loginScalePx(loginTitleBarDesignPx, dpi)
}

func loginButtonWidthForDPI(dpi int32) int32 {
	return loginScalePx(loginButtonDesignPx, dpi)
}

func loginTitleBarHeight(hwnd uintptr) int32 {
	return loginTitleBarHeightForDPI(loginWindowDPI(hwnd))
}

func loginButtonWidth(hwnd uintptr) int32 {
	return loginButtonWidthForDPI(loginWindowDPI(hwnd))
}

// loginHitButtonRect 判断客户区坐标 (x, y) 是否命中自绘最小化或关闭按钮。
func loginHitButtonRect(clientW, th, bw, x, y int32) int {
	if clientW <= 0 || th <= 0 || bw <= 0 || y < 0 || y >= th {
		return loginBtnNone
	}
	if x >= clientW-bw && x < clientW {
		return loginBtnClose
	}
	if x >= clientW-2*bw && x < clientW-bw {
		return loginBtnMin
	}
	return loginBtnNone
}

// loginNcHitTestRect 根据客户区坐标判定 WM_NCHITTEST 命中区（6px 缩放边缘、顶栏拖动与按钮热区）。
func loginNcHitTestRect(ptX, ptY, clientW, clientH, th, bw, borderPx int32, zoomed bool) uintptr {
	if !zoomed && borderPx > 0 {
		left, right := ptX < borderPx, ptX >= clientW-borderPx
		top, bottom := ptY < borderPx, ptY >= clientH-borderPx
		switch {
		case top && left:
			return htTopLeft
		case top && right:
			return htTopRight
		case bottom && left:
			return htBottomLeft
		case bottom && right:
			return htBottomRight
		case left:
			return htLeft
		case right:
			return htRight
		case top:
			return htTop
		case bottom:
			return htBottom
		}
	}
	if ptY >= 0 && ptY < th {
		if loginHitButtonRect(clientW, th, bw, ptX, ptY) != loginBtnNone {
			return htLoginClient
		}
		return htCaption
	}
	return htLoginClient
}

// loginWebHostRect 计算子宿主窗在自绘父窗客户区内的物理矩形（留出 1px 边框与顶栏）。
func loginWebHostRect(clientW, clientH, th int32) (x, y, w, h int32) {
	w = clientW - 2
	h = clientH - th - 1
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	return 1, th, w, h
}

func loginHitButton(hwnd uintptr, x, y int32) int {
	var cr windowRect
	if ret, _, _ := procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&cr))); ret == 0 {
		return loginBtnNone
	}
	return loginHitButtonRect(cr.right, loginTitleBarHeight(hwnd), loginButtonWidth(hwnd), x, y)
}

func loginNcHitTest(hwnd, lParam uintptr) uintptr {
	pt := point{X: int32(int16(lParam & 0xFFFF)), Y: int32(int16((lParam >> 16) & 0xFFFF))}
	_, _, _ = procScreenToClient.Call(hwnd, uintptr(unsafe.Pointer(&pt)))
	var cr windowRect
	if ret, _, _ := procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&cr))); ret == 0 {
		return htLoginClient
	}
	dpi := loginWindowDPI(hwnd)
	z, _, _ := procIsZoomed.Call(hwnd)
	return loginNcHitTestRect(
		pt.X, pt.Y,
		cr.right, cr.bottom,
		loginTitleBarHeightForDPI(dpi),
		loginButtonWidthForDPI(dpi),
		loginScalePx(loginResizeBorderPx, dpi),
		z != 0,
	)
}

func registerLoginHostClass() (*uint16, uintptr) {
	className, _ := syscall.UTF16PtrFromString("SkyLoginWebHost")
	hInst, _, _ := loginProcGetModuleHandleW.Call(0)
	loginHostClsOnce.Do(func() {
		cursor, _, _ := procLoadCursor.Call(0, idcArrow)
		bgBrush, _, _ := procCreateSolidBr.Call(0x00121010) // #101012
		wc := wndClassEx{
			CbSize:        uint32(unsafe.Sizeof(wndClassEx{})),
			LpfnWndProc:   syscall.NewCallback(loginHostWndProc),
			HInstance:     hInst,
			HCursor:       cursor,
			HbrBackground: bgBrush,
			LpszClassName: className,
		}
		_, _, _ = loginProcRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	})
	return className, hInst
}

func loginHostWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	r, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return r
}

func createLoginWebHost(parent uintptr) uintptr {
	cls, hInst := registerLoginHostClass()
	var cr windowRect
	_, _, _ = procGetClientRect.Call(parent, uintptr(unsafe.Pointer(&cr)))
	th := loginTitleBarHeight(parent)
	x, y, w, h := loginWebHostRect(cr.right, cr.bottom, th)
	child, _, _ := loginProcCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(cls)),
		0,
		wsChildLogin|wsVisible|wsClipChildren,
		uintptr(x), uintptr(y), uintptr(w), uintptr(h),
		parent, 0, hInst, 0,
	)
	return child
}

func layoutLoginWebHost(st *loginWinState) {
	if st == nil || st.hwnd == 0 || st.webHost == 0 {
		return
	}
	var cr windowRect
	if ret, _, _ := procGetClientRect.Call(st.hwnd, uintptr(unsafe.Pointer(&cr))); ret == 0 {
		return
	}
	th := loginTitleBarHeight(st.hwnd)
	x, y, w, h := loginWebHostRect(cr.right, cr.bottom, th)
	_, _, _ = procMoveWindow.Call(st.webHost, uintptr(x), uintptr(y), uintptr(w), uintptr(h), 1)
	if st.chromium != nil {
		st.chromium.Resize()
	}
}

func paintLoginFrame(st *loginWinState) {
	if st == nil || st.hwnd == 0 {
		return
	}
	var ps paintStruct
	hdc, _, _ := procBeginPaint.Call(st.hwnd, uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	defer procEndPaint.Call(st.hwnd, uintptr(unsafe.Pointer(&ps)))

	var cr windowRect
	_, _, _ = procGetClientRect.Call(st.hwnd, uintptr(unsafe.Pointer(&cr)))
	dpi := loginWindowDPI(st.hwnd)
	th := loginTitleBarHeightForDPI(dpi)
	bw := loginButtonWidthForDPI(dpi)

	// 深色底（#0b0b0d）、1px 外框描边与分隔线
	bgBr, _, _ := procCreateSolidBr.Call(0x000D0B0B) // #0b0b0d
	borderBr, _, _ := procCreateSolidBr.Call(0x002C2626)
	lineBr, _, _ := procCreateSolidBr.Call(0x00221F1F)
	hoverBr, _, _ := procCreateSolidBr.Call(0x00221F1F)
	closeHotBr, _, _ := procCreateSolidBr.Call(0x002B39C0) // #c0392b
	defer procDeleteObject.Call(bgBr)
	defer procDeleteObject.Call(borderBr)
	defer procDeleteObject.Call(lineBr)
	defer procDeleteObject.Call(hoverBr)
	defer procDeleteObject.Call(closeHotBr)

	_, _, _ = procFillRect.Call(hdc, uintptr(unsafe.Pointer(&cr)), bgBr)
	_, _, _ = procFrameRect.Call(hdc, uintptr(unsafe.Pointer(&cr)), borderBr)

	sepRect := windowRect{left: 1, top: th - 1, right: cr.right - 1, bottom: th}
	_, _, _ = procFillRect.Call(hdc, uintptr(unsafe.Pointer(&sepRect)), lineBr)

	// 标题文字（柔和灰白，与主界面 TitleBar 保持统一视觉）
	st.titleMu.Lock()
	title := st.title
	st.titleMu.Unlock()
	if title != "" {
		fontH := -loginScalePx(13, dpi)
		face, _ := syscall.UTF16PtrFromString("Segoe UI")
		hFont, _, _ := procCreateFontW.Call(
			uintptr(fontH), 0, 0, 0, 400, 0, 0, 0,
			1, 0, 0, 5, 0, uintptr(unsafe.Pointer(face)),
		)
		oldFont, _, _ := procSelectObject.Call(hdc, hFont)
		_, _, _ = procSetBkMode.Call(hdc, bkTransparent)
		_, _, _ = procSetTextColor.Call(hdc, 0x009CA2A5) // #a5a29c
		tr := windowRect{
			left:   loginScalePx(12, dpi),
			top:    0,
			right:  cr.right - 2*bw - loginScalePx(8, dpi),
			bottom: th - 1,
		}
		if tr.right > tr.left {
			u16 := syscall.StringToUTF16(title)
			_, _, _ = procDrawTextW.Call(
				hdc,
				uintptr(unsafe.Pointer(&u16[0])),
				uintptr(len(u16)-1),
				uintptr(unsafe.Pointer(&tr)),
				dtSingleLine|dtVCenter|dtEndEllipsis|dtLoginNoPrefix,
			)
		}
		_, _, _ = procSelectObject.Call(hdc, oldFont)
		_, _, _ = procDeleteObject.Call(hFont)
	}

	// 最小化按钮（-）
	minRect := windowRect{left: cr.right - 2*bw, top: 1, right: cr.right - bw, bottom: th - 1}
	if st.hoverBtn == loginBtnMin {
		_, _, _ = procFillRect.Call(hdc, uintptr(unsafe.Pointer(&minRect)), hoverBr)
	}
	minColor := uintptr(0x009CA2A5)
	if st.hoverBtn == loginBtnMin {
		minColor = 0x00EFF2F4
	}
	minPen, _, _ := procCreatePen.Call(0, uintptr(loginScalePx(1, dpi)), minColor)
	oldPen, _, _ := procSelectObject.Call(hdc, minPen)
	mcx := (minRect.left + minRect.right) / 2
	mcy := (minRect.top + minRect.bottom) / 2
	half := loginScalePx(5, dpi)
	_, _, _ = procMoveToEx.Call(hdc, uintptr(mcx-half), uintptr(mcy), 0)
	_, _, _ = procLineTo.Call(hdc, uintptr(mcx+half+1), uintptr(mcy))
	_, _, _ = procSelectObject.Call(hdc, oldPen)
	_, _, _ = procDeleteObject.Call(minPen)

	// 关闭按钮（×）
	closeRect := windowRect{left: cr.right - bw, top: 1, right: cr.right - 1, bottom: th - 1}
	if st.hoverBtn == loginBtnClose {
		_, _, _ = procFillRect.Call(hdc, uintptr(unsafe.Pointer(&closeRect)), closeHotBr)
	}
	closeColor := uintptr(0x009CA2A5)
	if st.hoverBtn == loginBtnClose {
		closeColor = 0x00FFFFFF
	}
	closePen, _, _ := procCreatePen.Call(0, uintptr(loginScalePx(1, dpi)), closeColor)
	oldPen2, _, _ := procSelectObject.Call(hdc, closePen)
	ccx := (closeRect.left + closeRect.right) / 2
	ccy := (closeRect.top + closeRect.bottom) / 2
	chalf := loginScalePx(5, dpi)
	_, _, _ = procMoveToEx.Call(hdc, uintptr(ccx-chalf), uintptr(ccy-chalf), 0)
	_, _, _ = procLineTo.Call(hdc, uintptr(ccx+chalf+1), uintptr(ccy+chalf+1))
	_, _, _ = procMoveToEx.Call(hdc, uintptr(ccx+chalf), uintptr(ccy-chalf), 0)
	_, _, _ = procLineTo.Call(hdc, uintptr(ccx-chalf-1), uintptr(ccy+chalf+1))
	_, _, _ = procSelectObject.Call(hdc, oldPen2)
	_, _, _ = procDeleteObject.Call(closePen)
}

func invalidateLoginTitleBar(hwnd uintptr) {
	var cr windowRect
	if ret, _, _ := procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&cr))); ret != 0 {
		bar := windowRect{left: 0, top: 0, right: cr.right, bottom: loginTitleBarHeight(hwnd)}
		_, _, _ = procInvalidate.Call(hwnd, uintptr(unsafe.Pointer(&bar)), 0)
	}
}

func loginFrameWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	st := lookupLoginState(hwnd)

	switch msg {
	case wmNcCalcSize:
		if wParam != 0 {
			return 0
		}
	case wmGetMinMax:
		mmi := (*minMaxInfo)(unsafe.Pointer(lParam))
		wa := primaryWorkArea()
		mmi.ptMaxPosition = point{X: wa.left, Y: wa.top}
		mmi.ptMaxSize = point{X: wa.right - wa.left, Y: wa.bottom - wa.top}
		dpi := loginWindowDPI(hwnd)
		mmi.ptMinTrackSize = point{X: loginScalePx(320, dpi), Y: loginScalePx(240, dpi)}
		return 0
	case wmNcHitTest:
		return loginNcHitTest(hwnd, lParam)
	case wmEraseBkgnd:
		return 1
	case wmPaintWin:
		paintLoginFrame(st)
		return 0
	case wmMouseMove:
		if st != nil {
			x := int32(int16(lParam & 0xFFFF))
			y := int32(int16((lParam >> 16) & 0xFFFF))
			btn := loginHitButton(hwnd, x, y)
			if !st.mouseTrack {
				st.mouseTrack = true
				tme := trackMouseEvent{
					CbSize:    uint32(unsafe.Sizeof(trackMouseEvent{})),
					DwFlags:   tmeLeave,
					HwndTrack: hwnd,
				}
				_, _, _ = procTrackMouseEvent.Call(uintptr(unsafe.Pointer(&tme)))
			}
			if btn != st.hoverBtn {
				st.hoverBtn = btn
				invalidateLoginTitleBar(hwnd)
			}
		}
		return 0
	case wmMouseLeave:
		if st != nil {
			st.mouseTrack = false
			if st.hoverBtn != loginBtnNone {
				st.hoverBtn = loginBtnNone
				invalidateLoginTitleBar(hwnd)
			}
		}
		return 0
	case wmLButtonUp:
		if st != nil {
			x := int32(int16(lParam & 0xFFFF))
			y := int32(int16((lParam >> 16) & 0xFFFF))
			switch loginHitButton(hwnd, x, y) {
			case loginBtnMin:
				_, _, _ = procShowWindow.Call(hwnd, swMinimize)
			case loginBtnClose:
				_, _, _ = procPostMessageW.Call(hwnd, wmClose, 0, 0)
			}
		}
		return 0
	case wmLoginMove, wmLoginMoving:
		if st != nil && st.chromium != nil {
			_ = st.chromium.NotifyParentWindowPositionChanged()
		}
		return 0
	case wmSizeWin:
		if wParam != sizeMinimized {
			layoutLoginWebHost(st)
		}
		return 0
	case wmLoginActivate:
		if wParam != 0 && st != nil && st.chromium != nil {
			st.chromium.Focus()
		}
		return 0
	case wmLoginDispatch:
		if st != nil {
			st.drainQueue()
		}
		return 0
	case wmClose:
		if st != nil {
			st.closed.Store(true)
			if st.chromium != nil {
				closeLoginWebViewController(st.chromium.GetController())
			}
		}
		_, _, _ = loginProcDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		if st != nil {
			st.closed.Store(true)
		}
		_, _, _ = loginProcPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return r
}

func registerLoginFrameClass() (*uint16, uintptr) {
	className, _ := syscall.UTF16PtrFromString("SkyLoginWebFrame")
	hInst, _, _ := loginProcGetModuleHandleW.Call(0)
	loginFrameClsOnce.Do(func() {
		cursor, _, _ := procLoadCursor.Call(0, idcArrow)
		wc := wndClassEx{
			CbSize:        uint32(unsafe.Sizeof(wndClassEx{})),
			LpfnWndProc:   syscall.NewCallback(loginFrameWndProc),
			HInstance:     hInst,
			HCursor:       cursor,
			HbrBackground: colorWinFrameBrush + 1,
			LpszClassName: className,
		}
		_, _, _ = loginProcRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	})
	return className, hInst
}

func closeLoginWebViewController(ctrl *edge.ICoreWebView2Controller) {
	if ctrl == nil {
		return
	}
	obj := unsafe.Pointer(ctrl)
	vtbl := *(*unsafe.Pointer)(obj)
	// ICoreWebView2Controller::Close 在 vtable 槽位 24
	closeFn := *(*uintptr)(unsafe.Add(vtbl, uintptr(24)*unsafe.Sizeof(uintptr(0))))
	_, _, _ = syscall.SyscallN(closeFn, uintptr(obj))
}

func drainPendingQuitMessage() {
	const wmQuit = 0x0012
	var m loginWinMsg
	for {
		r, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, wmQuit, wmQuit, pmRemove)
		if r == 0 {
			break
		}
	}
}

// openFramelessWebLogin 打开带有纯 GDI 深色自绘标题栏的无边框网页登录窗口。
func openFramelessWebLogin(url, title, dataPath string, width, height uint, script string, onPayload func(string), onWindow func(hwnd uintptr)) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pp, switched := enterPhysicalPixels()
	if switched {
		defer pp.restore()
	}

	cleanData := filepath.Clean(dataPath)
	_ = os.MkdirAll(cleanData, 0o755)

	wa := primaryWorkArea()
	workW, workH := int(wa.right-wa.left), int(wa.bottom-wa.top)
	dpi, _, _ := procGetDpiForSystem.Call()
	if dpi == 0 {
		dpi = 96
	}
	w, h := fitInWorkArea(int(width)*int(dpi)/96, int(height)*int(dpi)/96, workW, workH)
	x, y := int(wa.left)+(workW-w)/2, int(wa.top)+(workH-h)/2

	className, hInst := registerLoginFrameClass()
	titlePtr, _ := syscall.UTF16PtrFromString(title)
	const swShowLogin = 5
	style := uintptr(wsPopup | wsThickFrame | wsMinimizeBox | wsClipChildren | wsVisible)
	hwnd, _, _ := loginProcCreateWindowExW.Call(
		wsExAppwindow,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(titlePtr)),
		style,
		uintptr(int32(x)),
		uintptr(int32(y)),
		uintptr(int32(w)),
		uintptr(int32(h)),
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		return errors.New("创建登录窗口失败")
	}

	DisableNonClientFrame(hwnd)
	applyDarkFrame(hwnd)
	atomic.StoreUintptr(&mainWindowHwnd, hwnd)
	defer func() {
		atomic.CompareAndSwapUintptr(&mainWindowHwnd, hwnd, 0)
	}()

	webHost := createLoginWebHost(hwnd)
	if webHost == 0 {
		_, _, _ = loginProcDestroyWindow.Call(hwnd)
		drainPendingQuitMessage()
		return errors.New("创建登录宿主窗口失败")
	}

	chromium := edge.NewChromium()
	chromium.DataPath = cleanData
	chromium.SetPermission(edge.CoreWebView2PermissionKindClipboardRead, edge.CoreWebView2PermissionStateAllow)
	st := &loginWinState{
		hwnd:     hwnd,
		webHost:  webHost,
		chromium: chromium,
		title:    title,
	}
	registerLoginState(hwnd, st)
	defer func() {
		st.closed.Store(true)
		unregisterLoginState(hwnd)
	}()

	chromium.MessageCallback = func(msg string) {
		var d loginRPCMessage
		if err := json.Unmarshal([]byte(msg), &d); err != nil {
			return
		}
		if d.Method != "__skyloginPayload" || len(d.Params) == 0 {
			return
		}
		var arg string
		if err := json.Unmarshal(d.Params[0], &arg); err != nil {
			return
		}
		if onPayload != nil {
			onPayload(arg)
		}
		idStr := strconv.Itoa(d.ID)
		st.dispatch(func() {
			if st.closed.Load() {
				return
			}
			chromium.Eval("if(window._rpc&&window._rpc[" + idStr + "]){window._rpc[" + idStr + "].resolve(null);window._rpc[" + idStr + "]=undefined;}")
		})
	}

	_, _, _ = procShowWindow.Call(hwnd, swShowLogin)
	_, _, _ = loginProcUpdateWindow.Call(hwnd)
	_, _, _ = procSetForeground.Call(hwnd)

	if !chromium.Embed(webHost) {
		st.closed.Store(true)
		_, _, _ = loginProcDestroyWindow.Call(hwnd)
		drainPendingQuitMessage()
		return errors.New("创建 WebView2 窗口失败（可能没有安装 WebView2 运行时）")
	}
	if settings, err := chromium.GetSettings(); err == nil && settings != nil {
		_ = settings.PutAreDefaultContextMenusEnabled(false)
		_ = settings.PutAreDevToolsEnabled(false)
	}
	layoutLoginWebHost(st)
	chromium.Focus()

	// 把实际承载网页的宿主子窗传给调用方：ClickClientPoint 使用 ClientToScreen，
	// 传 webHost 才能与页面 getBoundingClientRect() 坐标原点严格对齐。
	if onWindow != nil {
		onWindow(webHost)
	}

	// 先注册 RPC 桥接与业务脚本再导航：Init 在文档创建时执行，保证首屏生效。
	chromium.Init(loginBindPayloadJS)
	if script != "" {
		chromium.Init(script)
	}
	chromium.Navigate(url)

	var m loginWinMsg
	for {
		r, _, _ := loginProcGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		_, _, _ = loginProcTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		_, _, _ = loginProcDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	return nil
}
