package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// lastPinPCores 记录测试里最后一次保存的"启动期绑 P 核"开关（路由链路验证用）。
var (
	lastPinPCores           *bool
	lastAutoSaveScreenshots *bool
	lastScreenshotDir       *string
	lastPickFolderTitle     string
	openScreenshotDirCalled bool
)

// newTestServer 用一组假回调建一个服务，便于在无界面环境里测试路由。
func newTestServer() *Server {
	return New(Hooks{
		Accounts: func() []map[string]any {
			return []map[string]any{{"id": "1", "name": "示例玩家", "channelLabel": "华为渠道", "masked": "1181****5885"}}
		},
		Start:    func() (string, error) { return "已启动", nil },
		Status:   func() string { return "未启动" },
		Select:   func(string) error { return nil },
		Rename:   func(string, string) error { return nil },
		Delete:   func(string) error { return nil },
		Settings: func() map[string]any { return map[string]any{"version": "test"} },
		SaveSettings: func(skyExe, deviceID, mirrorDir *string, closeLauncher *bool, multiQuality *string, multiFps *int, mouseArbiter *bool, arbiterMin *int, autoEnterPlay *bool, multiAutoEnter *bool, autoEnterSlotMs *int, smallWindow *bool, smallMinW, smallMinH *int, containerFrame *bool, pinPCores *bool, autoSaveScreenshots *bool, screenshotDir *string) error {
			lastPinPCores = pinPCores
			lastAutoSaveScreenshots = autoSaveScreenshots
			lastScreenshotDir = screenshotDir
			return nil
		},
		Cleanup:           func(accounts, cache, logs bool) ([]string, error) { return []string{"x"}, nil },
		OpenLogs:          func() error { return nil },
		PickPath:          func() (string, error) { return "", nil },
		PickFolder:        func(title string) (string, error) { lastPickFolderTitle = title; return `D:\MySkyPics`, nil },
		OpenScreenshotDir: func() error { openScreenshotDirCalled = true; return nil },
		Reregister:  func(mode string) (string, error) { return mode + "-id", nil },
		SetDeviceID: func(id string) error { return nil },
	})
}

func TestStaticAssets(t *testing.T) {
	srv := httptest.NewServer(newTestServer().Handler())
	defer srv.Close()

	// 前端现在是 Vite 构建产物：首页 + assets 目录里的 js/css。
	// 这里只校验"首页能拿到"和"单页应用兜底"两件事。
	cases := []struct{ path, ctype string }{
		{"/", "text/html"},
		{"/some/unknown/path", "text/html"},
	}
	for _, c := range cases {
		resp, err := http.Get(srv.URL + c.path)
		if err != nil {
			t.Fatalf("请求 %s 失败: %v", c.path, err)
		}
		body := make([]byte, 0)
		buf := make([]byte, 4096)
		for {
			n, rerr := resp.Body.Read(buf)
			body = append(body, buf[:n]...)
			if rerr != nil {
				break
			}
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Errorf("%s 状态码 = %d", c.path, resp.StatusCode)
		}
		if !strings.Contains(resp.Header.Get("Content-Type"), c.ctype) {
			t.Errorf("%s Content-Type = %q，期望包含 %s", c.path, resp.Header.Get("Content-Type"), c.ctype)
		}
		if len(body) < 200 {
			t.Errorf("%s 内容过短（%d 字节）", c.path, len(body))
		}
	}
}

func TestStateEndpoint(t *testing.T) {
	srv := httptest.NewServer(newTestServer().Handler())
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/state")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var out struct {
		Login    map[string]any   `json:"login"`
		Game     string           `json:"game"`
		Accounts []map[string]any `json:"accounts"`
		Settings map[string]any   `json:"settings"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("解析 state 失败: %v", err)
	}
	if out.Game != "未启动" {
		t.Errorf("game = %q", out.Game)
	}
	if len(out.Accounts) != 1 {
		t.Errorf("accounts 数量 = %d", len(out.Accounts))
	}
	if out.Settings["version"] != "test" {
		t.Errorf("settings.version = %v", out.Settings["version"])
	}
	if out.Login["status"] != "idle" {
		t.Errorf("login.status = %v", out.Login["status"])
	}
}

func TestLaunchEndpoint(t *testing.T) {
	srv := httptest.NewServer(newTestServer().Handler())
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/api/launch", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out["ok"] != true {
		t.Errorf("launch ok = %v", out["ok"])
	}
}

func TestDeviceRegisterEndpoint(t *testing.T) {
	srv := httptest.NewServer(newTestServer().Handler())
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/api/device/register", "application/json",
		strings.NewReader(`{"mode":"random"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out["ok"] != true {
		t.Errorf("ok = %v", out["ok"])
	}
	if out["deviceId"] != "random-id" {
		t.Errorf("deviceId = %v", out["deviceId"])
	}
}

func TestDeviceCustomEndpoint(t *testing.T) {
	srv := httptest.NewServer(newTestServer().Handler())
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/api/device/custom?id=abc-d", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out["ok"] != true {
		t.Errorf("ok = %v", out["ok"])
	}
}

// TestGameSettingsRoute 守住"/api/accounts/gamesettings"这条路由。
//
// 之前前端调 /api/accounts/quality，后端压根没注册路由，请求落到单页兜底
// 返回 HTML，前端解析失败又没人 catch —— 用户看到的就是"设了没反应、
// 关掉窗口再打开又变回去"。这条测试就是防止再出现"前端在调、后端没这回事"。
// 设置页的"启动期绑 P 核"开关必须能从 /api/settings 传进 app 层。
func TestSettingsPinPCoresRoute(t *testing.T) {
	srv := httptest.NewServer(newTestServer().Handler())
	defer srv.Close()

	lastPinPCores = nil
	resp, err := http.Post(srv.URL+"/api/settings", "application/json",
		strings.NewReader(`{"pinPCores":false}`))
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	defer resp.Body.Close()
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("响应不是 JSON: %v", err)
	}
	if body["ok"] != true {
		t.Fatalf("期望 ok=true，得到 %v", body)
	}
	if lastPinPCores == nil {
		t.Fatal("SaveSettings 没收到 pinPCores")
	}
	if *lastPinPCores != false {
		t.Fatalf("期望传下 false，得到 %v", *lastPinPCores)
	}
}

// 设置页的自动保存截图开关、自定义目录、文件夹选择标题、打开目录路由必须全链路对齐。
func TestSettingsScreenshotRoutes(t *testing.T) {
	srv := httptest.NewServer(newTestServer().Handler())
	defer srv.Close()

	lastAutoSaveScreenshots = nil
	lastScreenshotDir = nil
	resp, err := http.Post(srv.URL+"/api/settings", "application/json",
		strings.NewReader(`{"autoSaveScreenshots":false,"screenshotDir":"D:\\SkyPics"}`))
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	defer resp.Body.Close()
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("响应不是 JSON: %v", err)
	}
	if body["ok"] != true {
		t.Fatalf("期望 ok=true，得到 %v", body)
	}
	if lastAutoSaveScreenshots == nil || *lastAutoSaveScreenshots != false {
		t.Fatalf("SaveSettings 未收到预期 autoSaveScreenshots=false: %v", lastAutoSaveScreenshots)
	}
	if lastScreenshotDir == nil || *lastScreenshotDir != `D:\SkyPics` {
		t.Fatalf("SaveSettings 未收到预期 screenshotDir: %v", lastScreenshotDir)
	}

	// pick-folder 支持可选 title
	lastPickFolderTitle = ""
	resp2, err := http.Post(srv.URL+"/api/settings/pick-folder", "application/json",
		strings.NewReader(`{"title":"选择截图与录屏保存目录"}`))
	if err != nil {
		t.Fatalf("pick-folder 失败: %v", err)
	}
	defer resp2.Body.Close()
	var pickBody map[string]any
	if err := json.NewDecoder(resp2.Body).Decode(&pickBody); err != nil {
		t.Fatalf("pick-folder 响应非 JSON: %v", err)
	}
	if pickBody["ok"] != true || pickBody["path"] != `D:\MySkyPics` {
		t.Fatalf("pick-folder 响应异常: %v", pickBody)
	}
	if lastPickFolderTitle != "选择截图与录屏保存目录" {
		t.Fatalf("pick-folder 未传递 title，得到 %q", lastPickFolderTitle)
	}

	// open-screenshot-dir 路由注册校验
	openScreenshotDirCalled = false
	resp3, err := http.Post(srv.URL+"/api/settings/open-screenshot-dir", "application/json", nil)
	if err != nil {
		t.Fatalf("open-screenshot-dir 失败: %v", err)
	}
	defer resp3.Body.Close()
	var openBody map[string]any
	if err := json.NewDecoder(resp3.Body).Decode(&openBody); err != nil {
		t.Fatalf("open-screenshot-dir 响应非 JSON: %v", err)
	}
	if openBody["ok"] != true || !openScreenshotDirCalled {
		t.Fatalf("open-screenshot-dir 未正确触发: body=%v called=%v", openBody, openScreenshotDirCalled)
	}
}

func TestGameSettingsRoute(t *testing.T) {
	var gotID, gotMode, gotDisplay string
	var gotFps int
	var gotAutoEnter *bool
	called := false
	srv := New(Hooks{
		GameSettings: func(id, mode string, fps int, display string, autoEnter *bool) error {
			called = true
			gotID, gotMode, gotFps, gotDisplay = id, mode, fps, display
			gotAutoEnter = autoEnter
			return nil
		},
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, err := http.Post(ts.URL+"/api/accounts/gamesettings", "application/json",
		strings.NewReader(`{"id":"a1","mode":"Presentation","fps":120,"display":"windowed","autoEnter":true}`))
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("响应不是 JSON（说明路由没注册，落到了单页兜底）: %v", err)
	}
	if out["ok"] != true {
		t.Fatalf("保存失败: %v", out["message"])
	}
	if !called || gotID != "a1" || gotMode != "Presentation" || gotFps != 120 || gotDisplay != "windowed" {
		t.Fatalf("回调参数不对: id=%q mode=%q fps=%d display=%q", gotID, gotMode, gotFps, gotDisplay)
	}
	if gotAutoEnter == nil || !*gotAutoEnter {
		t.Fatalf("自动进入开关没传到后端: %v", gotAutoEnter)
	}
}

// TestDataExportRoute 验证 /api/data/export 路由的成功返回、用户取消与方法校验。
func TestDataExportRoute(t *testing.T) {
	// 1. 导出成功
	srv := New(Hooks{
		ExportData: func() (string, error) { return `C:\backup\sky.json`, nil },
	})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/data/export", nil))
	var okOut map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &okOut); err != nil {
		t.Fatalf("解析导出响应失败: %v", err)
	}
	if okOut["ok"] != true || okOut["path"] != `C:\backup\sky.json` {
		t.Fatalf("导出成功返回不符: %v", okOut)
	}

	// 2. 用户取消保存对话框
	srvCancel := New(Hooks{
		ExportData: func() (string, error) { return "", nil },
	})
	recCancel := httptest.NewRecorder()
	srvCancel.Handler().ServeHTTP(recCancel, httptest.NewRequest(http.MethodPost, "/api/data/export", nil))
	var cancelOut map[string]any
	if err := json.Unmarshal(recCancel.Body.Bytes(), &cancelOut); err != nil {
		t.Fatalf("解析取消响应失败: %v", err)
	}
	if cancelOut["ok"] != true || cancelOut["cancelled"] != true {
		t.Fatalf("取消导出返回不符: %v", cancelOut)
	}

	// 3. 非 POST 请求拦截
	recGet := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recGet, httptest.NewRequest(http.MethodGet, "/api/data/export", nil))
	var getOut map[string]any
	if err := json.Unmarshal(recGet.Body.Bytes(), &getOut); err != nil {
		t.Fatalf("解析 GET 响应失败: %v", err)
	}
	if getOut["ok"] != false {
		t.Fatalf("GET 请求应被拒绝: %v", getOut)
	}
}

// TestDataImportRoute 验证 /api/data/import 路由的成功返回、用户取消、错误透传与方法校验。
func TestDataImportRoute(t *testing.T) {
	// 1. 导入成功返回统计结果
	srv := New(Hooks{
		ImportData: func() (map[string]any, error) {
			return map[string]any{
				"ok":       true,
				"path":     `C:\backup\skylogin-backup.zip`,
				"accounts": 3,
				"groups":   2,
				"devices":  5,
				"cookies":  4,
			}, nil
		},
	})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/data/import", nil))
	var okOut map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &okOut); err != nil {
		t.Fatalf("解析导入响应失败: %v", err)
	}
	if okOut["ok"] != true || okOut["path"] != `C:\backup\skylogin-backup.zip` ||
		okOut["accounts"] != float64(3) || okOut["groups"] != float64(2) ||
		okOut["devices"] != float64(5) || okOut["cookies"] != float64(4) {
		t.Fatalf("导入成功返回不符: %v", okOut)
	}

	// 2. 用户取消选择文件
	srvCancel := New(Hooks{
		ImportData: func() (map[string]any, error) {
			return map[string]any{"ok": true, "cancelled": true}, nil
		},
	})
	recCancel := httptest.NewRecorder()
	srvCancel.Handler().ServeHTTP(recCancel, httptest.NewRequest(http.MethodPost, "/api/data/import", nil))
	var cancelOut map[string]any
	if err := json.Unmarshal(recCancel.Body.Bytes(), &cancelOut); err != nil {
		t.Fatalf("解析取消响应失败: %v", err)
	}
	if cancelOut["ok"] != true || cancelOut["cancelled"] != true {
		t.Fatalf("取消导入返回不符: %v", cancelOut)
	}

	// 3. 导入失败返回错误信息
	srvErr := New(Hooks{
		ImportData: func() (map[string]any, error) {
			return nil, errors.New("压缩包损坏")
		},
	})
	recErr := httptest.NewRecorder()
	srvErr.Handler().ServeHTTP(recErr, httptest.NewRequest(http.MethodPost, "/api/data/import", nil))
	var errOut map[string]any
	if err := json.Unmarshal(recErr.Body.Bytes(), &errOut); err != nil {
		t.Fatalf("解析错误响应失败: %v", err)
	}
	if errOut["ok"] != false || errOut["message"] != "压缩包损坏" {
		t.Fatalf("导入失败返回不符: %v", errOut)
	}

	// 4. 非 POST 请求拦截
	recGet := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recGet, httptest.NewRequest(http.MethodGet, "/api/data/import", nil))
	var getOut map[string]any
	if err := json.Unmarshal(recGet.Body.Bytes(), &getOut); err != nil {
		t.Fatalf("解析 GET 响应失败: %v", err)
	}
	if getOut["ok"] != false {
		t.Fatalf("GET 请求应被拒绝: %v", getOut)
	}
}

func TestCleanupEndpointAcceptsEmptyAndJSONBody(t *testing.T) {
	var got struct {
		accounts bool
		cache    bool
		logs     bool
	}
	srv := New(Hooks{
		Cleanup: func(accounts, cache, logs bool) ([]string, error) {
			got.accounts, got.cache, got.logs = accounts, cache, logs
			return []string{"网页登录缓存"}, nil
		},
	})

	// 1. 空请求体应兼容，默认只清缓存与日志，不删账号
	recEmpty := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recEmpty, httptest.NewRequest(http.MethodPost, "/api/cleanup", nil))
	var emptyOut map[string]any
	if err := json.Unmarshal(recEmpty.Body.Bytes(), &emptyOut); err != nil {
		t.Fatalf("解析空 body 响应失败: %v", err)
	}
	if emptyOut["ok"] != true || got.accounts || !got.cache || !got.logs {
		t.Fatalf("空 body 清理行为不符: out=%v got=%+v", emptyOut, got)
	}

	// 2. 显式传 JSON 请求体应准确透传参数
	recJSON := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/cleanup", strings.NewReader(`{"accounts":true,"cache":true,"logs":false}`))
	srv.Handler().ServeHTTP(recJSON, req)
	var jsonOut map[string]any
	if err := json.Unmarshal(recJSON.Body.Bytes(), &jsonOut); err != nil {
		t.Fatalf("解析 JSON 响应失败: %v", err)
	}
	if jsonOut["ok"] != true || !got.accounts || !got.cache || got.logs {
		t.Fatalf("JSON 清理参数透传不符: out=%v got=%+v", jsonOut, got)
	}
}

func TestWindowEndpointStateResizeAndZoomed(t *testing.T) {
	zoomed := true
	var resizedEdge string
	srv := New(Hooks{
		WindowZoomed: func() bool { return zoomed },
		WindowResize: func(edge string) { resizedEdge = edge },
		WindowControl: func(action string) error {
			if action == "max" {
				zoomed = !zoomed
			}
			return nil
		},
	})

	// 1. /api/state 应包含 windowZoomed
	recState := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recState, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	var stOut map[string]any
	if err := json.Unmarshal(recState.Body.Bytes(), &stOut); err != nil {
		t.Fatalf("解析 /api/state 失败: %v", err)
	}
	if stOut["windowZoomed"] != true {
		t.Fatalf("windowZoomed = %v，期望 true", stOut["windowZoomed"])
	}

	// 2. GET /api/window 返回真实 zoomed
	recGet := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recGet, httptest.NewRequest(http.MethodGet, "/api/window", nil))
	var getOut map[string]any
	if err := json.Unmarshal(recGet.Body.Bytes(), &getOut); err != nil || getOut["ok"] != true || getOut["zoomed"] != true {
		t.Fatalf("GET /api/window 返回不符: %v err=%v", getOut, err)
	}

	// 3. POST /api/window max 切换并返回更新后的 zoomed
	recMax := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recMax, httptest.NewRequest(http.MethodPost, "/api/window", strings.NewReader(`{"action":"max"}`)))
	var maxOut map[string]any
	if err := json.Unmarshal(recMax.Body.Bytes(), &maxOut); err != nil || maxOut["ok"] != true || maxOut["zoomed"] != false {
		t.Fatalf("POST /api/window max 返回不符: %v err=%v", maxOut, err)
	}

	// 4. POST /api/window resize 透传 edge
	recResize := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recResize, httptest.NewRequest(http.MethodPost, "/api/window", strings.NewReader(`{"action":"resize","edge":"se"}`)))
	var resizeOut map[string]any
	if err := json.Unmarshal(recResize.Body.Bytes(), &resizeOut); err != nil || resizeOut["ok"] != true || resizedEdge != "se" {
		t.Fatalf("POST /api/window resize 不符: out=%v edge=%q err=%v", resizeOut, resizedEdge, err)
	}

	// 5. POST /api/window focus 唤醒主窗口
	focused := false
	srvFocus := New(Hooks{
		WindowFocus:  func() bool { focused = true; return true },
		WindowZoomed: func() bool { return false },
	})
	recFocus := httptest.NewRecorder()
	srvFocus.Handler().ServeHTTP(recFocus, httptest.NewRequest(http.MethodPost, "/api/window", strings.NewReader(`{"action":"focus"}`)))
	var focusOut map[string]any
	if err := json.Unmarshal(recFocus.Body.Bytes(), &focusOut); err != nil || focusOut["ok"] != true || !focused {
		t.Fatalf("POST /api/window focus 不符: out=%v focused=%v err=%v", focusOut, focused, err)
	}
}

type mockPartialErr struct {
	failed       []string
	valid, total int
	msg          string
}

func (e mockPartialErr) Error() string                       { return e.msg }
func (e mockPartialErr) PartialLaunchInfo() ([]string, int, int) { return e.failed, e.valid, e.total }

func TestLaunchPartialConfirmAndSkipFailed(t *testing.T) {
	var gotGroupSkip, gotMultiSkip bool
	srv := New(Hooks{
		LaunchGroupEx: func(id string, skipFailed bool) (string, error) {
			gotGroupSkip = skipFailed
			if !skipFailed {
				return "", mockPartialErr{failed: []string{"小号A"}, valid: 2, total: 3, msg: "部分账号过期"}
			}
			return "已启动 2 个", nil
		},
		StartManyLayout: func(o MultiLaunchOptions) (string, error) {
			gotMultiSkip = o.SkipFailed
			if !o.SkipFailed {
				return "", mockPartialErr{failed: []string{"小号B"}, valid: 1, total: 2, msg: "部分账号过期"}
			}
			return "已启动 1 个", nil
		},
	})

	// 1. 启动组首次返回 needConfirm
	recG1 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recG1, httptest.NewRequest(http.MethodPost, "/api/groups/launch", strings.NewReader(`{"id":"g1"}`)))
	var outG1 map[string]any
	_ = json.Unmarshal(recG1.Body.Bytes(), &outG1)
	if outG1["ok"] != false || outG1["needConfirm"] != true || gotGroupSkip {
		t.Fatalf("启动组部分失效返回不符: %v", outG1)
	}

	// 2. 启动组带 skipFailed=true 成功
	recG2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recG2, httptest.NewRequest(http.MethodPost, "/api/groups/launch", strings.NewReader(`{"id":"g1","skipFailed":true}`)))
	var outG2 map[string]any
	_ = json.Unmarshal(recG2.Body.Bytes(), &outG2)
	if outG2["ok"] != true || !gotGroupSkip {
		t.Fatalf("启动组确认跳过应成功: %v", outG2)
	}

	// 3. 多开首次返回 needConfirm
	recM1 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recM1, httptest.NewRequest(http.MethodPost, "/api/launch-multi", strings.NewReader(`{"ids":["1","2"],"display":"tile"}`)))
	var outM1 map[string]any
	_ = json.Unmarshal(recM1.Body.Bytes(), &outM1)
	if outM1["ok"] != false || outM1["needConfirm"] != true || gotMultiSkip {
		t.Fatalf("多开部分失效返回不符: %v", outM1)
	}

	// 4. 多开带 skipFailed=true 成功
	recM2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recM2, httptest.NewRequest(http.MethodPost, "/api/launch-multi", strings.NewReader(`{"ids":["1","2"],"skipFailed":true}`)))
	var outM2 map[string]any
	_ = json.Unmarshal(recM2.Body.Bytes(), &outM2)
	if outM2["ok"] != true || !gotMultiSkip {
		t.Fatalf("多开确认跳过应成功: %v", outM2)
	}
}
