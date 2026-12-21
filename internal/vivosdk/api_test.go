package vivosdk

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// verifyRequestForm 读取并校验表单请求的公共参数与签名 s。
func verifyRequestForm(t *testing.T, r *http.Request) url.Values {
	t.Helper()
	if r.Method != http.MethodPost {
		t.Fatalf("期望 POST 请求，实际为 %s", r.Method)
	}
	if ct := r.Header.Get("Content-Type"); !strings.Contains(ct, "application/x-www-form-urlencoded") {
		t.Fatalf("期望 Content-Type 为 x-www-form-urlencoded，实际为 %q", ct)
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatalf("读取请求体失败: %v", err)
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		t.Fatalf("解析表单失败: %v", err)
	}

	params := make(map[string]string, len(form))
	for k, vs := range form {
		if len(vs) > 0 {
			params[k] = vs[0]
		}
	}
	gotSig := params["s"]
	if gotSig == "" {
		t.Fatalf("请求缺少签名参数 s")
	}
	if wantSig := Sign(params); gotSig != wantSig {
		t.Fatalf("请求签名校验失败: got=%q want=%q", gotSig, wantSig)
	}
	return form
}

func newTestClient(t *testing.T, baseURL, jointURL string) *Client {
	t.Helper()
	c := New(DefaultDevice())
	if baseURL != "" {
		c.BaseURL = baseURL
	}
	if jointURL != "" {
		c.JointURL = jointURL
	}
	return c
}

func TestLoginByPasswordSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/login/union/main" {
			t.Fatalf("意外路径: %s", r.URL.Path)
		}
		form := verifyRequestForm(t, r)
		if form.Get("account") != "13800138000" {
			t.Fatalf("account 不匹配: %q", form.Get("account"))
		}
		if form.Get("pwd") != MD5Hex("fake_pass_123") {
			t.Fatalf("pwd 未按 MD5Hex 加密: %q", form.Get("pwd"))
		}
		if form.Get("e") != "1" || form.Get("pkgName") != PkgName {
			t.Fatalf("基础登录参数错误: e=%q pkgName=%q", form.Get("e"), form.Get("pkgName"))
		}
		if form.Get("from") != PkgName+"_game" || form.Get("locale") != "zh_CN" || form.Get("verCode") != VerCode || form.Get("cloud_game") != "1" {
			t.Fatalf("公共参数错误: %v", form)
		}
		if _, exists := form["sliderVersionType"]; exists {
			t.Fatalf("默认 LoginOpts{} 不应发送 sliderVersionType")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"stat":      "200",
			"msg":       "ok",
			"openid":    "fake_openid_01",
			"vivotoken": "fake_vivotoken_01",
			"sk":        "fake_sk_01",
			"uuid":      "fake_uuid_01",
			"name":      "测试用户",
			"nickname":  "昵称A",
			"phonenum":  "138****0000",
			"email":     "test@example.com",
		})
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL, srv.URL)
	sess, verify, captcha, err := c.LoginByPassword(context.Background(), "13800138000", "fake_pass_123", LoginOpts{})
	if err != nil {
		t.Fatalf("LoginByPassword 期望成功，实际错误: %v", err)
	}
	if verify != nil || captcha != nil {
		t.Fatalf("成功时 verify 与 captcha 应为 nil")
	}
	if sess == nil || sess.OpenID != "fake_openid_01" || sess.VivoToken != "fake_vivotoken_01" || sess.SK != "fake_sk_01" || sess.UUID != "fake_uuid_01" {
		t.Fatalf("返回 Session 不符合预期: %+v", sess)
	}
}

func TestLoginByPasswordVerifyChallenges(t *testing.T) {
	cases := []struct {
		name     string
		stat     any
		phonenum string
		email    string
		wantType string
		wantTgt  string
	}{
		{
			name:     "风控短信10301",
			stat:     "10301",
			phonenum: "138****0000",
			wantType: "0",
			wantTgt:  "138****0000",
		},
		{
			name:     "账号保护短信561",
			stat:     561,
			phonenum: "139****1111",
			wantType: "0",
			wantTgt:  "139****1111",
		},
		{
			name:     "风控邮箱10302",
			stat:     "10302",
			email:    "t***@example.com",
			wantType: "1",
			wantTgt:  "t***@example.com",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				verifyRequestForm(t, r)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"stat":     tc.stat,
					"msg":      "需要二次验证",
					"openid":   "fake_openid_v",
					"stoken":   "fake_stoken_v",
					"phonenum": tc.phonenum,
					"email":    tc.email,
				})
			}))
			defer srv.Close()

			c := newTestClient(t, srv.URL, srv.URL)
			sess, verify, captcha, err := c.LoginByPassword(context.Background(), "13800138000", "fake_pass", LoginOpts{})
			if !errors.Is(err, ErrNeedVerify) {
				t.Fatalf("期望返回 ErrNeedVerify，实际为: %v", err)
			}
			if sess != nil || captcha != nil {
				t.Fatalf("需要二次验证时 sess 与 captcha 应为 nil")
			}
			if verify == nil || verify.Type != tc.wantType || verify.Target != tc.wantTgt || verify.Stoken != "fake_stoken_v" || verify.OpenID != "fake_openid_v" {
				t.Fatalf("VerifyChallenge 字段不符: %+v", verify)
			}
		})
	}
}

func TestLoginByPasswordCaptchaAndRetry(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		form := verifyRequestForm(t, r)
		calls++
		if calls == 1 {
			if form.Get("sliderVersionType") != "2" {
				t.Fatalf("首次请求应携带 sliderVersionType=2")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"stat":   "10300",
				"msg":    "请输入验证码",
				"stoken": "fake_captcha_stoken",
				"picUrl": `{"sdkUrl":"https://captcha.example.test/sdk.js","sdkParams":{"appId":"fake_dx_appid","scene":"login"}}`,
			})
			return
		}
		// 第二次携带滑块回调凭据重提。
		if form.Get("stoken") != "fake_captcha_stoken" || form.Get("ticket") != "fake_ticket" || form.Get("constID") != "fake_const_id" {
			t.Fatalf("滑块重提参数缺失: %v", form)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"stat":      200,
			"msg":       "ok",
			"openid":    "fake_openid_after_captcha",
			"vivotoken": "fake_token_after_captcha",
		})
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL, srv.URL)
	_, _, capCh, err := c.LoginByPassword(context.Background(), "13800138000", "fake_pass", LoginOpts{
		SliderVersionType: "2",
	})
	if !errors.Is(err, ErrNeedCaptcha) {
		t.Fatalf("期望返回 ErrNeedCaptcha，实际为: %v", err)
	}
	if capCh == nil || capCh.Stoken != "fake_captcha_stoken" || capCh.SDKURL != "https://captcha.example.test/sdk.js" {
		t.Fatalf("CaptchaChallenge 解析失败: %+v", capCh)
	}
	if capCh.SDKParams["appId"] != "fake_dx_appid" {
		t.Fatalf("SDKParams 解析失败: %+v", capCh.SDKParams)
	}

	sess, _, _, err := c.LoginByPassword(context.Background(), "13800138000", "fake_pass", LoginOpts{
		SliderVersionType: "2",
		Stoken:            capCh.Stoken,
		Ticket:            "fake_ticket",
		ConstID:           "fake_const_id",
	})
	if err != nil {
		t.Fatalf("滑块重提登录失败: %v", err)
	}
	if sess.OpenID != "fake_openid_after_captcha" {
		t.Fatalf("重提返回 OpenID 不符: %+v", sess)
	}
}

func TestLoginByPasswordWrongPasswordError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		verifyRequestForm(t, r)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"stat": "403",
			"msg":  "密码已经连续输错2次，请确认后重试",
		})
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL, srv.URL)
	_, _, _, err := c.LoginByPassword(context.Background(), "13800138000", "wrong", LoginOpts{})
	if err == nil {
		t.Fatalf("期望返回密码错误")
	}
	if !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "密码") {
		t.Fatalf("错误信息应包含 stat 与密码中文提示，实际为: %v", err)
	}
}

func TestIdentitySendAndCheckCode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		form := verifyRequestForm(t, r)
		switch r.URL.Path {
		case "/login/union/identity/getcode":
			if form.Get("openid") != "fake_openid" || form.Get("stoken") != "fake_stoken" || form.Get("type") != "0" || form.Get("phonenum") != "138****0000" {
				t.Fatalf("getcode 参数错误: %v", form)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"stat": "200",
				"msg":  "发送成功",
			})
		case "/login/union/identity/checkcode":
			if form.Get("code") != "123456" || form.Get("phonenum") != "138****0000" {
				t.Fatalf("checkcode 参数错误: %v", form)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"stat":      "200",
				"msg":       "ok",
				"openid":    "fake_openid",
				"vivotoken": "fake_verified_token",
				"sk":        "fake_verified_sk",
				"uuid":      "fake_verified_uuid",
				"name":      "已验证账号",
				"phonenum":  "138****0000",
			})
		default:
			t.Fatalf("未知路径: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL, srv.URL)
	ch := VerifyChallenge{
		OpenID: "fake_openid",
		Stoken: "fake_stoken",
		Type:   "0",
		Target: "138****0000",
	}
	if err := c.SendIdentityCode(context.Background(), ch); err != nil {
		t.Fatalf("SendIdentityCode 失败: %v", err)
	}
	sess, err := c.CheckIdentityCode(context.Background(), ch, "123456")
	if err != nil {
		t.Fatalf("CheckIdentityCode 失败: %v", err)
	}
	if sess.VivoToken != "fake_verified_token" || sess.SK != "fake_verified_sk" {
		t.Fatalf("CheckIdentityCode 返回 Session 异常: %+v", sess)
	}
}

func TestExchangeTokenSuccessAndExpired(t *testing.T) {
	mode := "ok"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/login/token/exchange.do" {
			t.Fatalf("意外路径: %s", r.URL.Path)
		}
		form := verifyRequestForm(t, r)
		if form.Get("openid") != "fake_openid" || form.Get("authtoken") != "fake_old_token" || form.Get("writeCookie") != "0" {
			t.Fatalf("exchange.do 参数错误: %v", form)
		}
		if mode == "ok" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"stat":      "200",
				"msg":       "ok",
				"openid":    "fake_openid",
				"vivotoken": "fake_new_token",
				"nickname":  "新昵称",
				"uuid":      "fake_uuid",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"stat": "441",
			"msg":  "vivo_system_account_login_overdue",
		})
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL, srv.URL)
	sess, err := c.ExchangeToken(context.Background(), "fake_openid", "fake_old_token")
	if err != nil {
		t.Fatalf("ExchangeToken 成功路径报错: %v", err)
	}
	if sess.VivoToken != "fake_new_token" || sess.Nickname != "新昵称" {
		t.Fatalf("ExchangeToken 返回 Session 不符: %+v", sess)
	}

	mode = "expired"
	_, err = c.ExchangeToken(context.Background(), "fake_openid", "fake_old_token")
	if !errors.Is(err, ErrTokenExpired) {
		t.Fatalf("stat=441 应返回 ErrTokenExpired，实际为: %v", err)
	}
}

func TestGetSubAccountsAndUseSubAccount(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		form := verifyRequestForm(t, r)
		if form.Get("vivotoken") != "fake_vivotoken" || form.Get("openid") != "fake_openid" ||
			form.Get("pkgName") != PkgName || form.Get("type") != "5" ||
			form.Get("requestFrom") != "0" || form.Get("hasJointSdk") != "true" || form.Get("functionFlag") != "3" {
			t.Fatalf("小号接口公共参数不符: %v", form)
		}

		switch r.URL.Path {
		case "/union/getSubAccountInfo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"stat":     "200",
				"msg":      "ok",
				"subcount": 2,
				"subinfo": []map[string]any{
					{
						"subopenid":     "sub_open_1",
						"nickname":      "默认账号",
						"opentoken":     "",
						"subrole":       "旅人",
						"sublevel":      10,
						"lastlogintime": "2026-12-20 10:00:00",
						"subid":         10001, // 数字形式
						"islastlogin":   false,
						"frozenFlag":    false,
					},
					{
						"subopenid":     "sub_open_2",
						"nickname":      "小号1",
						"opentoken":     "_STV_fake_open_token",
						"subrole":       "光之子",
						"sublevel":      "25",
						"lastlogintime": 1766200000,
						"subid":         "20002", // 字符串形式
						"islastlogin":   true,
						"frozenFlag":    false,
					},
				},
			})
		case "/union/useSubAccount":
			if form.Get("subopenid") != "sub_open_2" {
				t.Fatalf("useSubAccount subopenid 不符: %q", form.Get("subopenid"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"stat":      "200",
				"msg":       "ok",
				"opentoken": "_STV_fresh_open_token_66bytes",
			})
		default:
			t.Fatalf("未知小号接口路径: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL, srv.URL)
	subs, err := c.GetSubAccounts(context.Background(), "fake_openid", "fake_vivotoken")
	if err != nil {
		t.Fatalf("GetSubAccounts 失败: %v", err)
	}
	if len(subs) != 2 {
		t.Fatalf("期望 2 个小号，实际 %d", len(subs))
	}
	if subs[0].SubID != 10001 || subs[0].SubLevel != "10" || subs[0].IsLastLogin {
		t.Fatalf("第一个小号解析错误: %+v", subs[0])
	}
	if subs[1].SubID != 20002 || subs[1].SubOpenID != "sub_open_2" || !subs[1].IsLastLogin || subs[1].LastLoginTime != "1766200000" {
		t.Fatalf("第二个小号解析错误: %+v", subs[1])
	}

	openToken, err := c.UseSubAccount(context.Background(), "fake_openid", "fake_vivotoken", "sub_open_2")
	if err != nil {
		t.Fatalf("UseSubAccount 失败: %v", err)
	}
	if openToken != "_STV_fresh_open_token_66bytes" {
		t.Fatalf("UseSubAccount 返回 opentoken 不符: %q", openToken)
	}
}

func TestCaptchaNestedSDKParamsStringAndEmailVerify(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		form := verifyRequestForm(t, r)
		switch r.URL.Path {
		case "/login/union/main":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"stat":   "10303",
				"msg":    "风控拦截",
				"stoken": "stoken_nested",
				"picUrl": `{"sdkUrl":"https://captcha.example.test/dx.js","sdkParams":"{\"appId\":\"nested_appid\"}"}`,
			})
		case "/login/union/identity/getcode":
			if form.Get("type") != "1" || form.Get("email") != "u***@example.com" {
				t.Fatalf("邮箱验证码请求参数错误: %v", form)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"stat": "200",
				"msg":  "ok",
			})
		case "/union/useSubAccount":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"stat": "30500",
				"msg":  "小号已冻结",
			})
		default:
			t.Fatalf("意外路径: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL, srv.URL)
	_, _, capCh, err := c.LoginByPassword(context.Background(), "13800138000", "fake_pass", LoginOpts{})
	if !errors.Is(err, ErrNeedCaptcha) {
		t.Fatalf("期望 ErrNeedCaptcha，实际为: %v", err)
	}
	if capCh.SDKParams["appId"] != "nested_appid" {
		t.Fatalf("嵌套字符串型 sdkParams 解析失败: %+v", capCh.SDKParams)
	}

	if err := c.SendIdentityCode(context.Background(), VerifyChallenge{
		OpenID: "fake_openid",
		Stoken: "fake_stoken",
		Type:   "1",
		Target: "u***@example.com",
	}); err != nil {
		t.Fatalf("邮箱 SendIdentityCode 失败: %v", err)
	}

	if _, err := c.UseSubAccount(context.Background(), "fake_openid", "fake_vivotoken", "sub_frozen"); err == nil || !strings.Contains(err.Error(), "30500") {
		t.Fatalf("期望返回含 30500 的错误，实际为: %v", err)
	}
}

func TestGetGameUserNickname(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/user/info/query.do" {
			t.Fatalf("意外路径: %s", r.URL.Path)
		}
		if err := r.ParseForm(); err != nil {
			t.Fatalf("ParseForm: %v", err)
		}
		if r.Form.Get("openid") != "fake_openid" || r.Form.Get("vivotoken") != "fake_vt" {
			t.Fatalf("参数不符: %v", r.Form)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"msg":  "operate success",
			"data": map[string]any{
				"vipInfo": map[string]any{
					"userId":   "fake_openid",
					"nickname": "游戏中心测试昵称",
				},
			},
		})
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL, srv.URL)
	c.GameVIPURL = srv.URL
	nick, err := c.GetGameUserNickname(context.Background(), "fake_openid", "fake_vt")
	if err != nil {
		t.Fatalf("GetGameUserNickname 失败: %v", err)
	}
	if nick != "游戏中心测试昵称" {
		t.Fatalf("昵称不符: got=%q", nick)
	}
}
