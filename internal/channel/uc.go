package channel

// 九游（UC）：手机号 + 密码、手机号 + 验证码，都是纯 Go 协议直连，不开窗。
//
// 协议细节见 .ai/10。这里只做三件事：
//
//	1. 问用户要手机号（密码方式再要一个密码）
//	2. 调 ucsdk 登录；号下有多个游戏账号时再问一次选哪个
//	3. 把 sid 包成 Cred 交出去
//
// 落库、uni_sauth 校验、续期都由 app 层统一做，这里不碰。
//
// 安全：密码只在函数栈上停留，不进日志、不进 Cred、不落库。
//
// 设备：每个账号第一次登录时随机分配一台真机并落盘（见 device.ucprofile.go），
// 之后一直用它——服务端看到的始终是同一台手机，和真人换机不是一回事。

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"skylogin/internal/device"
	"skylogin/internal/ucsdk"
)

// ucPassword 九游手机号 + 密码登录。
type ucPassword struct{}

func (ucPassword) Kind() Kind    { return KindPassword }
func (ucPassword) Label() string { return "手机号 + 密码" }
func (ucPassword) Hint() string  { return "直接用九游账号密码登录，不用开窗" }

func (ucPassword) Available(context.Context) (bool, string) { return true, "" }

func (ucPassword) Login(ctx context.Context, p Progress) (Cred, error) {
	ans, err := p.Ask(ctx, Slice{
		Kind:  "form",
		Title: "九游账号登录",
		Fields: []Field{
			{Name: "mobile", Label: "手机号", Type: "tel", Placeholder: "11 位手机号", MaxLen: 11},
			{Name: "password", Label: "密码", Type: "password", Placeholder: "九游账号密码"},
		},
	})
	if err != nil {
		return Cred{}, err
	}
	mobile := strings.TrimSpace(ans["mobile"])
	password := ans["password"]
	if mobile == "" || password == "" {
		return Cred{}, fmt.Errorf("手机号与密码都不能为空")
	}

	p.Phase("waiting", "正在登录九游…")
	c := ucClientFor(mobile)
	s, accounts, err := c.LoginByPassword(mobile, password, "86", "", "")

	// 214：该手机号下有游戏账号列表，必须带 serviceTicket + accountId 重发
	if errors.Is(err, ucsdk.ErrNeedAccountChoice) {
		ticket := ""
		if s != nil {
			ticket = s.ServiceTicket
		}
		accountID, aerr := ucChooseAccount(ctx, p, accounts)
		if aerr != nil {
			return Cred{}, aerr
		}
		p.Phase("waiting", "正在登录所选账号…")
		s, _, err = c.LoginByPassword(mobile, password, "86", ticket, accountID)
	}
	cred, cerr := ucCredFrom(s, err, KindPassword, mobile)
	if cerr != nil {
		return Cred{}, cerr
	}
	// 仅在内存里把账号密码带给 app 层加密落盘（DPAPI），不进日志
	cred.Extra["savedUser"] = mobile
	cred.Extra["savedPass"] = password
	return cred, nil
}

// UCReloginByPassword 用已保存的手机号和密码无头重登九游指定游戏账号。
func UCReloginByPassword(mobile, password, accountID string) (*ucsdk.Session, error) {
	c := ucClientFor(mobile)
	s, _, err := c.LoginByPassword(mobile, password, "86", "", accountID)
	if errors.Is(err, ucsdk.ErrNeedAccountChoice) {
		if accountID == "" {
			return nil, err
		}
		ticket := ""
		if s != nil {
			ticket = s.ServiceTicket
		}
		s, _, err = c.LoginByPassword(mobile, password, "86", ticket, accountID)
	}
	return s, err
}

// UCClientFor 取该账号绑定的设备，造一个客户端（供 app 层 12h 续期复用同一设备画像）。
func UCClientFor(mobile string) *ucsdk.Client {
	return ucClientFor(mobile)
}

// UCListSubAccounts 用已保存的手机号和密码向九游拉取同主号下的全部子账号列表。
//
// 返回值：
//   - accounts：该手机号下的全部游戏子账号（单号时也封装为长度 1 的列表）
//   - ticket：若服务端返回 214 多账号选择，附带 serviceTicket 供立即切号登录使用
//   - single：若该号仅有一个游戏账号并直接登录成功，附带本次拿到的会话
func UCListSubAccounts(mobile, password string) (accounts []ucsdk.Account, ticket string, single *ucsdk.Session, err error) {
	c := ucClientFor(mobile)
	s, list, lerr := c.LoginByPassword(mobile, password, "86", "", "")
	if errors.Is(lerr, ucsdk.ErrNeedAccountChoice) {
		if s != nil {
			ticket = s.ServiceTicket
		}
		return list, ticket, nil, nil
	}
	if lerr != nil {
		return nil, "", nil, lerr
	}
	if s == nil {
		return nil, "", nil, fmt.Errorf("九游登录未返回会话信息")
	}
	acc := s.Account
	if acc.AccountID == "" {
		acc.AccountID = s.AccountID
	}
	return []ucsdk.Account{acc}, "", s, nil
}

// UCLoginSubAccount 用手机号、密码（及可选的 serviceTicket）登录指定的九游子账号。
func UCLoginSubAccount(mobile, password, ticket, accountID string) (*ucsdk.Session, error) {
	c := ucClientFor(mobile)
	s, _, err := c.LoginByPassword(mobile, password, "86", ticket, accountID)
	if errors.Is(err, ucsdk.ErrNeedAccountChoice) {
		if accountID == "" {
			return nil, err
		}
		tk := ""
		if s != nil {
			tk = s.ServiceTicket
		}
		s, _, err = c.LoginByPassword(mobile, password, "86", tk, accountID)
	}
	return s, err
}

// ucSMS 九游手机号 + 短信验证码登录。
//
// 与密码方式共用同一套收尾（选账号、组 Cred），区别只在拿凭证的两步：
// 先 sendSmsCode，再 loginBySmsCode。
type ucSMS struct{}

func (ucSMS) Kind() Kind    { return KindSMS }
func (ucSMS) Label() string { return "手机号 + 验证码" }
func (ucSMS) Hint() string  { return "发一条短信验证码登录，不用开窗" }

func (ucSMS) Available(context.Context) (bool, string) { return true, "" }

func (ucSMS) Login(ctx context.Context, p Progress) (Cred, error) {
	sent := false
	sendNonce := 0
	sentMobile := ""
	var c *ucsdk.Client

	p.Phase("waiting", "请输入手机号后点击「发送验证码」")
	for {
		ans, err := p.Ask(ctx, Slice{
			Kind:  "form",
			Title: "九游手机验证码登录",
			Fields: []Field{
				{Name: "mobile", Label: "手机号", Type: "tel", Placeholder: "11 位手机号", MaxLen: 11},
				{Name: "code", Label: "短信验证码", Type: "code", Placeholder: "先点右侧「发送验证码」，再输入收到的数字", MaxLen: 8},
			},
			Extra: map[string]any{
				"canSendCode": true,
				"codeSent":    sent,
				"sendNonce":   sendNonce,
				"submitLabel": "验证码登录",
			},
		})
		if err != nil {
			return Cred{}, err
		}

		mobile := strings.TrimSpace(ans["mobile"])
		if ans["_action"] == "send_code" {
			if mobile == "" {
				p.Phase("waiting", "请先输入 11 位手机号再点击发送验证码")
				continue
			}
			c = ucClientFor(mobile)
			p.Phase("waiting", "正在发送九游登录验证码…")
			if serr := c.SendSmsCode(mobile, "86"); serr != nil {
				p.Phase("waiting", "发送验证码失败："+serr.Error())
				continue
			}
			sentMobile = mobile
			sent = true
			sendNonce++
			p.Phase("waiting", fmt.Sprintf("验证码已发送至 %s，请查收后输入", maskPhone(mobile)))
			continue
		}

		code := strings.TrimSpace(ans["code"])
		if mobile == "" || code == "" {
			p.Phase("waiting", "请填写手机号与收到的短信验证码")
			continue
		}
		if !sent || mobile != sentMobile {
			p.Phase("waiting", "请先点击「发送验证码」获取该手机号对应的短信")
			continue
		}
		if c == nil {
			c = ucClientFor(mobile)
		}
		p.Phase("waiting", "正在校验验证码…")
		s, accounts, lerr := c.LoginBySms(mobile, "86", code, "", "")
		if errors.Is(lerr, ucsdk.ErrNeedAccountChoice) {
			ticket := ""
			if s != nil {
				ticket = s.ServiceTicket
			}
			accountID, aerr := ucChooseAccount(ctx, p, accounts)
			if aerr != nil {
				return Cred{}, aerr
			}
			p.Phase("waiting", "正在登录所选账号…")
			s, _, lerr = c.LoginBySms(mobile, "86", code, ticket, accountID)
		}
		if lerr != nil {
			p.Phase("waiting", "验证码登录失败（"+lerr.Error()+"），请检查后重试")
			continue
		}
		cred, cerr := ucCredFrom(s, nil, KindSMS, mobile)
		if cerr != nil {
			return Cred{}, cerr
		}
		cred.Extra["savedUser"] = mobile
		return cred, nil
	}
}

// ucClientFor 取该账号绑定的设备，造一个客户端。
//
// 设备取不到也要能登录（只是这次用随机设备），所以错误不外抛。
func ucClientFor(mobile string) *ucsdk.Client {
	c := ucsdk.New(ucsdk.SkyGame())
	if d, err := device.LoadOrCreateUC(mobile); err == nil && d != nil {
		c.SetDevice(*d)
	}
	return c
}

// ucChooseAccount 让用户从多账号列表里选一个，返回 accountId。
func ucChooseAccount(ctx context.Context, p Progress, accounts []ucsdk.Account) (string, error) {
	if len(accounts) == 0 {
		return "", fmt.Errorf("服务端要求选账号，但没给账号列表")
	}
	opts := make([]Option, 0, len(accounts))
	for _, a := range accounts {
		label := a.Remark
		if label == "" {
			label = a.AccountID
		}
		opts = append(opts, Option{Value: a.AccountID, Label: label})
	}
	pick, err := p.Ask(ctx, Slice{
		Kind:    "choice",
		Title:   "这个号下有多个游戏账号，选一个",
		Options: opts,
	})
	if err != nil {
		return "", err
	}
	accountID := pick["value"]
	if accountID == "" {
		return "", fmt.Errorf("没有选择游戏账号")
	}
	return accountID, nil
}

// ucCredFrom 把登录结果收尾：错误原样抛，成功则包成 Cred。
//
// 密码和验证码两条链路的收尾完全一样，所以合到一处，避免一边改了另一边漏改。
func ucCredFrom(s *ucsdk.Session, err error, method Kind, mobile string) (Cred, error) {
	if err != nil {
		return Cred{}, err
	}
	if s == nil || s.SID == "" {
		return Cred{}, fmt.Errorf("登录成功但没拿到 sid")
	}
	nick := s.Account.Remark
	if nick == "" {
		nick = maskPhone(mobile)
	}
	return Cred{
		// 九游在 uni_sauth 里的 sdkuid 固定是 "0"（见 .ai/10 第 10 节映射表）
		UID:      "0",
		Secret:   s.SID,
		Nickname: nick,
		Method:   method,
		Extra: map[string]string{
			"accountId":    s.AccountID,
			"refreshToken": s.RefreshToken,
		},
	}, nil
}

// maskPhone 把手机号中间四位打码，用作没有昵称时的账号显示名。
func maskPhone(s string) string {
	if len(s) < 7 {
		return s
	}
	return s[:3] + "****" + s[len(s)-4:]
}
