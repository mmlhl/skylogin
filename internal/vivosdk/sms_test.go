package vivosdk

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newSMSTestClient(t *testing.T, jointWebURL string) *Client {
	t.Helper()
	c := New(DefaultDevice())
	c.JointWebURL = jointWebURL
	return c
}

func TestSendSMSLoginCodeSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/login/verCodeLogin" {
			t.Fatalf("意外路径: %s", r.URL.Path)
		}
		form := verifyRequestForm(t, r)
		if _, hasFuncFlag := form["functionFlag"]; hasFuncFlag {
			t.Fatalf("短信登录请求不应携带 functionFlag")
		}
		if form.Get("requestType") != "1" || form.Get("account") != "13800000000" {
			t.Fatalf("业务参数错误: requestType=%q account=%q", form.Get("requestType"), form.Get("account"))
		}
		if form.Get("areaCode") != "86" || form.Get("countryCode") != "CN" || form.Get("regionCode") != "CN" {
			t.Fatalf("地区参数错误: %v", form)
		}
		if form.Get("detail") != "verify_code_login" || form.Get("platform") != "app" || form.Get("pkgName") != PkgName {
			t.Fatalf("客户端参数错误: %v", form)
		}
		if form.Get("timeStamp") == "" || len(form.Get("nounce")) != 8 {
			t.Fatalf("时间戳或 nounce 格式错误: timeStamp=%q nounce=%q", form.Get("timeStamp"), form.Get("nounce"))
		}
		if form.Get("from") != PkgName+"_game" || form.Get("locale") != "zh_CN" || form.Get("verCode") != VerCode || form.Get("cloud_game") != "1" {
			t.Fatalf("公共设备参数错误: %v", form)
		}

		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 10147,
			"msg":  "code send finish",
			"data": map[string]any{
				"seqNo": "seq-sms-10147",
			},
		})
	}))
	defer srv.Close()

	c := newSMSTestClient(t, srv.URL)
	seqNo, capCh, err := c.SendSMSLoginCode(context.Background(), "13800000000", SMSOpts{})
	if err != nil {
		t.Fatalf("SendSMSLoginCode 期望成功，实际错误: %v", err)
	}
	if capCh != nil {
		t.Fatalf("成功时不应返回 CaptchaChallenge: %+v", capCh)
	}
	if seqNo != "seq-sms-10147" {
		t.Fatalf("seqNo 不匹配: got=%q want=%q", seqNo, "seq-sms-10147")
	}
}

func TestSendSMSLoginCodeCaptchaAndRetry(t *testing.T) {
	attempt := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/login/verCodeLogin" {
			t.Fatalf("意外路径: %s", r.URL.Path)
		}
		form := verifyRequestForm(t, r)
		attempt++
		if attempt == 1 {
			if form.Get("riskTicket") != "" || form.Get("constId") != "" {
				t.Fatalf("首次请求不应携带风控重试参数: %v", form)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 10110,
				"msg":  "需要滑块验证",
				"data": map[string]any{
					"seqNo":  "seq-risk-01",
					"sdkUrl": "https://captcha.vivo.com.cn/dx-captcha/sdk/dingxiang-sdk.js",
					"sdkParams": map[string]any{
						"appId": "fake_app_id",
					},
				},
			})
			return
		}

		if form.Get("seqNo") != "seq-risk-01" || form.Get("riskTicket") != "ticket-ok" || form.Get("constId") != "const-ok" {
			t.Fatalf("滑块重试参数错误: seqNo=%q riskTicket=%q constId=%q", form.Get("seqNo"), form.Get("riskTicket"), form.Get("constId"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 10209,
			"msg":  "发送成功",
			"data": map[string]any{
				"seqNo": "seq-risk-02",
			},
		})
	}))
	defer srv.Close()

	c := newSMSTestClient(t, srv.URL)
	seqNo, capCh, err := c.SendSMSLoginCode(context.Background(), "13800000000", SMSOpts{})
	if !errors.Is(err, ErrNeedCaptcha) {
		t.Fatalf("期望返回 ErrNeedCaptcha，实际为: %v", err)
	}
	if seqNo != "seq-risk-01" {
		t.Fatalf("风控挑战 seqNo 不匹配: got=%q", seqNo)
	}
	if capCh == nil || capCh.Stoken != "seq-risk-01" || capCh.SDKURL == "" || capCh.SDKParams["appId"] != "fake_app_id" {
		t.Fatalf("CaptchaChallenge 内容不符合预期: %+v", capCh)
	}

	seqNo2, capCh2, err := c.SendSMSLoginCode(context.Background(), "13800000000", SMSOpts{
		SeqNo:      capCh.Stoken,
		RiskTicket: "ticket-ok",
		ConstID:    "const-ok",
	})
	if err != nil {
		t.Fatalf("滑块重试期望成功，实际错误: %v", err)
	}
	if capCh2 != nil {
		t.Fatalf("重试成功后不应再返回 CaptchaChallenge")
	}
	if seqNo2 != "seq-risk-02" {
		t.Fatalf("重试后 seqNo 不匹配: got=%q", seqNo2)
	}
}

func TestSendSMSLoginCodeError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		verifyRequestForm(t, r)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 10150,
			"msg":  "发送过于频繁",
		})
	}))
	defer srv.Close()

	c := newSMSTestClient(t, srv.URL)
	_, _, err := c.SendSMSLoginCode(context.Background(), "13800000000", SMSOpts{})
	if err == nil || !strings.Contains(err.Error(), "10150") || !strings.Contains(err.Error(), "发送过于频繁") {
		t.Fatalf("期望包含错误码和提示文案，实际错误: %v", err)
	}
}

func TestLoginBySMSSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/login/verCodeLogin" {
			t.Fatalf("意外路径: %s", r.URL.Path)
		}
		form := verifyRequestForm(t, r)
		if _, hasFuncFlag := form["functionFlag"]; hasFuncFlag {
			t.Fatalf("短信登录请求不应携带 functionFlag")
		}
		if form.Get("requestType") != "2" || form.Get("account") != "13800000000" || form.Get("seqNo") != "seq-sms-10147" || form.Get("smsVerifyCode") != "654321" {
			t.Fatalf("短信校验登录参数错误: %v", form)
		}

		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"msg":  "success",
			"data": map[string]any{
				"openid":    "fake_sms_openid",
				"vivotoken": "fake_sms_vivotoken",
				"sk":        "fake_sms_sk",
				"uuid":      "fake_sms_uuid",
				"phonenum":  "13800000000",
				"nickname":  "短信昵称",
				"email":     "sms@example.com",
			},
		})
	}))
	defer srv.Close()

	c := newSMSTestClient(t, srv.URL)
	sess, err := c.LoginBySMS(context.Background(), "13800000000", "seq-sms-10147", "654321")
	if err != nil {
		t.Fatalf("LoginBySMS 期望成功，实际错误: %v", err)
	}
	if sess == nil || sess.OpenID != "fake_sms_openid" || sess.VivoToken != "fake_sms_vivotoken" ||
		sess.SK != "fake_sms_sk" || sess.UUID != "fake_sms_uuid" || sess.PhoneNum != "13800000000" ||
		sess.Nickname != "短信昵称" || sess.Email != "sms@example.com" {
		t.Fatalf("返回 Session 不匹配: %+v", sess)
	}
}
