package win

import (
	"encoding/binary"
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// TaskDialog 图标常量（对应 Win32 CommCtrl.h 的 MAKEINTRESOURCEW 负值资源 ID）。
const (
	TaskIconWarning     uintptr = 0xFFFF // MAKEINTRESOURCEW(-1) TD_WARNING_ICON
	TaskIconError       uintptr = 0xFFFE // MAKEINTRESOURCEW(-2) TD_ERROR_ICON
	TaskIconInformation uintptr = 0xFFFD // MAKEINTRESOURCEW(-3) TD_INFORMATION_ICON
	TaskIconShield      uintptr = 0xFFFC // MAKEINTRESOURCEW(-4) TD_SHIELD_ICON
)

// TaskDialogButton 描述 TaskDialog 上的一个自定义按钮或 Command Link。
type TaskDialogButton struct {
	ID   int32
	Text string // 支持 "主标题\n副说明"（在 UseCmdLinks=true 时自动呈现为 Command Link）
}

// TaskDialogOptions 描述原生 TaskDialog 的显示配置。
type TaskDialogOptions struct {
	Title               string
	MainIcon            uintptr
	Instruction         string
	Content             string
	Footer              string
	VerificationText    string // 底部可选复选框文案（为空时不显示）
	VerificationChecked bool   // 底部复选框是否默认勾选
	Buttons             []TaskDialogButton
	DefaultID           int32
	UseCmdLinks         bool
	AllowCancel         bool
}

const (
	taskDialogConfigSize = 160 // amd64 下 TASKDIALOGCONFIG（pshpack1.h 1 字节对齐）精确大小
	taskDialogButtonSize = 12  // amd64 下 TASKDIALOG_BUTTON（pshpack1.h 1 字节对齐）精确大小

	tdfAllowDialogCancellation = 0x0008
	tdfUseCommandLinks         = 0x0010
	tdfVerificationFlagChecked = 0x0100
	tdcbfOKButton              = 0x0001

	iccStandardClasses = 0x00004000
	invalidHandleValue = ^uintptr(0)

	mbYesNoCancel  = 0x00000003
	mbIconQuestion = 0x00000020
	idYes          = 6
	idNo           = 7
	idCancel       = 2
)

const comctlV6Manifest = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <dependency>
    <dependentAssembly>
      <assemblyIdentity type="win32" name="Microsoft.Windows.Common-Controls" version="6.0.0.0" processorArchitecture="*" publicKeyToken="6595b64144ccf1df" language="*"/>
    </dependentAssembly>
  </dependency>
</assembly>
`

var (
	procCreateActCtxW     = kernel32dll.NewProc("CreateActCtxW")
	procActivateActCtx    = kernel32dll.NewProc("ActivateActCtx")
	procDeactivateActCtx  = kernel32dll.NewProc("DeactivateActCtx")
	procReleaseActCtx     = kernel32dll.NewProc("ReleaseActCtx")
	procLoadLibraryW      = kernel32dll.NewProc("LoadLibraryW")
	procFreeLibrary       = kernel32dll.NewProc("FreeLibrary")
	procGetProcAddress    = kernel32dll.NewProc("GetProcAddress")
	procMessageBoxW       = user32dll.NewProc("MessageBoxW")
)

type actCtxW struct {
	cbSize                 uint32
	dwFlags                uint32
	lpSource               *uint16
	wProcessorArchitecture uint16
	wLangID                uint16
	lpAssemblyDirectory    *uint16
	lpResourceName         *uint16
	lpApplicationName      *uint16
	hModule                uintptr
}

type initCommonControlsEx struct {
	dwSize uint32
	dwICC  uint32
}

type taskDialogPayload struct {
	config    [taskDialogConfigSize]byte
	buttons   []byte
	keepAlive [][]uint16
}

// ShowTaskDialog 显示 Windows 原生 TaskDialog（支持 Command Links）。
// 运行期会主动激活 Common Controls v6 上下文，保证在 go run 等未嵌入 manifest 的
// 开发模式下也能正常调用 comctl32.dll!TaskDialogIndirect；若依然失败则降级为 MessageBoxW。
func ShowTaskDialog(opts TaskDialogOptions) (int32, error) {
	btnID, _, err := ShowTaskDialogWithCheck(opts)
	return btnID, err
}

// ShowTaskDialogWithCheck 显示 Windows 原生 TaskDialog，并额外返回底部可选复选框是否被勾选。
// 若 TaskDialogIndirect 不可用并降级为 MessageBoxW，复选框状态恒为 false。
func ShowTaskDialogWithCheck(opts TaskDialogOptions) (buttonID int32, checked bool, err error) {
	btnID, checked, err := showTaskDialogNative(opts)
	if err == nil {
		return btnID, checked, nil
	}
	btnID, fbErr := showMessageBoxFallback(opts)
	return btnID, false, fbErr
}

func showTaskDialogNative(opts TaskDialogOptions) (int32, bool, error) {
	// ActCtx 绑定到当前 OS 线程的 TEB，且模态弹窗必须由单一线程跑消息循环。
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	cleanupActCtx, actErr := activateComCtlV6()
	if cleanupActCtx != nil {
		defer cleanupActCtx()
	}

	libName, err := windows.UTF16PtrFromString("comctl32.dll")
	if err != nil {
		return 0, false, err
	}
	mod, _, loadErr := procLoadLibraryW.Call(uintptr(unsafe.Pointer(libName)))
	if mod == 0 {
		if actErr != nil {
			return 0, false, fmt.Errorf("激活 ComCtl32 v6 失败(%v) 且加载 comctl32.dll 失败: %v", actErr, loadErr)
		}
		return 0, false, fmt.Errorf("加载 comctl32.dll 失败: %v", loadErr)
	}
	defer procFreeLibrary.Call(mod)

	if initAddr := getProcAddress(mod, "InitCommonControlsEx"); initAddr != 0 {
		icc := initCommonControlsEx{
			dwSize: uint32(unsafe.Sizeof(initCommonControlsEx{})),
			dwICC:  iccStandardClasses,
		}
		_, _, _ = syscall.SyscallN(initAddr, uintptr(unsafe.Pointer(&icc)))
	}

	procAddr := getProcAddress(mod, "TaskDialogIndirect")
	if procAddr == 0 {
		if actErr != nil {
			return 0, false, fmt.Errorf("未找到 TaskDialogIndirect（激活 v6 上下文失败: %v）", actErr)
		}
		return 0, false, fmt.Errorf("comctl32.dll 未导出 TaskDialogIndirect")
	}

	payload, err := buildTaskDialogPayload(opts)
	if err != nil {
		return 0, false, err
	}

	var nButton int32
	var verifyChecked int32
	hr, _, _ := syscall.SyscallN(
		procAddr,
		uintptr(unsafe.Pointer(&payload.config[0])),
		uintptr(unsafe.Pointer(&nButton)),
		0,
		uintptr(unsafe.Pointer(&verifyChecked)),
	)
	runtime.KeepAlive(payload)

	if hr != 0 {
		return 0, false, fmt.Errorf("TaskDialogIndirect 返回 HRESULT=0x%08X", uint32(hr))
	}
	if nButton == idCancel && !hasButtonID(opts.Buttons, idCancel) {
		return 0, verifyChecked != 0, nil
	}
	return nButton, verifyChecked != 0, nil
}

// activateComCtlV6 通过临时清单文件创建并激活 Common Controls v6 的 Activation Context，
// 使未内嵌 manifest 的进程也能加载 comctl32.dll v6。
func activateComCtlV6() (func(), error) {
	tmpFile, err := os.CreateTemp("", "skylogin-comctl-*.manifest")
	if err != nil {
		return nil, err
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)

	if _, err := tmpFile.WriteString(comctlV6Manifest); err != nil {
		_ = tmpFile.Close()
		return nil, err
	}
	if err := tmpFile.Close(); err != nil {
		return nil, err
	}

	pathPtr, err := windows.UTF16PtrFromString(tmpPath)
	if err != nil {
		return nil, err
	}
	ctx := actCtxW{
		cbSize:   uint32(unsafe.Sizeof(actCtxW{})),
		lpSource: pathPtr,
	}
	hActCtx, _, callErr := procCreateActCtxW.Call(uintptr(unsafe.Pointer(&ctx)))
	runtime.KeepAlive(pathPtr)
	if hActCtx == 0 || hActCtx == invalidHandleValue {
		return nil, fmt.Errorf("CreateActCtxW 失败: %v", callErr)
	}

	var cookie uintptr
	ok, _, callErr := procActivateActCtx.Call(hActCtx, uintptr(unsafe.Pointer(&cookie)))
	if ok == 0 {
		_, _, _ = procReleaseActCtx.Call(hActCtx)
		return nil, fmt.Errorf("ActivateActCtx 失败: %v", callErr)
	}

	return func() {
		_, _, _ = procDeactivateActCtx.Call(0, cookie)
		_, _, _ = procReleaseActCtx.Call(hActCtx)
	}, nil
}

func getProcAddress(mod uintptr, name string) uintptr {
	cName := make([]byte, len(name)+1)
	copy(cName, name)
	addr, _, _ := procGetProcAddress.Call(mod, uintptr(unsafe.Pointer(&cName[0])))
	runtime.KeepAlive(cName)
	return addr
}

// buildTaskDialogPayload 按 Windows amd64 pshpack1.h（1 字节对齐）精确序列化
// TASKDIALOGCONFIG（160 字节）与 TASKDIALOG_BUTTON（每个 12 字节）。
func buildTaskDialogPayload(opts TaskDialogOptions) (*taskDialogPayload, error) {
	p := &taskDialogPayload{}

	titlePtr := allocOptionalUTF16(opts.Title, &p.keepAlive)
	instructionPtr := allocOptionalUTF16(opts.Instruction, &p.keepAlive)
	contentPtr := allocOptionalUTF16(opts.Content, &p.keepAlive)
	verifyPtr := allocOptionalUTF16(opts.VerificationText, &p.keepAlive)
	footerPtr := allocOptionalUTF16(opts.Footer, &p.keepAlive)

	var buttonsPtr uintptr
	if len(opts.Buttons) > 0 {
		p.buttons = make([]byte, len(opts.Buttons)*taskDialogButtonSize)
		for i, btn := range opts.Buttons {
			off := i * taskDialogButtonSize
			textPtr := allocRequiredUTF16(btn.Text, &p.keepAlive)
			binary.LittleEndian.PutUint32(p.buttons[off:off+4], uint32(btn.ID))
			binary.LittleEndian.PutUint64(p.buttons[off+4:off+12], uint64(textPtr))
		}
		buttonsPtr = uintptr(unsafe.Pointer(&p.buttons[0]))
	}

	var flags uint32
	if opts.AllowCancel {
		flags |= tdfAllowDialogCancellation
	}
	if opts.UseCmdLinks && len(opts.Buttons) > 0 {
		flags |= tdfUseCommandLinks
	}
	if opts.VerificationChecked {
		flags |= tdfVerificationFlagChecked
	}

	var commonButtons uint32
	if len(opts.Buttons) == 0 {
		commonButtons = tdcbfOKButton
	}

	cfg := &p.config
	binary.LittleEndian.PutUint32(cfg[0:4], taskDialogConfigSize)
	binary.LittleEndian.PutUint64(cfg[4:12], 0)  // hwndParent
	binary.LittleEndian.PutUint64(cfg[12:20], 0) // hInstance
	binary.LittleEndian.PutUint32(cfg[20:24], flags)
	binary.LittleEndian.PutUint32(cfg[24:28], commonButtons)
	binary.LittleEndian.PutUint64(cfg[28:36], uint64(titlePtr))
	binary.LittleEndian.PutUint64(cfg[36:44], uint64(opts.MainIcon))
	binary.LittleEndian.PutUint64(cfg[44:52], uint64(instructionPtr))
	binary.LittleEndian.PutUint64(cfg[52:60], uint64(contentPtr))
	binary.LittleEndian.PutUint32(cfg[60:64], uint32(len(opts.Buttons)))
	binary.LittleEndian.PutUint64(cfg[64:72], uint64(buttonsPtr))
	binary.LittleEndian.PutUint32(cfg[72:76], uint32(opts.DefaultID))
	binary.LittleEndian.PutUint32(cfg[76:80], 0)  // cRadioButtons
	binary.LittleEndian.PutUint64(cfg[80:88], 0)  // pRadioButtons
	binary.LittleEndian.PutUint32(cfg[88:92], 0)                // nDefaultRadioButton
	binary.LittleEndian.PutUint64(cfg[92:100], uint64(verifyPtr)) // pszVerificationText
	binary.LittleEndian.PutUint64(cfg[100:108], 0)
	binary.LittleEndian.PutUint64(cfg[108:116], 0)
	binary.LittleEndian.PutUint64(cfg[116:124], 0)
	binary.LittleEndian.PutUint64(cfg[124:132], 0) // pszFooterIcon
	binary.LittleEndian.PutUint64(cfg[132:140], uint64(footerPtr))
	binary.LittleEndian.PutUint64(cfg[140:148], 0) // pfCallback
	binary.LittleEndian.PutUint64(cfg[148:156], 0) // lpCallbackData
	binary.LittleEndian.PutUint32(cfg[156:160], 0) // cxWidth

	return p, nil
}

func allocOptionalUTF16(s string, keep *[][]uint16) uintptr {
	if s == "" {
		return 0
	}
	return allocRequiredUTF16(s, keep)
}

func allocRequiredUTF16(s string, keep *[][]uint16) uintptr {
	clean := strings.ReplaceAll(s, "\x00", "")
	u16, err := windows.UTF16FromString(clean)
	if err != nil || len(u16) == 0 {
		u16 = []uint16{0}
	}
	*keep = append(*keep, u16)
	return uintptr(unsafe.Pointer(&u16[0]))
}

func hasButtonID(buttons []TaskDialogButton, id int32) bool {
	for _, b := range buttons {
		if b.ID == id {
			return true
		}
	}
	return false
}

func showMessageBoxFallback(opts TaskDialogOptions) (int32, error) {
	title := opts.Title
	if title == "" {
		title = "提示"
	}

	var parts []string
	if opts.Instruction != "" {
		parts = append(parts, opts.Instruction)
	}
	if opts.Content != "" {
		parts = append(parts, opts.Content)
	}
	if len(opts.Buttons) >= 2 {
		parts = append(parts, fmt.Sprintf("操作说明：\n[是] %s\n[否] %s", firstLine(opts.Buttons[0].Text), firstLine(opts.Buttons[1].Text)))
	} else if len(opts.Buttons) == 1 {
		parts = append(parts, fmt.Sprintf("操作说明：\n[是] %s", firstLine(opts.Buttons[0].Text)))
	}
	if opts.Footer != "" {
		parts = append(parts, opts.Footer)
	}
	body := strings.Join(parts, "\n\n")

	titlePtr, _ := windows.UTF16PtrFromString(strings.ReplaceAll(title, "\x00", ""))
	bodyPtr, _ := windows.UTF16PtrFromString(strings.ReplaceAll(body, "\x00", ""))

	ret, _, callErr := procMessageBoxW.Call(
		0,
		uintptr(unsafe.Pointer(bodyPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		mbYesNoCancel|mbIconQuestion,
	)
	runtime.KeepAlive(titlePtr)
	runtime.KeepAlive(bodyPtr)

	switch int32(ret) {
	case idYes:
		if len(opts.Buttons) >= 1 {
			return opts.Buttons[0].ID, nil
		}
		return 0, nil
	case idNo:
		if len(opts.Buttons) >= 2 {
			return opts.Buttons[1].ID, nil
		}
		return 0, nil
	case idCancel:
		return 0, nil
	case 0:
		return 0, fmt.Errorf("MessageBoxW 失败: %v", callErr)
	default:
		return 0, nil
	}
}

func firstLine(s string) string {
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return strings.TrimSpace(s[:idx])
	}
	return strings.TrimSpace(s)
}
