package m4399sdk

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

var (
	testPNGHeader  = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x00, 0x00, 0x0d}
	testJPEGHeader = []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01}
)

func newTestClientForServer(srv *httptest.Server) *Client {
	c := New()
	c.OAuthURL = srv.URL + "/openapiv2/oauth.html"
	c.PtLoginBase = srv.URL
	c.WeChatOpenBase = srv.URL
	c.WeChatPollBase = srv.URL
	c.QQGraphBase = srv.URL
	c.QQPtLoginBase = srv.URL
	c.HTTPClient = srv.Client()
	return c
}

func TestParseCallbackNumericAndStringUID(t *testing.T) {
	// 验证超大整型 uid（超过 float64 精确整数范围）与 code=200 均可无损解析。
	cbURL := "https://m.4399api.com/openapi/oauth-callback.html?refresh_token=rt-synthetic-001"
	body := []byte(`{"code":200,"result":{"uid":9007199254740993,"state":"st-demo","access_token":"atk-demo","nick":"测试玩家","username":"demo_u"}}`)

	sess, err := parseCallback(cbURL, body)
	if err != nil {
		t.Fatalf("parseCallback 返回意外错误: %v", err)
	}
	if sess.UID != "9007199254740993" {
		t.Fatalf("UID 不匹配: got %q, want %q", sess.UID, "9007199254740993")
	}
	if sess.RefreshToken != "rt-synthetic-001" || sess.State != "st-demo" || sess.AccessToken != "atk-demo" {
		t.Fatalf("回调凭证字段不完整: %+v", sess)
	}
	if sess.Nick != "测试玩家" || sess.Username != "demo_u" {
		t.Fatalf("昵称/用户名解析错误: %+v", sess)
	}

	// 验证字符串 uid 与 code="100"。
	bodyStr := []byte(`{"code":"100","result":{"uid":"123456","state":"s2","access_token":"a2"}}`)
	sess2, err := parseCallback(cbURL, bodyStr)
	if err != nil {
		t.Fatalf("字符串 uid 解析失败: %v", err)
	}
	if sess2.UID != "123456" {
		t.Fatalf("字符串 UID 不匹配: got %q", sess2.UID)
	}
}

func TestPasswordLoginSuccess(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/openapiv2/oauth.html":
			if err := r.ParseForm(); err != nil {
				t.Fatalf("解析 oauth.html 表单失败: %v", err)
			}
			if r.Form.Get("top_bar") != "1" {
				t.Fatalf("top_bar 参数错误: %q", r.Form.Get("top_bar"))
			}
			var devMap map[string]any
			if err := json.Unmarshal([]byte(r.Form.Get("device")), &devMap); err != nil {
				t.Fatalf("device JSON 解析失败: %v", err)
			}
			if devMap["GAME_KEY"] != "114816" || devMap["UDID"] != "test-udid-01" {
				t.Fatalf("device JSON 字段不符: %+v", devMap)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"code":"607","result":{"login_url":"%s/oauth2/authorize.do?client_id=demo"}}`, srv.URL)

		case "/oauth2/authorize.do":
			http.SetCookie(w, &http.Cookie{Name: "pt_sid", Value: "sid-abc", Path: "/"})
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><body>
				<form id="authorizeForm" method="post" action="/oauth2/loginAndAuthorize.do">
					<input type="hidden" name="appId" value="demo-app">
					<input type="hidden" name="redirectUri" value="https://m.4399api.com/openapi/oauth-callback.html">
					<input type="text" name="username" value="">
					<input type="password" name="password" value="">
				</form>
				<form name="extLoginForm" method="post" action="/oauth2/redirectToExtLogin.do">
					<input type="hidden" name="extlogin_type" value="">
					<input type="hidden" name="bizId" value="biz-99">
				</form>
			</body></html>`))

		case "/oauth2/loginAndAuthorize.do":
			ck, err := r.Cookie("pt_sid")
			if err != nil || ck.Value != "sid-abc" {
				t.Fatalf("缺少或错误的会话 Cookie: %v", err)
			}
			if !strings.Contains(r.Header.Get("Referer"), "/oauth2/authorize.do") {
				t.Fatalf("Referer 头部错误: %q", r.Header.Get("Referer"))
			}
			if err := r.ParseForm(); err != nil {
				t.Fatalf("解析登录表单失败: %v", err)
			}
			if r.Form.Get("appId") != "demo-app" || r.Form.Get("username") != "demo-user" || r.Form.Get("password") != "demo-pass" {
				t.Fatalf("提交的登录表单参数不完整: %+v", r.Form)
			}
			http.Redirect(w, r, srv.URL+"/openapi/oauth-callback.html?refresh_token=rt-pw-001", http.StatusFound)

		case "/openapi/oauth-callback.html":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":"100","result":{"uid":888000111,"state":"state-pw","access_token":"atk-pw","nick":"小光","username":"demo-user"}}`))

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := newTestClientForServer(srv)
	sess, ch, err := c.LoginByPassword(context.Background(), Device{
		DeviceIdentifier: "pc-skylogin-test",
		Udid:             "test-udid-01",
	}, "demo-user", "demo-pass")
	if err != nil {
		t.Fatalf("LoginByPassword 失败: %v", err)
	}
	if ch != nil {
		t.Fatalf("不应触发验证码质询: %+v", ch)
	}
	if sess.UID != "888000111" || sess.RefreshToken != "rt-pw-001" || sess.State != "state-pw" || sess.AccessToken != "atk-pw" {
		t.Fatalf("返回的 Session 不符预期: %+v", sess)
	}
}

func TestPasswordLoginErrorHint(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/openapiv2/oauth.html":
			_, _ = fmt.Fprintf(w, `{"code":"607","result":{"login_url":"%s/oauth2/authorize.do"}}`, srv.URL)
		case "/oauth2/authorize.do":
			_, _ = w.Write([]byte(`<form id="authorizeForm"><input type="hidden" name="appId" value="a1"></form>`))
		case "/oauth2/loginAndAuthorize.do":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<html><body><div id="login_tip" class="err_tip">密码错误，请重试</div></body></html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := newTestClientForServer(srv)
	_, _, err := c.LoginByPassword(context.Background(), Device{DeviceIdentifier: "test", Udid: "u"}, "demo-user", "wrong-pass")
	if err == nil || !strings.Contains(err.Error(), "密码错误") {
		t.Fatalf("预期返回包含 密码错误 的错误，实际: %v", err)
	}
}

func TestPasswordLoginCaptchaFlow(t *testing.T) {
	var attempts atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/openapiv2/oauth.html":
			_, _ = fmt.Fprintf(w, `{"code":"607","result":{"login_url":"%s/oauth2/authorize.do"}}`, srv.URL)
		case "/oauth2/authorize.do":
			http.SetCookie(w, &http.Cookie{Name: "cap_session", Value: "cs-1", Path: "/"})
			_, _ = w.Write([]byte(`<form id="authorizeForm"><input type="hidden" name="appId" value="demo-app"></form>`))
		case "/oauth2/loginAndAuthorize.do":
			ck, err := r.Cookie("cap_session")
			if err != nil || ck.Value != "cs-1" {
				t.Fatalf("验证码流程 Cookie 丢失: %v", err)
			}
			_ = r.ParseForm()
			n := attempts.Add(1)
			if n == 1 {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write([]byte(`<html><body>
					<form id="authorizeForm">
						<input type="hidden" name="appId" value="demo-app">
						<input type="hidden" name="captchaId" value="cid-007">
						<input type="text" name="input_captcha" value="">
						<input type="hidden" name="captcha" value="">
					</form>
					<img id="captcha_img" src="/ptlogin/captcha.do?captchaId=cid-007&amp;r=1">
				</body></html>`))
				return
			}
			if r.Form.Get("captchaId") != "cid-007" || r.Form.Get("input_captcha") != "K7M9" || r.Form.Get("captcha") != "K7M9" {
				t.Fatalf("验证码重提参数错误: %+v", r.Form)
			}
			http.Redirect(w, r, srv.URL+"/openapi/oauth-callback.html?refresh_token=rt-cap-ok", http.StatusFound)
		case "/ptlogin/captcha.do":
			ck, err := r.Cookie("cap_session")
			if err != nil || ck.Value != "cs-1" {
				t.Fatalf("拉取验证码图片时 Cookie 丢失: %v", err)
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(testPNGHeader)
		case "/openapi/oauth-callback.html":
			_, _ = w.Write([]byte(`{"code":"100","result":{"uid":"555666","state":"st-cap","access_token":"atk-cap","nick":"验证码玩家"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := newTestClientForServer(srv)
	sess, ch, err := c.LoginByPassword(context.Background(), Device{DeviceIdentifier: "test", Udid: "u"}, "demo-user", "demo-pass")
	if !errors.Is(err, ErrNeedCaptcha) {
		t.Fatalf("预期返回 ErrNeedCaptcha，实际: %v", err)
	}
	if sess != nil || ch == nil {
		t.Fatalf("预期返回 CaptchaChallenge，实际 sess=%v ch=%v", sess, ch)
	}
	if ch.CaptchaID != "cid-007" {
		t.Fatalf("CaptchaID 不匹配: got %q", ch.CaptchaID)
	}
	wantImg := "data:image/png;base64," + base64.StdEncoding.EncodeToString(testPNGHeader)
	if ch.ImageBase64 != wantImg {
		t.Fatalf("ImageBase64 不匹配: got %q, want %q", ch.ImageBase64, wantImg)
	}

	sess, ch2, err := c.SubmitCaptcha(context.Background(), ch, "demo-user", "demo-pass", "K7M9")
	if err != nil {
		t.Fatalf("SubmitCaptcha 失败: %v", err)
	}
	if ch2 != nil {
		t.Fatalf("提交正确验证码后不应再返回质询")
	}
	if sess.UID != "555666" || sess.RefreshToken != "rt-cap-ok" || sess.AccessToken != "atk-cap" {
		t.Fatalf("验证码登录结果异常: %+v", sess)
	}
}

func TestWeChatQRStartAndPoll(t *testing.T) {
	var pollStep atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/openapiv2/oauth.html":
			_, _ = fmt.Fprintf(w, `{"code":"607","result":{"login_url":"%s/oauth2/authorize.do"}}`, srv.URL)
		case "/oauth2/authorize.do":
			http.SetCookie(w, &http.Cookie{Name: "m4399_ext", Value: "wx-ck", Path: "/"})
			_, _ = w.Write([]byte(`<form name="extLoginForm"><input type="hidden" name="extlogin_type" value=""><input type="hidden" name="sessionToken" value="st-wx-form"></form>`))
		case "/oauth2/redirectToExtLogin.do":
			_ = r.ParseForm()
			if r.Form.Get("extlogin_type") != "WEIXIN" || r.Form.Get("sessionToken") != "st-wx-form" {
				t.Fatalf("微信跳转表单错误: %+v", r.Form)
			}
			cb := srv.URL + "/oauth2/ext/loginCallback.do"
			http.Redirect(w, r, fmt.Sprintf("%s/connect/qrconnect?appid=wx00eda80ff922f2b4&redirect_uri=%s&state=wx-st-88", srv.URL, cb), http.StatusFound)
		case "/connect/qrconnect":
			_, _ = w.Write([]byte(`<html><img class="qrcode" src="/connect/qrcode/wxUuid_12345" /></html>`))
		case "/connect/qrcode/wxUuid_12345":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(testJPEGHeader)
		case "/connect/l/qrconnect":
			if r.URL.Query().Get("uuid") != "wxUuid_12345" {
				t.Fatalf("轮询 uuid 不匹配: %q", r.URL.Query().Get("uuid"))
			}
			step := pollStep.Add(1)
			switch step {
			case 1:
				_, _ = w.Write([]byte("window.wx_errcode=408;window.wx_code='';"))
			case 2:
				_, _ = w.Write([]byte("window.wx_errcode=404;window.wx_code='';"))
			case 3:
				_, _ = w.Write([]byte("window.wx_errcode=402;window.wx_code='';"))
			case 4:
				_, _ = w.Write([]byte("window.wx_errcode=403;window.wx_code='';"))
			default:
				_, _ = w.Write([]byte("window.wx_errcode=405;window.wx_code='wx-auth-code-999';"))
			}
		case "/oauth2/ext/loginCallback.do":
			ck, err := r.Cookie("m4399_ext")
			if err != nil || ck.Value != "wx-ck" {
				t.Fatalf("微信回调丢失 4399 会话 Cookie: %v", err)
			}
			if r.URL.Query().Get("code") != "wx-auth-code-999" || r.URL.Query().Get("state") != "wx-st-88" {
				t.Fatalf("微信回调 query 参数异常: %s", r.URL.RawQuery)
			}
			http.Redirect(w, r, srv.URL+"/openapi/oauth-callback.html?refresh_token=rt-wx-ok", http.StatusFound)
		case "/openapi/oauth-callback.html":
			_, _ = w.Write([]byte(`{"code":"100","result":{"uid":777888,"state":"state-wx","access_token":"atk-wx","nick":"微信玩家"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := newTestClientForServer(srv)
	ctx := context.Background()
	qrSess, err := c.StartWeChatQR(ctx, Device{DeviceIdentifier: "test", Udid: "u"})
	if err != nil {
		t.Fatalf("StartWeChatQR 失败: %v", err)
	}
	if qrSess.UUID != "wxUuid_12345" || qrSess.State != "wx-st-88" {
		t.Fatalf("微信扫码会话字段错误: %+v", qrSess)
	}
	wantImg := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(testJPEGHeader)
	if qrSess.ImageBase64 != wantImg {
		t.Fatalf("微信二维码图片编码不匹配: got %q", qrSess.ImageBase64)
	}

	wantStatuses := []QRStatus{QRWaiting, QRScanned, QRExpired, QRCancelled}
	for i, want := range wantStatuses {
		st, sess, err := c.PollWeChatQR(ctx, qrSess)
		if err != nil {
			t.Fatalf("第 %d 次轮询失败: %v", i+1, err)
		}
		if st != want || sess != nil {
			t.Fatalf("第 %d 次轮询状态不符: got (%v, %v), want %v", i+1, st, sess, want)
		}
	}

	st, sess, err := c.PollWeChatQR(ctx, qrSess)
	if err != nil {
		t.Fatalf("微信扫码确认回调失败: %v", err)
	}
	if st != QRConfirmed || sess == nil {
		t.Fatalf("预期 QRConfirmed 和有效 Session，实际: st=%v sess=%v", st, sess)
	}
	if sess.UID != "777888" || sess.RefreshToken != "rt-wx-ok" || sess.AccessToken != "atk-wx" {
		t.Fatalf("微信登录凭证异常: %+v", sess)
	}
}

func TestHash33AndGTK(t *testing.T) {
	// Hash33("abc") = ((97*33 + 98)*33 + 99) = 108966
	if got := Hash33("abc"); got != 108966 {
		t.Fatalf("Hash33(\"abc\") = %d, want 108966", got)
	}
	// 确认结果始终为非负 31 位整数。
	if got := Hash33("long_qrsig_value_for_overflow_check_0123456789abcdef"); got < 0 || got > 0x7fffffff {
		t.Fatalf("Hash33 越界: %d", got)
	}
	// GTK("abc") = (((5381*33 + 'a')*33 + 'b')*33 + 'c') & 0x7fffffff = 193485963
	if got := GTK("abc"); got != 193485963 {
		t.Fatalf("GTK(\"abc\") = %d, want 193485963", got)
	}
}

func TestQQQRStartAndPoll(t *testing.T) {
	const (
		testQRSig    = "qrsig-demo-token-xyz"
		testLoginSig = "login-sig-demo-123"
		testPSkey    = "pskey-demo-456"
	)
	var pollStep atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/openapiv2/oauth.html":
			_, _ = fmt.Fprintf(w, `{"code":"607","result":{"login_url":"%s/oauth2/authorize.do"}}`, srv.URL)
		case "/oauth2/authorize.do":
			http.SetCookie(w, &http.Cookie{Name: "m4399_qq", Value: "qq-ck", Path: "/"})
			_, _ = w.Write([]byte(`<form name="extLoginForm"><input type="hidden" name="extlogin_type" value=""><input type="hidden" name="extToken" value="et-qq"></form>`))
		case "/oauth2/redirectToExtLogin.do":
			_ = r.ParseForm()
			if r.Form.Get("extlogin_type") != "QQ" || r.Form.Get("extToken") != "et-qq" {
				t.Fatalf("QQ 跳转表单错误: %+v", r.Form)
			}
			cb := srv.URL + "/oauth2/ext/loginCallback.do"
			http.Redirect(w, r, fmt.Sprintf("%s/oauth2.0/authorize?response_type=code&client_id=100266617&redirect_uri=%s&state=qq-st-1&display=mobile", srv.URL, cb), http.StatusFound)
		case "/oauth2.0/authorize":
			if r.Method == http.MethodGet {
				if r.URL.Query().Get("display") != "" {
					t.Fatalf("请求 authorize 时未移除 display=mobile: %s", r.URL.RawQuery)
				}
				http.Redirect(w, r, srv.URL+"/oauth2.0/show?which=Login&display=pc&client_id=100266617", http.StatusFound)
				return
			}
			// POST 授权确认
			if err := r.ParseForm(); err != nil {
				t.Fatalf("解析 QQ authorize POST 表单失败: %v", err)
			}
			wantGTK := strconv.Itoa(GTK(testPSkey))
			if r.Form.Get("g_tk") != wantGTK {
				t.Fatalf("g_tk 不匹配: got %q, want %q", r.Form.Get("g_tk"), wantGTK)
			}
			if r.Form.Get("client_id") != "100266617" || r.Form.Get("from_ptlogin") != "1" || r.Form.Get("openapi") != "80901010" {
				t.Fatalf("QQ authorize POST 参数错误: %+v", r.Form)
			}
			if !strings.Contains(r.Header.Get("Referer"), "/oauth2.0/show") {
				t.Fatalf("QQ authorize POST Referer 错误: %q", r.Header.Get("Referer"))
			}
			http.Redirect(w, r, r.Form.Get("redirect_uri")+"?code=qq-code-777&state="+r.Form.Get("state"), http.StatusFound)
		case "/oauth2.0/show":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html>show</html>"))
		case "/cgi-bin/xlogin":
			if r.URL.Query().Get("appid") != "716027609" || r.URL.Query().Get("pt_3rd_aid") != "100266617" {
				t.Fatalf("xlogin 参数错误: %s", r.URL.RawQuery)
			}
			http.SetCookie(w, &http.Cookie{Name: "pt_login_sig", Value: testLoginSig, Path: "/"})
			_, _ = w.Write([]byte("<html>xlogin</html>"))
		case "/ptqrshow":
			if !strings.Contains(r.Header.Get("Referer"), "/cgi-bin/xlogin") {
				t.Fatalf("ptqrshow Referer 错误: %q", r.Header.Get("Referer"))
			}
			http.SetCookie(w, &http.Cookie{Name: "qrsig", Value: testQRSig, Path: "/"})
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(testPNGHeader)
		case "/ptqrlogin":
			wantToken := strconv.Itoa(Hash33(testQRSig))
			if r.URL.Query().Get("ptqrtoken") != wantToken || r.URL.Query().Get("login_sig") != testLoginSig {
				t.Fatalf("ptqrlogin 参数不匹配: %s (want ptqrtoken=%s)", r.URL.RawQuery, wantToken)
			}
			step := pollStep.Add(1)
			switch step {
			case 1:
				_, _ = w.Write([]byte("ptuiCB('66','0','','0','二维码未失效。','')"))
			case 2:
				_, _ = w.Write([]byte("ptuiCB('67','0','','0','二维码认证中。','')"))
			case 3:
				_, _ = w.Write([]byte("ptuiCB('65','0','','0','二维码已失效。','')"))
			case 4:
				_, _ = w.Write([]byte("ptuiCB('68','0','','0','本次登录已被拒绝。','')"))
			default:
				_, _ = fmt.Fprintf(w, "ptuiCB('0','0','%s/check_sig?pttype=1','0','登录成功！','QQ玩家')", srv.URL)
			}
		case "/check_sig":
			http.SetCookie(w, &http.Cookie{Name: "p_skey", Value: testPSkey, Path: "/"})
			_, _ = w.Write([]byte("ok"))
		case "/oauth2/ext/loginCallback.do":
			ck, err := r.Cookie("m4399_qq")
			if err != nil || ck.Value != "qq-ck" {
				t.Fatalf("QQ 回调丢失 4399 会话 Cookie: %v", err)
			}
			if r.URL.Query().Get("code") != "qq-code-777" || r.URL.Query().Get("state") != "qq-st-1" {
				t.Fatalf("QQ 回调 query 错误: %s", r.URL.RawQuery)
			}
			http.Redirect(w, r, srv.URL+"/openapi/oauth-callback.html?refresh_token=rt-qq-ok", http.StatusFound)
		case "/openapi/oauth-callback.html":
			_, _ = w.Write([]byte(`{"code":"100","result":{"uid":4399001,"state":"state-qq","access_token":"atk-qq","nick":"QQ玩家"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := newTestClientForServer(srv)
	ctx := context.Background()
	qqSess, err := c.StartQQQR(ctx, Device{DeviceIdentifier: "test", Udid: "u"})
	if err != nil {
		t.Fatalf("StartQQQR 失败: %v", err)
	}
	if qqSess.QRSig != testQRSig || qqSess.LoginSig != testLoginSig || qqSess.ClientID != "100266617" {
		t.Fatalf("QQ 扫码会话字段异常: %+v", qqSess)
	}
	wantQR := "data:image/png;base64," + base64.StdEncoding.EncodeToString(testPNGHeader)
	if qqSess.QRBase64 != wantQR {
		t.Fatalf("QQ 二维码 Base64 不匹配: got %q", qqSess.QRBase64)
	}

	wantStatuses := []QRStatus{QRWaiting, QRScanned, QRExpired, QRCancelled}
	for i, want := range wantStatuses {
		st, sess, err := c.PollQQQR(ctx, qqSess)
		if err != nil {
			t.Fatalf("QQ 第 %d 次轮询失败: %v", i+1, err)
		}
		if st != want || sess != nil {
			t.Fatalf("QQ 第 %d 次轮询状态不符: got (%v, %v), want %v", i+1, st, sess, want)
		}
	}

	st, sess, err := c.PollQQQR(ctx, qqSess)
	if err != nil {
		t.Fatalf("QQ 扫码确认及授权失败: %v", err)
	}
	if st != QRConfirmed || sess == nil {
		t.Fatalf("预期 QRConfirmed 和有效 Session，实际: st=%v sess=%v", st, sess)
	}
	if sess.UID != "4399001" || sess.RefreshToken != "rt-qq-ok" || sess.AccessToken != "atk-qq" {
		t.Fatalf("QQ 登录凭证异常: %+v", sess)
	}
}

func TestQQQRCheckSigDirectCallback(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ptqrlogin":
			_, _ = fmt.Fprintf(w, "ptuiCB('0','0','%s/check_sig','0','登录成功！','QQ玩家')", srv.URL)
		case "/check_sig":
			http.Redirect(w, r, srv.URL+"/openapi/oauth-callback.html?refresh_token=rt-qq-direct", http.StatusFound)
		case "/openapi/oauth-callback.html":
			_, _ = w.Write([]byte(`{"code":"100","result":{"uid":4399002,"state":"st-direct","access_token":"atk-direct"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	jar, _ := cookiejar.New(nil)
	c := newTestClientForServer(srv)
	sess := &QQQRSession{
		QRSig: "direct-qrsig",
		jar:   jar,
	}
	st, out, err := c.PollQQQR(context.Background(), sess)
	if err != nil {
		t.Fatalf("check_sig 直跳回调失败: %v", err)
	}
	if st != QRConfirmed || out == nil || out.UID != "4399002" || out.RefreshToken != "rt-qq-direct" {
		t.Fatalf("直跳回调结果不符: st=%v out=%+v", st, out)
	}
}
