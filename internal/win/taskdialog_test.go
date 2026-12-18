package win

import (
	"encoding/binary"
	"runtime"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func ptrStringMap(keepAlive [][]uint16) map[uintptr]string {
	m := make(map[uintptr]string, len(keepAlive))
	for _, units := range keepAlive {
		if len(units) == 0 {
			continue
		}
		m[uintptr(unsafe.Pointer(&units[0]))] = windows.UTF16ToString(units)
	}
	return m
}

func TestBuildTaskDialogPayload_PackedLayout(t *testing.T) {
	opts := TaskDialogOptions{
		Title:       "发现新版本",
		MainIcon:    TaskIconShield,
		Instruction: "是否立即更新？",
		Content:     "更新过程将自动重启程序。",
		Footer:      "当前版本 v1.0.0",
		Buttons: []TaskDialogButton{
			{ID: 101, Text: "立即更新\n下载并自动重启"},
			{ID: 102, Text: "稍后再说\n保持当前版本继续运行"},
		},
		DefaultID:   101,
		UseCmdLinks: true,
		AllowCancel: true,
	}

	payload, err := buildTaskDialogPayload(opts)
	if err != nil {
		t.Fatalf("buildTaskDialogPayload 返回错误: %v", err)
	}
	defer runtime.KeepAlive(payload)

	cfg := payload.config[:]
	if len(cfg) != 160 {
		t.Fatalf("TASKDIALOGCONFIG 大小应为 160 字节，实际 %d", len(cfg))
	}
	if len(payload.buttons) != 2*12 {
		t.Fatalf("TASKDIALOG_BUTTON 数组大小应为 24 字节，实际 %d", len(payload.buttons))
	}

	// 校验 amd64 pshpack1.h 每个关键偏移量
	if got := binary.LittleEndian.Uint32(cfg[0:4]); got != 160 {
		t.Errorf("offset 0 (cbSize) = %d, want 160", got)
	}
	if got := binary.LittleEndian.Uint64(cfg[4:12]); got != 0 {
		t.Errorf("offset 4 (hwndParent) = %d, want 0", got)
	}
	if got := binary.LittleEndian.Uint64(cfg[12:20]); got != 0 {
		t.Errorf("offset 12 (hInstance) = %d, want 0", got)
	}

	wantFlags := uint32(tdfAllowDialogCancellation | tdfUseCommandLinks)
	if got := binary.LittleEndian.Uint32(cfg[20:24]); got != wantFlags {
		t.Errorf("offset 20 (dwFlags) = 0x%x, want 0x%x", got, wantFlags)
	}
	if got := binary.LittleEndian.Uint32(cfg[24:28]); got != 0 {
		t.Errorf("offset 24 (dwCommonButtons) = 0x%x, want 0", got)
	}

	strByPtr := ptrStringMap(payload.keepAlive)

	titlePtr := uintptr(binary.LittleEndian.Uint64(cfg[28:36]))
	if got := strByPtr[titlePtr]; got != opts.Title {
		t.Errorf("offset 28 (pszWindowTitle) = %q, want %q", got, opts.Title)
	}
	if got := uintptr(binary.LittleEndian.Uint64(cfg[36:44])); got != TaskIconShield {
		t.Errorf("offset 36 (pszMainIcon) = 0x%x, want 0x%x", got, TaskIconShield)
	}
	instrPtr := uintptr(binary.LittleEndian.Uint64(cfg[44:52]))
	if got := strByPtr[instrPtr]; got != opts.Instruction {
		t.Errorf("offset 44 (pszMainInstruction) = %q, want %q", got, opts.Instruction)
	}
	contentPtr := uintptr(binary.LittleEndian.Uint64(cfg[52:60]))
	if got := strByPtr[contentPtr]; got != opts.Content {
		t.Errorf("offset 52 (pszContent) = %q, want %q", got, opts.Content)
	}
	if got := binary.LittleEndian.Uint32(cfg[60:64]); got != 2 {
		t.Errorf("offset 60 (cButtons) = %d, want 2", got)
	}

	wantButtonsPtr := uintptr(unsafe.Pointer(&payload.buttons[0]))
	if got := uintptr(binary.LittleEndian.Uint64(cfg[64:72])); got != wantButtonsPtr {
		t.Errorf("offset 64 (pButtons) = 0x%x, want 0x%x", got, wantButtonsPtr)
	}
	if got := int32(binary.LittleEndian.Uint32(cfg[72:76])); got != 101 {
		t.Errorf("offset 72 (nDefaultButton) = %d, want 101", got)
	}

	// 验证中间未使用的字段保持为 0
	for off := 76; off < 132; off += 4 {
		if v := binary.LittleEndian.Uint32(cfg[off : off+4]); v != 0 {
			t.Errorf("offset %d 应为 0，实际 0x%x", off, v)
		}
	}

	footerPtr := uintptr(binary.LittleEndian.Uint64(cfg[132:140]))
	if got := strByPtr[footerPtr]; got != opts.Footer {
		t.Errorf("offset 132 (pszFooter) = %q, want %q", got, opts.Footer)
	}
	if got := binary.LittleEndian.Uint64(cfg[140:148]); got != 0 {
		t.Errorf("offset 140 (pfCallback) = %d, want 0", got)
	}
	if got := binary.LittleEndian.Uint64(cfg[148:156]); got != 0 {
		t.Errorf("offset 148 (lpCallbackData) = %d, want 0", got)
	}
	if got := binary.LittleEndian.Uint32(cfg[156:160]); got != 0 {
		t.Errorf("offset 156 (cxWidth) = %d, want 0", got)
	}

	// 校验每个 12 字节 TASKDIALOG_BUTTON
	for i, wantBtn := range opts.Buttons {
		base := i * 12
		gotID := int32(binary.LittleEndian.Uint32(payload.buttons[base : base+4]))
		if gotID != wantBtn.ID {
			t.Errorf("button[%d] offset 0 (nButtonID) = %d, want %d", i, gotID, wantBtn.ID)
		}
		gotTextPtr := uintptr(binary.LittleEndian.Uint64(payload.buttons[base+4 : base+12]))
		if gotText := strByPtr[gotTextPtr]; gotText != wantBtn.Text {
			t.Errorf("button[%d] offset 4 (pszButtonText) = %q, want %q", i, gotText, wantBtn.Text)
		}
	}
}

func TestBuildTaskDialogPayload_VerificationCheckbox(t *testing.T) {
	wantText := "记住我的选择（后续可在「设置 -> 外观与启动」中修改或重置）"
	payload, err := buildTaskDialogPayload(TaskDialogOptions{
		Title:               "版本冲突",
		VerificationText:    wantText,
		VerificationChecked: true,
		UseCmdLinks:         true,
		AllowCancel:         true,
		Buttons: []TaskDialogButton{
			{ID: 101, Text: "替换"},
		},
	})
	if err != nil {
		t.Fatalf("buildTaskDialogPayload 返回错误: %v", err)
	}
	defer runtime.KeepAlive(payload)

	cfg := payload.config[:]
	wantFlags := uint32(tdfAllowDialogCancellation | tdfUseCommandLinks | tdfVerificationFlagChecked)
	if got := binary.LittleEndian.Uint32(cfg[20:24]); got != wantFlags {
		t.Errorf("offset 20 (dwFlags) = 0x%x, want 0x%x", got, wantFlags)
	}

	strByPtr := ptrStringMap(payload.keepAlive)
	verifyPtr := uintptr(binary.LittleEndian.Uint64(cfg[92:100]))
	if verifyPtr == 0 {
		t.Fatalf("offset 92 (pszVerificationText) 不应为 0")
	}
	if got := strByPtr[verifyPtr]; got != wantText {
		t.Errorf("offset 92 (pszVerificationText) = %q, want %q", got, wantText)
	}
}

func TestBuildTaskDialogPayload_EmptyButtonsFallbackOK(t *testing.T) {
	payload, err := buildTaskDialogPayload(TaskDialogOptions{
		Title:       "仅提示",
		UseCmdLinks: true,
	})
	if err != nil {
		t.Fatalf("buildTaskDialogPayload 返回错误: %v", err)
	}
	defer runtime.KeepAlive(payload)

	cfg := payload.config[:]
	// 无自定义按钮时不应设置 TDF_USE_COMMAND_LINKS，且应回退启用 TDCBF_OK_BUTTON
	if got := binary.LittleEndian.Uint32(cfg[20:24]); got != 0 {
		t.Errorf("dwFlags = 0x%x, want 0", got)
	}
	if got := binary.LittleEndian.Uint32(cfg[24:28]); got != tdcbfOKButton {
		t.Errorf("dwCommonButtons = 0x%x, want 0x%x", got, tdcbfOKButton)
	}
	if got := binary.LittleEndian.Uint64(cfg[64:72]); got != 0 {
		t.Errorf("pButtons = 0x%x, want 0", got)
	}
}

func TestActivateComCtlV6_ResolvesTaskDialogIndirect(t *testing.T) {
	if got := unsafe.Sizeof(actCtxW{}); got != 56 {
		t.Fatalf("actCtxW 大小应为 56 字节，实际 %d", got)
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	cleanup, err := activateComCtlV6()
	if err != nil {
		t.Fatalf("activateComCtlV6 失败: %v", err)
	}
	defer cleanup()

	libName, err := windows.UTF16PtrFromString("comctl32.dll")
	if err != nil {
		t.Fatalf("UTF16PtrFromString 失败: %v", err)
	}
	mod, _, loadErr := procLoadLibraryW.Call(uintptr(unsafe.Pointer(libName)))
	if mod == 0 {
		t.Fatalf("LoadLibraryW(comctl32.dll) 失败: %v", loadErr)
	}
	defer procFreeLibrary.Call(mod)

	addr := getProcAddress(mod, "TaskDialogIndirect")
	if addr == 0 {
		t.Fatalf("激活 ComCtl32 v6 上下文后仍未解析到 TaskDialogIndirect")
	}
}

func TestReleaseSingleInstance_Idempotent(t *testing.T) {
	ReleaseSingleInstance()
	ReleaseSingleInstance()

	name := "Local\\SkyLoginTestMutex_TaskDialogUnit"
	if !TryAcquireSingleInstance(name) {
		t.Fatalf("首次获取测试互斥量失败")
	}
	ReleaseSingleInstance()
	// 释放后同进程应能再次获取
	if !TryAcquireSingleInstance(name) {
		t.Fatalf("释放互斥量后重新获取失败")
	}
	ReleaseSingleInstance()
}
