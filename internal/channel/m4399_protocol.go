package channel

// 4399 纯 HTTP 协议登录适配（账密 + 微信扫码 + QQ 扫码）。
//
// 协议由 internal/m4399sdk 实现（基于 m.4399api.com/openapiv2/oauth.html →
// ptlogin.4399.com/oauth2/），不依赖 WebView2，也不依赖 4399 游戏盒或原生 .so。
// 三种方式最终统一落到 oauth-callback.html，产出 uid / state / access_token / refresh_token，
// 与现有 m4399.go 的验活/续期链无缝衔接。

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"skylogin/internal/m4399sdk"
)

// M4399DeviceLoader 由 app 层注入，返回持久化在 s4399_device.json 中的设备身份。
var M4399DeviceLoader func() M4399Device

func m4399SDKDevice() m4399sdk.Device {
	var d M4399Device
	if M4399DeviceLoader != nil {
		d = M4399DeviceLoader()
	}
	if d.Udid == "" || d.DeviceIdentifier == "" {
		d = NewM4399Device()
	}
	return m4399sdk.Device{
		DeviceIdentifier: d.DeviceIdentifier,
		Udid:             d.Udid,
	}
}

// m4399Password 4399 纯协议账号密码登录。
type m4399Password struct{}

func (m4399Password) Kind() Kind    { return KindPassword }
func (m4399Password) Label() string { return "账号密码（纯协议）" }
func (m4399Password) Hint() string  { return "直连 4399 协议登录，保存密码后过期可自动重登" }

func (m4399Password) Available(context.Context) (bool, string) { return true, "" }

func (m4399Password) Login(ctx context.Context, p Progress) (Cred, error) {
	lastUser := ""
	formErr := ""
	attempt := 0

	for {
		extra := map[string]any{
			"submitLabel": "登录",
			"attempt":     attempt,
		}
		if formErr != "" {
			extra["error"] = formErr
		}
		ans, err := p.Ask(ctx, Slice{
			Kind:  "form",
			Title: "4399 账号登录",
			Fields: []Field{
				{Name: "username", Label: "4399 账号 / 手机号", Type: "text", Placeholder: "用户名或绑定手机号", MaxLen: 64, Default: lastUser},
				{Name: "password", Label: "密码", Type: "password", Placeholder: "4399 账号密码"},
			},
			Extra: extra,
		})
		if err != nil {
			return Cred{}, err
		}
		attempt++
		username := strings.TrimSpace(ans["username"])
		password := ans["password"]
		lastUser = username
		formErr = ""
		if username == "" || password == "" {
			formErr = "账号与密码都不能为空"
			continue
		}

		p.Phase("waiting", "正在登录 4399 账号…")
		c := m4399sdk.New()
		dev := m4399SDKDevice()
		sess, capCh, err := c.LoginByPassword(ctx, dev, username, password)

		// 若触发图形验证码，向前端展示验证码图片并循环提交
		for errors.Is(err, m4399sdk.ErrNeedCaptcha) && capCh != nil {
			p.Phase("waiting", "请输入图形验证码…")
			capAns, cerr := p.Ask(ctx, Slice{
				Kind:  "form",
				Title: "4399 图形验证码",
				Image: capCh.ImageBase64,
				Fields: []Field{
					{Name: "captcha", Label: "图形验证码", Type: "code", Placeholder: "请输入图中的字符", MaxLen: 12},
				},
				Extra: map[string]any{
					"submitLabel": "提交验证",
				},
			})
			if cerr != nil {
				return Cred{}, cerr
			}
			code := strings.TrimSpace(capAns["captcha"])
			if code == "" {
				continue
			}
			p.Phase("waiting", "正在校验图形验证码…")
			sess, capCh, err = c.SubmitCaptcha(ctx, capCh, username, password, code)
		}
		if err != nil {
			if ctx.Err() != nil {
				return Cred{}, ctx.Err()
			}
			formErr = err.Error()
			p.Phase("waiting", "登录未通过，请检查账号或密码后重试")
			continue
		}
		cred, cerr := m4399CredFrom(sess, KindPassword)
		if cerr != nil {
			formErr = cerr.Error()
			p.Phase("waiting", "请重新尝试登录")
			continue
		}
		cred.Extra["savedUser"] = username
		cred.Extra["savedPass"] = password
		return cred, nil
	}
}

// m4399SMS 4399 纯协议手机验证码登录（sendPhoneLoginCode.do → getPhoneLoginUsers.do → phoneLoginAndAuthorize.do）。
//
// 严格遵守「用户手动点击发送验证码，绝不自动发短信」；
// 发码遇图形验证码（响应 2,<captchaId>）自动弹窗输入后补发；手机号绑定多个 4399 账号时弹窗供选择。
type m4399SMS struct{}

func (m4399SMS) Kind() Kind    { return KindSMS }
func (m4399SMS) Label() string { return "手机验证码（纯协议）" }
func (m4399SMS) Hint() string  { return "输入手机号手动点击发送验证码登录，支持多绑账号选择" }

func (m4399SMS) Available(context.Context) (bool, string) { return true, "" }

func (m4399SMS) Login(ctx context.Context, p Progress) (Cred, error) {
	p.Phase("waiting", "正在准备 4399 短信登录会话…")
	c := m4399sdk.New()
	flow, err := c.StartSMSFlow(ctx, m4399SDKDevice())
	if err != nil {
		return Cred{}, fmt.Errorf("初始化 4399 短信登录失败：%w", err)
	}

	sent := false
	sendNonce := 0
	attempt := 0
	sentPhone := ""
	lastPhone := ""
	formErr := ""
	p.Phase("waiting", "请输入手机号后点击「发送验证码」")

	for {
		extra := map[string]any{
			"canSendCode": true,
			"codeSent":    sent,
			"sendNonce":   sendNonce,
			"attempt":     attempt,
			"submitLabel": "验证码登录",
		}
		if formErr != "" {
			extra["error"] = formErr
		}
		ans, aerr := p.Ask(ctx, Slice{
			Kind:  "form",
			Title: "4399 手机验证码登录",
			Fields: []Field{
				{Name: "phone", Label: "手机号", Type: "tel", Placeholder: "11 位绑定手机号", MaxLen: 11, Default: lastPhone},
				{Name: "code", Label: "短信验证码", Type: "code", Placeholder: "先点右侧「发送验证码」，再输入收到的数字", MaxLen: 8},
			},
			Extra: extra,
		})
		if aerr != nil {
			return Cred{}, aerr
		}

		attempt++
		phone := strings.TrimSpace(ans["phone"])
		if phone != "" {
			lastPhone = phone
		}
		formErr = ""
		if ans["_action"] == "send_code" {
			if phone == "" {
				formErr = "请先输入 11 位手机号再点击发送验证码"
				continue
			}
			p.Phase("waiting", "正在发送 4399 登录验证码…")
			capCh, serr := c.SendPhoneCode(ctx, flow, phone, "", "")
			for errors.Is(serr, m4399sdk.ErrNeedCaptcha) && capCh != nil {
				p.Phase("waiting", "发送短信需要输入图形验证码（看不清可点击图片换一张）…")
				capAns, cerr := p.Ask(ctx, Slice{
					Kind:  "form",
					Title: "4399 图形验证码（用于发送短信）",
					Image: capCh.ImageBase64,
					Fields: []Field{
						{Name: "captcha", Label: "图形验证码", Type: "code", Placeholder: "请输入图中的 4 位字符", MaxLen: 12},
					},
					Extra: map[string]any{
						"submitLabel":       "验证并发送短信",
						"canRefreshCaptcha": true,
					},
				})
				if cerr != nil {
					return Cred{}, cerr
				}
				if capAns["_action"] == "refresh_captcha" {
					p.Phase("waiting", "正在刷新 4399 图形验证码…")
					if refreshed, rerr := c.RefreshPhoneCaptcha(ctx, flow, capCh.CaptchaID); rerr == nil && refreshed != nil {
						capCh = refreshed
					} else if rerr != nil {
						p.Phase("waiting", "刷新图形验证码失败："+rerr.Error())
					}
					continue
				}
				capCode := strings.TrimSpace(capAns["captcha"])
				if capCode == "" {
					p.Phase("waiting", "请输入图中显示的验证码")
					continue
				}
				p.Phase("waiting", "正在校验图形码并发送短信…")
				capCh, serr = c.SendPhoneCode(ctx, flow, phone, capCh.CaptchaID, capCode)
				if errors.Is(serr, m4399sdk.ErrNeedCaptcha) && capCh != nil {
					p.Phase("waiting", "图形验证码有误，已自动刷新，请重新输入")
				}
			}
			if serr != nil {
				formErr = "发送验证码失败：" + serr.Error()
				p.Phase("waiting", "发送未完成，请检查后重试")
				continue
			}
			sentPhone = phone
			sent = true
			sendNonce++
			p.Phase("waiting", fmt.Sprintf("验证码已发送至 %s，请查收后输入", maskPhone(phone)))
			continue
		}

		code := strings.TrimSpace(ans["code"])
		if phone == "" || code == "" {
			formErr = "请填写手机号与收到的短信验证码"
			continue
		}
		if !sent || phone != sentPhone {
			formErr = "请先点击「发送验证码」获取该手机号对应的短信"
			continue
		}

		p.Phase("waiting", "正在查询手机号绑定的 4399 账号…")
		username := ""
		users, uerr := c.GetPhoneUsers(ctx, flow, phone, code)
		if uerr != nil {
			formErr = "查询绑定账号失败：" + uerr.Error()
			p.Phase("waiting", "请检查验证码后重试")
			continue
		}
		if len(users) > 1 {
			opts := make([]Option, 0, len(users))
			for _, u := range users {
				label := strings.TrimSpace(u.Nick)
				if label == "" {
					label = u.Username
				} else if u.Username != "" && u.Username != label {
					label += "（" + u.Username + "）"
				}
				opts = append(opts, Option{Value: u.Username, Label: label})
			}
			pick, perr := p.Ask(ctx, Slice{
				Kind:    "choice",
				Title:   "该手机号绑定了多个 4399 账号，请选择一个",
				Options: opts,
			})
			if perr != nil {
				return Cred{}, perr
			}
			username = pick["value"]
		} else if len(users) == 1 {
			username = users[0].Username
		}

		p.Phase("waiting", "正在完成 4399 短信登录授权…")
		sess, lerr := c.LoginByPhone(ctx, flow, phone, code, username)
		if lerr != nil {
			formErr = "短信登录失败：" + lerr.Error()
			p.Phase("waiting", "请检查验证码后重试")
			continue
		}
		cred, cerr := m4399CredFrom(sess, KindSMS)
		if cerr != nil {
			return Cred{}, cerr
		}
		cred.Extra["savedUser"] = phone
		return cred, nil
	}
}

// M4399SilentReloginByPassword 用已保存的 4399 账密无头静默重登；
// 若遇到图形验证码则直接返回 m4399sdk.ErrNeedCaptcha，不在后台死循环。
func M4399SilentReloginByPassword(ctx context.Context, dev M4399Device, username, password string) (*m4399sdk.Session, error) {
	c := m4399sdk.New()
	sdev := m4399sdk.Device{DeviceIdentifier: dev.DeviceIdentifier, Udid: dev.Udid}
	sess, _, err := c.LoginByPassword(ctx, sdev, username, password)
	if err != nil {
		return nil, err
	}
	return sess, nil
}

// m4399WeChatQR 4399 微信扫码登录（纯 HTTP，走 open.weixin.qq.com/connect/qrconnect）。
type m4399WeChatQR struct{}

func (m4399WeChatQR) Kind() Kind    { return KindQR }
func (m4399WeChatQR) Label() string { return "微信扫码" }
func (m4399WeChatQR) Hint() string  { return "手机微信扫一扫授权登录 4399，无需电脑安装微信" }

func (m4399WeChatQR) Available(context.Context) (bool, string) { return true, "" }

func (m4399WeChatQR) Login(ctx context.Context, p Progress) (Cred, error) {
	p.Phase("waiting", "正在获取 4399 微信登录二维码…")
	c := m4399sdk.New()
	qrSess, err := c.StartWeChatQR(ctx, m4399SDKDevice())
	if err != nil {
		return Cred{}, fmt.Errorf("获取微信二维码失败：%w", err)
	}
	imgBytes, err := decodeDataURLOrBase64(qrSess.ImageBase64)
	if err != nil {
		return Cred{}, fmt.Errorf("解析微信二维码图片失败：%w", err)
	}
	p.QR(imgBytes, "")
	p.Phase("waiting", "请用手机微信扫描二维码并确认授权")

	for {
		status, sess, perr := c.PollWeChatQR(ctx, qrSess)
		if perr != nil {
			if ctx.Err() != nil {
				return Cred{}, ctx.Err()
			}
			return Cred{}, fmt.Errorf("查询微信扫码状态失败：%w", perr)
		}
		switch status {
		case m4399sdk.QRWaiting:
			// 继续长轮询
		case m4399sdk.QRScanned:
			p.Phase("waiting", "已扫码，请在手机微信上点击「确认登录」…")
		case m4399sdk.QRExpired:
			return Cred{}, fmt.Errorf("微信二维码已过期，请重新打开扫码")
		case m4399sdk.QRCancelled:
			return Cred{}, fmt.Errorf("你取消了微信授权登录")
		case m4399sdk.QRConfirmed:
			p.Phase("waiting", "微信授权成功，正在换取 4399 登录凭证…")
			return m4399CredFrom(sess, KindQR)
		}
		select {
		case <-ctx.Done():
			return Cred{}, ctx.Err()
		case <-time.After(1200 * time.Millisecond):
		}
	}
}

// m4399QQQR 4399 QQ 扫码登录（纯 HTTP，走 graph.qq.com + ptlogin2.qq.com）。
type m4399QQQR struct{}

func (m4399QQQR) Kind() Kind    { return KindQR }
func (m4399QQQR) Label() string { return "QQ 扫码" }
func (m4399QQQR) Hint() string  { return "手机 QQ 扫一扫授权登录 4399，无需电脑安装 QQ" }

func (m4399QQQR) Available(context.Context) (bool, string) { return true, "" }

func (m4399QQQR) Login(ctx context.Context, p Progress) (Cred, error) {
	p.Phase("waiting", "正在获取 4399 QQ 登录二维码…")
	c := m4399sdk.New()
	qrSess, err := c.StartQQQR(ctx, m4399SDKDevice())
	if err != nil {
		return Cred{}, fmt.Errorf("获取 QQ 二维码失败：%w", err)
	}
	imgBytes, err := decodeDataURLOrBase64(qrSess.QRBase64)
	if err != nil {
		return Cred{}, fmt.Errorf("解析 QQ 二维码图片失败：%w", err)
	}
	p.QR(imgBytes, "")
	p.Phase("waiting", "请用手机 QQ 扫描二维码并确认授权")

	for {
		status, sess, perr := c.PollQQQR(ctx, qrSess)
		if perr != nil {
			if ctx.Err() != nil {
				return Cred{}, ctx.Err()
			}
			return Cred{}, fmt.Errorf("查询 QQ 扫码状态失败：%w", perr)
		}
		switch status {
		case m4399sdk.QRWaiting:
			// 等待扫码
		case m4399sdk.QRScanned:
			p.Phase("waiting", "已扫码，请在手机 QQ 上点击「确认登录」…")
		case m4399sdk.QRExpired:
			return Cred{}, fmt.Errorf("QQ 二维码已过期，请重新打开扫码")
		case m4399sdk.QRCancelled:
			return Cred{}, fmt.Errorf("你取消了 QQ 授权登录")
		case m4399sdk.QRConfirmed:
			p.Phase("waiting", "QQ 授权成功，正在换取 4399 登录凭证…")
			return m4399CredFrom(sess, KindQR)
		}
		select {
		case <-ctx.Done():
			return Cred{}, ctx.Err()
		case <-time.After(1500 * time.Millisecond):
		}
	}
}

func m4399CredFrom(s *m4399sdk.Session, method Kind) (Cred, error) {
	if s == nil || s.UID == "" || s.State == "" || s.AccessToken == "" {
		return Cred{}, fmt.Errorf("4399 登录成功但凭证材料不完整")
	}
	nick := strings.TrimSpace(s.Nick)
	if nick == "" {
		nick = strings.TrimSpace(s.Username)
	}
	if nick == "" {
		nick = "4399 " + s.UID
	}
	return Cred{
		UID:      s.UID,
		Secret:   s.State,
		Nickname: nick,
		Method:   method,
		Extra: map[string]string{
			"accessToken":  s.AccessToken,
			"refreshToken": s.RefreshToken,
			"username":     s.Username,
		},
	}, nil
}

func decodeDataURLOrBase64(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, ","); i >= 0 && strings.HasPrefix(s, "data:") {
		s = s[i+1:]
	}
	return base64.StdEncoding.DecodeString(s)
}
