package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"skylogin/internal/device"
	"skylogin/internal/fever"
	"skylogin/internal/netsec"
	"skylogin/internal/web"
)

// resetLaunchTestState 重置包级启动状态，避免与同包其他测试相互污染。
func resetLaunchTestState(t *testing.T) {
	t.Helper()
	cleanup := func() {
		hostMu.Lock()
		if host != nil {
			host.Stop()
			host = nil
		}
		hostMu.Unlock()
		clientsMu.Lock()
		clients = map[uint32]*multiSlot{}
		fellback = nil
		runningByAccount = map[string]uint32{}
		clientsMu.Unlock()
		lastClientExitAt.Store(0)
		launchInFlight.Store(false)
	}
	cleanup()
	t.Cleanup(cleanup)
}

func TestSaveAccountKeepCurrentDoesNotHijackSelection(t *testing.T) {
	dir := t.TempDir()
	oldDataDir := dataDirFn
	dataDirFn = func() string { return dir }
	defer func() { dataDirFn = oldDataDir }()

	accA := Account{
		PlayerID:     "10001",
		NickName:     "账号A",
		GameAuthSign: "sign-a",
	}
	accB := Account{
		PlayerID:     "10002",
		NickName:     "账号B",
		GameAuthSign: "sign-b-old",
	}
	if err := saveAccount(accA); err != nil {
		t.Fatalf("保存账号A失败: %v", err)
	}
	if err := saveAccount(accB); err != nil {
		t.Fatalf("保存账号B失败: %v", err)
	}
	// 先显式选中 A
	if err := setCurrent(accountKey(accA)); err != nil {
		t.Fatalf("设置当前账号为A失败: %v", err)
	}

	// 模拟后台凭证续期只更新 B，绝不篡改当前选中项
	accB.GameAuthSign = "sign-b-renewed"
	accB.CredState = "ok"
	accB.LastCheck = 123456
	if err := saveAccountKeepCurrent(accB); err != nil {
		t.Fatalf("saveAccountKeepCurrent 失败: %v", err)
	}

	cur, err := currentID()
	if err != nil {
		t.Fatalf("读取当前账号失败: %v", err)
	}
	if cur != accountKey(accA) {
		t.Fatalf("当前选中账号被篡改: got %q, want %q", cur, accountKey(accA))
	}

	list, err := loadAccounts()
	if err != nil {
		t.Fatalf("读取账号列表失败: %v", err)
	}
	var foundB bool
	for _, item := range list {
		if accountKey(item) == accountKey(accB) {
			foundB = true
			if item.GameAuthSign != "sign-b-renewed" || item.CredState != "ok" || item.LastCheck != 123456 {
				t.Fatalf("账号B更新未落盘: %+v", item)
			}
		}
	}
	if !foundB {
		t.Fatalf("账号列表里找不到账号B")
	}
}

func TestLaunchAccountDoesNotHoldHostMuDuringNetwork(t *testing.T) {
	resetLaunchTestState(t)

	dir := t.TempDir()
	oldDataDir := dataDirFn
	dataDirFn = func() string { return dir }
	defer func() { dataDirFn = oldDataDir }()

	exe := filepath.Join(dir, "sky.exe")
	if err := os.WriteFile(exe, []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}
	acc := Account{
		PlayerID: "20001", NickName: "华为测试",
		GameAuthSign: "SIGN", Ts: "1700000000000",
		UpdatedAt: time.Now().Unix(),
	}
	if err := saveAccount(acc); err != nil {
		t.Fatal(err)
	}

	oldRefresh, oldPID, oldFind, oldStart, oldStartPid := refreshFn, launcherPIDFn, findSkyFn, startSkyFn, startSkyPidFn
	oldTicket, oldPayload, oldClass := newTicketSource, buildPayloadFn, hostClassFn
	defer func() {
		refreshFn, launcherPIDFn, findSkyFn, startSkyFn, startSkyPidFn = oldRefresh, oldPID, oldFind, oldStart, oldStartPid
		newTicketSource, buildPayloadFn, hostClassFn = oldTicket, oldPayload, oldClass
	}()

	var tryLockOK bool
	refreshFn = func(a Account) (Account, error) {
		time.Sleep(200 * time.Millisecond)
		if hostMu.TryLock() {
			tryLockOK = true
			hostMu.Unlock()
		}
		return a, nil
	}
	launcherPIDFn = func() (uint32, bool) { return 0, false }
	findSkyFn = func() (string, error) { return exe, nil }
	startSkyPidFn = func(string) (*os.Process, error) { return nil, os.ErrPermission }
	startSkyFn = func(string) (bool, error) { return false, nil }
	newTicketSource = func() ticketSource { return fakeTicket{} }
	hostClassFn = func() string { return "LHMW_FG_Main_TEST_NOLOCK" }
	buildPayloadFn = func(acc Account, dev *device.ClientProfile) (*netsec.LoginPayload, map[string]any, error) {
		return &netsec.LoginPayload{Body: map[string]string{"user_id": acc.PlayerID}}, map[string]any{}, nil
	}

	if _, err := launchAccount(acc); err != nil {
		t.Fatalf("launchAccount 失败: %v", err)
	}
	if !tryLockOK {
		t.Fatal("网络刷新阶段（refreshFn）仍然持有 hostMu，期望此时不持锁")
	}
}

func TestLaunchSingleFlightRejectsConcurrentLaunch(t *testing.T) {
	resetLaunchTestState(t)

	dir := t.TempDir()
	oldDataDir := dataDirFn
	dataDirFn = func() string { return dir }
	defer func() { dataDirFn = oldDataDir }()

	exe := filepath.Join(dir, "sky.exe")
	if err := os.WriteFile(exe, []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}
	acc := Account{
		PlayerID: "20002", NickName: "并发防重入",
		GameAuthSign: "SIGN", Ts: "1700000000000",
		UpdatedAt: time.Now().Unix(),
	}
	if err := saveAccount(acc); err != nil {
		t.Fatal(err)
	}

	oldRefresh, oldPID, oldFind, oldStart, oldStartPid := refreshFn, launcherPIDFn, findSkyFn, startSkyFn, startSkyPidFn
	oldTicket, oldPayload, oldClass := newTicketSource, buildPayloadFn, hostClassFn
	defer func() {
		refreshFn, launcherPIDFn, findSkyFn, startSkyFn, startSkyPidFn = oldRefresh, oldPID, oldFind, oldStart, oldStartPid
		newTicketSource, buildPayloadFn, hostClassFn = oldTicket, oldPayload, oldClass
	}()

	entered := make(chan struct{})
	release := make(chan struct{})
	var closeOnce sync.Once

	refreshFn = func(a Account) (Account, error) {
		closeOnce.Do(func() { close(entered) })
		<-release
		return a, nil
	}
	launcherPIDFn = func() (uint32, bool) { return 0, false }
	findSkyFn = func() (string, error) { return exe, nil }
	startSkyPidFn = func(string) (*os.Process, error) { return nil, os.ErrPermission }
	startSkyFn = func(string) (bool, error) { return false, nil }
	newTicketSource = func() ticketSource { return fakeTicket{} }
	hostClassFn = func() string { return "LHMW_FG_Main_TEST_SINGLEFLIGHT" }
	buildPayloadFn = func(acc Account, dev *device.ClientProfile) (*netsec.LoginPayload, map[string]any, error) {
		return &netsec.LoginPayload{Body: map[string]string{"user_id": acc.PlayerID}}, map[string]any{}, nil
	}

	firstDone := make(chan error, 1)
	go func() {
		_, err := launchAccount(acc)
		firstDone <- err
	}()

	<-entered

	startAt := time.Now()
	_, secondErr := launchAccount(acc)
	elapsed := time.Since(startAt)

	close(release)
	if firstErr := <-firstDone; firstErr != nil {
		t.Fatalf("第一次 launchAccount 应当成功，实际失败: %v", firstErr)
	}

	if secondErr == nil {
		t.Fatal("并发第二次 launchAccount 应当被单飞锁拒绝，实际返回 nil")
	}
	if !strings.Contains(secondErr.Error(), "正在启动") {
		t.Fatalf("并发拒绝错误信息未包含「正在启动」: %v", secondErr)
	}
	if elapsed >= 100*time.Millisecond {
		t.Fatalf("并发拒绝耗时长于 100ms（发生阻塞）: %v", elapsed)
	}
}

func TestEnsureHostLockedRecreatesStoppedHost(t *testing.T) {
	resetLaunchTestState(t)

	oldClass := hostClassFn
	hostClassFn = func() string { return "LHMW_FG_Main_TEST_RECREATE" }
	defer func() { hostClassFn = oldClass }()

	hostMu.Lock()
	defer hostMu.Unlock()

	if err := ensureHostLocked(); err != nil {
		t.Fatalf("首次 ensureHostLocked 失败: %v", err)
	}
	if host == nil || host.HWND() == 0 {
		t.Fatalf("首次创建宿主后 HWND 应有效，实际 host=%v", host)
	}
	firstHost := host
	firstHWND := host.HWND()

	// 模拟宿主窗口已停止/失活（HWND 变为 0），但全局变量未置空
	host.Stop()
	if host.HWND() != 0 {
		t.Fatalf("调用 Stop() 后 HWND 应为 0，实际: %v", host.HWND())
	}

	if err := ensureHostLocked(); err != nil {
		t.Fatalf("宿主失活后 ensureHostLocked 重建失败: %v", err)
	}
	if host == nil || host == firstHost || host.HWND() == 0 {
		t.Fatalf("ensureHostLocked 应重建出新的有效宿主窗口: old=%p(hwnd=%v), new=%p", firstHost, firstHWND, host)
	}
	// 避免把真正的 IPC 类名留在全局测试状态
	_ = fever.NewClient
}

func TestServerLaunchWithExplicitAccountID(t *testing.T) {
	var startCalled int
	var startAccountID string

	srv := web.New(web.Hooks{
		Start: func() (string, error) {
			startCalled++
			return "启动默认账号", nil
		},
		StartAccount: func(id string) (string, error) {
			startAccountID = id
			return "启动指定账号:" + id, nil
		},
	})
	handler := srv.Handler()

	// 1. 显式传入 id 时应路由到 StartAccount
	req1 := httptest.NewRequest(http.MethodPost, "/api/launch", bytes.NewBufferString(`{"id":"acc-2"}`))
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, req1)

	if rec1.Code != http.StatusOK {
		t.Fatalf("HTTP 状态码异常: %d", rec1.Code)
	}
	var resp1 struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(rec1.Body.Bytes(), &resp1); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if !resp1.OK || startAccountID != "acc-2" || startCalled != 0 {
		t.Fatalf("带 id 请求路由错误: resp=%+v, startAccountID=%q, startCalled=%d", resp1, startAccountID, startCalled)
	}

	// 2. 空 body 时应兼容回退到 Start
	req2 := httptest.NewRequest(http.MethodPost, "/api/launch", nil)
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)

	if rec2.Code != http.StatusOK {
		t.Fatalf("HTTP 状态码异常: %d", rec2.Code)
	}
	var resp2 struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if !resp2.OK || startCalled != 1 || resp2.Message != "启动默认账号" {
		t.Fatalf("空 body 请求路由错误: resp=%+v, startCalled=%d", resp2, startCalled)
	}
}
