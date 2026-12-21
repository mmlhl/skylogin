package m4399sdk

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSMSFlowSendSuccessAndLogin(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/openapiv2/oauth.html":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"code":"607","result":{"login_url":"%s/oauth2/authorize.do?auth_action=LOGIN&reg_mode=reg_phone"}}`, srv.URL)

		case "/oauth2/authorize.do":
			http.SetCookie(w, &http.Cookie{Name: "pt_sms_sid", Value: "sms-sid-01", Path: "/"})
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><body>
				<form id="authorizeForm" method="post" action="/oauth2/phoneLoginAndAuthorize.do">
					<input type="hidden" name="client_id" value="demo-cid">
					<input type="hidden" name="state" value="demo-state">
					<input type="hidden" name="reg_mode" value="reg_phone">
				</form>
			</body></html>`))

		case "/oauth2/sendPhoneLoginCode.do":
			ck, err := r.Cookie("pt_sms_sid")
			if err != nil || ck.Value != "sms-sid-01" {
				t.Fatalf("sendPhoneLoginCode 缺少会话 Cookie: %v", err)
			}
			if !strings.Contains(r.Header.Get("Referer"), "/oauth2/authorize.do") {
				t.Fatalf("sendPhoneLoginCode Referer 错误: %q", r.Header.Get("Referer"))
			}
			if r.URL.Query().Get("phone") != "13800138000" {
				t.Fatalf("phone 参数错误: %q", r.URL.Query().Get("phone"))
			}
			_, _ = w.Write([]byte("1,发送成功"))

		case "/oauth2/getPhoneLoginUsers.do":
			ck, err := r.Cookie("pt_sms_sid")
			if err != nil || ck.Value != "sms-sid-01" {
				t.Fatalf("getPhoneLoginUsers 缺少会话 Cookie: %v", err)
			}
			if r.URL.Query().Get("phone") != "13800138000" || r.URL.Query().Get("phoneCaptcha") != "123456" {
				t.Fatalf("getPhoneLoginUsers 查询参数错误: %s", r.URL.RawQuery)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":300,"result":[{"uid":10001,"username":"user_a"}]}`))

		case "/oauth2/phoneLoginAndAuthorize.do":
			ck, err := r.Cookie("pt_sms_sid")
			if err != nil || ck.Value != "sms-sid-01" {
				t.Fatalf("phoneLoginAndAuthorize 缺少会话 Cookie: %v", err)
			}
			if !strings.Contains(r.Header.Get("Referer"), "/oauth2/authorize.do") {
				t.Fatalf("phoneLoginAndAuthorize Referer 错误: %q", r.Header.Get("Referer"))
			}
			if err := r.ParseForm(); err != nil {
				t.Fatalf("解析表单失败: %v", err)
			}
			if r.Form.Get("client_id") != "demo-cid" || r.Form.Get("state") != "demo-state" ||
				r.Form.Get("phone") != "13800138000" || r.Form.Get("phone_captcha") != "123456" {
				t.Fatalf("登录表单字段不符: %+v", r.Form)
			}
			http.Redirect(w, r, srv.URL+"/openapi/oauth-callback.html?refresh_token=rt-sms-001", http.StatusFound)

		case "/openapi/oauth-callback.html":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":"100","result":{"uid":777001,"state":"st-sms","access_token":"atk-sms","nick":"短信用户","username":"sms_u1"}}`))

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := newTestClientForServer(srv)
	dev := Device{DeviceIdentifier: "pc-test", Udid: "udid-sms-01"}

	flow, err := c.StartSMSFlow(context.Background(), dev)
	if err != nil {
		t.Fatalf("StartSMSFlow 失败: %v", err)
	}
	if flow.Fields["client_id"] != "demo-cid" || !strings.Contains(flow.LoginURL, "/oauth2/authorize.do") {
		t.Fatalf("SMSFlow 初始化状态不符: %+v", flow)
	}

	capCh, err := c.SendPhoneCode(context.Background(), flow, "13800138000", "", "")
	if err != nil || capCh != nil {
		t.Fatalf("SendPhoneCode 期望直接成功，实际 capCh=%+v err=%v", capCh, err)
	}

	users, err := c.GetPhoneUsers(context.Background(), flow, "13800138000", "123456")
	if err != nil {
		t.Fatalf("GetPhoneUsers 单账号期望无错，实际: %v", err)
	}
	if users != nil {
		t.Fatalf("单账号无需选择时应返回 nil，实际: %+v", users)
	}

	sess, err := c.LoginByPhone(context.Background(), flow, "13800138000", "123456", "")
	if err != nil {
		t.Fatalf("LoginByPhone 失败: %v", err)
	}
	if sess.UID != "777001" || sess.RefreshToken != "rt-sms-001" || sess.State != "st-sms" || sess.AccessToken != "atk-sms" {
		t.Fatalf("返回的 Session 不符预期: %+v", sess)
	}
}

func TestSendPhoneCodeCaptchaAndMultiUserLogin(t *testing.T) {
	sendAttempt := 0
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/openapiv2/oauth.html":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"code":"607","result":{"login_url":"%s/oauth2/authorize.do"}}`, srv.URL)

		case "/oauth2/authorize.do":
			http.SetCookie(w, &http.Cookie{Name: "pt_sms_sid", Value: "sms-sid-02", Path: "/"})
			_, _ = w.Write([]byte(`<form id="authorizeForm"><input type="hidden" name="bizId" value="biz-sms"></form>`))

		case "/oauth2/sendPhoneLoginCode.do":
			ck, err := r.Cookie("pt_sms_sid")
			if err != nil || ck.Value != "sms-sid-02" {
				t.Fatalf("缺少 Cookie: %v", err)
			}
			sendAttempt++
			if sendAttempt == 1 {
				_, _ = w.Write([]byte("2,cap123"))
				return
			}
			q := r.URL.Query()
			if q.Get("phone") != "13800138000" || q.Get("captchaId") != "cap123" || q.Get("captcha") != "ABCD" {
				t.Fatalf("图形验证码重提参数错误: %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte("3,多账号已发送"))

		case "/ptlogin/captcha.do":
			ck, err := r.Cookie("pt_sms_sid")
			if err != nil || ck.Value != "sms-sid-02" {
				t.Fatalf("拉取验证码图片缺少 Cookie: %v", err)
			}
			if r.URL.Query().Get("captchaId") != "cap123" {
				t.Fatalf("captchaId 不匹配: %q", r.URL.Query().Get("captchaId"))
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(testPNGHeader)

		case "/oauth2/getPhoneLoginUsers.do":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":300,"result":[{"uid":111,"username":"u_alpha","nick":"甲"},{"uid":"222","username":"u_beta","nick":"乙"}]}`))

		case "/oauth2/phoneLoginAndAuthorize.do":
			if err := r.ParseForm(); err != nil {
				t.Fatalf("解析表单失败: %v", err)
			}
			if r.Form.Get("username") != "u_beta" || r.Form.Get("phone") != "13800138000" || r.Form.Get("phone_captcha") != "654321" {
				t.Fatalf("多账号登录表单参数不符: %+v", r.Form)
			}
			http.Redirect(w, r, srv.URL+"/openapi/oauth-callback.html?refresh_token=rt-multi-02", http.StatusFound)

		case "/openapi/oauth-callback.html":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":"100","result":{"uid":"222","state":"st-multi","access_token":"atk-multi","nick":"乙","username":"u_beta"}}`))

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := newTestClientForServer(srv)
	flow, err := c.StartSMSFlow(context.Background(), Device{DeviceIdentifier: "pc-test", Udid: "udid-sms-02"})
	if err != nil {
		t.Fatalf("StartSMSFlow 失败: %v", err)
	}

	capCh, err := c.SendPhoneCode(context.Background(), flow, "13800138000", "", "")
	if !errors.Is(err, ErrNeedCaptcha) {
		t.Fatalf("期望返回 ErrNeedCaptcha，实际为: %v", err)
	}
	wantImg := "data:image/png;base64," + base64.StdEncoding.EncodeToString(testPNGHeader)
	if capCh == nil || capCh.CaptchaID != "cap123" || capCh.ImageBase64 != wantImg {
		t.Fatalf("CaptchaChallenge 不符预期: %+v", capCh)
	}

	capCh2, err := c.SendPhoneCode(context.Background(), flow, "13800138000", capCh.CaptchaID, "ABCD")
	if err != nil || capCh2 != nil {
		t.Fatalf("带图码重发短信期望成功，实际 capCh=%+v err=%v", capCh2, err)
	}

	users, err := c.GetPhoneUsers(context.Background(), flow, "13800138000", "654321")
	if err != nil {
		t.Fatalf("GetPhoneUsers 多账号查询失败: %v", err)
	}
	if len(users) != 2 || users[0].Username != "u_alpha" || users[0].UID != "111" ||
		users[1].Username != "u_beta" || users[1].Nick != "乙" || users[1].UID != "222" {
		t.Fatalf("多账号列表不符预期: %+v", users)
	}

	sess, err := c.LoginByPhone(context.Background(), flow, "13800138000", "654321", users[1].Username)
	if err != nil {
		t.Fatalf("LoginByPhone 多账号登录失败: %v", err)
	}
	if sess.UID != "222" || sess.Username != "u_beta" || sess.RefreshToken != "rt-multi-02" {
		t.Fatalf("多账号登录 Session 不符预期: %+v", sess)
	}
}

func TestSendPhoneCodeCaptchaWrongRefreshesAndRejectsNonImage(t *testing.T) {
	var srv *httptest.Server
	captchaHits := 0
	returnHTML := false
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/openapiv2/oauth.html":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(fmt.Sprintf(`{"code":"607","result":{"login_url":"%s/oauth2/authorize.do?client_id=cid"}}`, srv.URL)))
		case "/oauth2/authorize.do":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<form id="authorizeForm"><input type="hidden" name="client_id" value="cid"/></form>`))
		case "/oauth2/sendPhoneLoginCode.do":
			q := r.URL.Query()
			if q.Get("captcha") == "WRONG" {
				_, _ = w.Write([]byte("验证码错误"))
				return
			}
			_, _ = w.Write([]byte("2,cap999"))
		case "/ptlogin/captcha.do":
			captchaHits++
			if returnHTML {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte("<html>blocked</html>"))
				return
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(testPNGHeader)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := newTestClientForServer(srv)
	flow, err := c.StartSMSFlow(context.Background(), Device{DeviceIdentifier: "pc-test", Udid: "udid-sms-03"})
	if err != nil {
		t.Fatalf("StartSMSFlow 失败: %v", err)
	}

	// 输错图码返回“验证码错误”时自动刷新并返回 ErrNeedCaptcha
	capCh, err := c.SendPhoneCode(context.Background(), flow, "13800138000", "cap999", "WRONG")
	if !errors.Is(err, ErrNeedCaptcha) || capCh == nil || capCh.CaptchaID != "cap999" {
		t.Fatalf("输错图码期望自动刷新并返回 ErrNeedCaptcha，实际 capCh=%+v err=%v", capCh, err)
	}

	// 主动刷新换一张
	refreshed, err := c.RefreshPhoneCaptcha(context.Background(), flow, "cap999")
	if err != nil || refreshed == nil || !strings.HasPrefix(refreshed.ImageBase64, "data:image/png;base64,") {
		t.Fatalf("RefreshPhoneCaptcha 失败: cap=%+v err=%v", refreshed, err)
	}
	if captchaHits < 2 {
		t.Fatalf("期望至少拉取 2 次图码，实际 %d", captchaHits)
	}

	// 服务端返回非图片内容时必须报错，不能伪造坏 data URL
	returnHTML = true
	if _, err := c.RefreshPhoneCaptcha(context.Background(), flow, "cap999"); err == nil || !strings.Contains(err.Error(), "不是有效图片") {
		t.Fatalf("非图片响应必须报错，实际 err=%v", err)
	}
}
