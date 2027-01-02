package mpayhost

import "testing"

// 事件样本来自实测日志（设备号/账号等一律换成占位值）。
const (
	sampleServerAPI403 = `{"app_ver":"c4.21.0","game_id":"demo-game","http_dns":false,"response_time":94.0,"status":403,"transaction_id":"2","udid":"","url":"https://service.mkey.163.com/mpay/games/demo-game/devices/demo-udid-d/users","user_id":""}`
	sampleServerAPI200 = `{"app_ver":"c4.21.0","game_id":"demo-game","http_dns":false,"response_time":78.0,"status":200,"transaction_id":"2","udid":"","url":"https://service.mkey.163.com/mpay/games/demo-game/login_methods","user_id":""}`
	sampleServerAPINeg = `{"app_ver":"c4.21.0","game_id":"demo-game","http_dns":false,"response_time":0.0,"status":-4,"transaction_id":"2","udid":"","url":"https://service.mkey.163.com/mpay/config/common.json","user_id":""}`
	sampleLoginFail    = `{"account_num":1,"app_ver":"c4.21.0","game_id":"demo-game","result":"fail","transaction_id":"2","udid":"","user_id":""}`
	sampleLoginOK      = `{"account_num":1,"app_ver":"c4.21.0","game_id":"demo-game","result":"success","transaction_id":"2","udid":"","user_id":"demo-user"}`
	sampleFlowDoneOK   = `{"app_ver":"c4.21.0","event_data":{"code":0,"login_type":"netease","result":0},"event_name":"login_done","game_id":"demo-game","status":0,"transaction_id":"2","udid":"","user_id":"demo-user"}`
	sampleFlowDoneBad  = `{"app_ver":"c4.21.0","event_data":{"code":1,"login_type":"netease","result":1},"event_name":"login_done","game_id":"demo-game","status":10,"transaction_id":"2","udid":"","user_id":""}`
	sampleFlowStart    = `{"app_ver":"c4.21.0","event_name":"login_start","game_id":"demo-game","status":0,"transaction_id":"2","udid":"","user_id":""}`
	sampleLoadSkin     = `{"app_ver":"c4.21.0","code":3,"game_id":"demo-game","result":"fail","transaction_id":"1","type":"2","udid":"","user_id":"","version":"34"}`
)

func TestClassifyUILessEvent(t *testing.T) {
	cases := []struct {
		name    string
		ev      string
		payload string
		apiErr  string
		fail    bool
	}{
		{"403 记成接口错误", "server_api", sampleServerAPI403, "HTTP 403（devices/…/users）", false},
		{"200 不算错误", "server_api", sampleServerAPI200, "", false},
		{"负 status 是网络层失败，不算 HTTP 错误", "server_api", sampleServerAPINeg, "", false},
		{"login_finish result=fail 判失败", "login_finish", sampleLoginFail, "", true},
		{"login_finish result=success 不判失败", "login_finish", sampleLoginOK, "", false},
		{"login_done status=0/result=0 不判失败", "channel_login_flow", sampleFlowDoneOK, "", false},
		{"login_done status=10/result=1 判失败", "channel_login_flow", sampleFlowDoneBad, "", true},
		{"login_start 事件忽略", "channel_login_flow", sampleFlowStart, "", false},
		{"别的 result=fail 事件（load_skin）不受影响", "load_skin", sampleLoadSkin, "", false},
		{"事件名为空时忽略", "", sampleFlowDoneBad, "", false},
		{"JSON 坏了也不崩", "login_finish", "not-json", "", false},
		{"未知事件忽略", "whatever", `{"status":500}`, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := classifyUILessEvent(c.ev, c.payload)
			if got.APIError != c.apiErr || got.LoginFail != c.fail {
				t.Fatalf("classifyUILessEvent(%q, …) = %+v, want APIError=%q LoginFail=%v",
					c.ev, got, c.apiErr, c.fail)
			}
		})
	}
}

func TestShortAPIPath(t *testing.T) {
	cases := map[string]string{
		"https://service.mkey.163.com/mpay/games/demo-game/devices/demo-udid-d/users": "devices/…/users",
		"https://service.mkey.163.com/mpay/games/demo-game/login_methods":             "games/…/login_methods",
		"https://service.mkey.163.com/mpay/login_methods?x=1":                         "login_methods",
		"https://example.com/": "",
		"":                     "",
	}
	for raw, want := range cases {
		if got := shortAPIPath(raw); got != want {
			t.Errorf("shortAPIPath(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestIsPhoneLogin(t *testing.T) {
	cases := map[string]bool{
		"13800138000":         true,
		"1380013800":          false, // 10 位
		"138001380000":        false, // 12 位
		"23800138000":         false, // 不是 1 开头
		"1380013800a":         false,
		"someone@example.com": false,
		"":                    false,
	}
	for in, want := range cases {
		if got := isPhoneLogin(in); got != want {
			t.Errorf("isPhoneLogin(%q) = %v, want %v", in, got, want)
		}
	}
}
