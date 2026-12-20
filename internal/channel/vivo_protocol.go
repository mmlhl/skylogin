package channel

// vivo 纯协议登录与续期适配（不依赖 WebView2 / Cookie）。
//
// 协议由 internal/vivosdk 实现，这里负责把 Method / Progress 交互契约接上：
//   1. 账密登录（POST usrsys.vivo.com.cn/login/union/main）
//   2. 新设备安全验证（561/10301/10302）：**严禁自动发短信**，必须等用户手动点击「发送验证码」
//   3. 滑块风控兜底（10300/10303）：向前端下发顶象滑块参数，拿到 ticket/constID 后重提
//   4. 原生小号拉取与换票（getSubAccountInfo → useSubAccount → openToken）
//   5. 主会话续期（exchange.do）与无头静默重登（仅 200 直通，绝不自动发验证码）

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"skylogin/internal/device"
	"skylogin/internal/vivosdk"
)

// vivoPassword vivo 纯协议账号密码登录方式。
type vivoPassword struct{}

func (vivoPassword) Kind() Kind    { return KindPassword }
func (vivoPassword) Label() string { return "账号密码（纯协议）" }
func (vivoPassword) Hint() string  { return "直连 vivo 协议登录，支持新设备验证码与多小号自动续期" }

func (vivoPassword) Available(context.Context) (bool, string) { return true, "" }

func (vivoPassword) Login(ctx context.Context, p Progress) (Cred, error) {
	ans, err := p.Ask(ctx, Slice{
		Kind:  "form",
		Title: "vivo 账号登录",
		Fields: []Field{
			{Name: "account", Label: "手机号 / vivo 账号", Type: "tel", Placeholder: "手机号、邮箱或 vivo 账号", MaxLen: 64},
			{Name: "password", Label: "密码", Type: "password", Placeholder: "vivo 账号密码"},
		},
		Extra: map[string]any{
			"submitLabel": "登录",
		},
	})
	if err != nil {
		return Cred{}, err
	}
	account := strings.TrimSpace(ans["account"])
	password := ans["password"]
	if account == "" || password == "" {
		return Cred{}, fmt.Errorf("账号与密码都不能为空")
	}

	p.Phase("waiting", "正在登录 vivo 账号…")
	c := VivoClientFor(account)
	sess, verifyCh, captchaCh, err := c.LoginByPassword(ctx, account, password, vivosdk.LoginOpts{})

	// 分支 A：若风控返回滑块挑战（10300/10303），请前端弹窗完成顶象滑块后重提
	if errors.Is(err, vivosdk.ErrNeedCaptcha) && captchaCh != nil {
		p.Phase("waiting", "需要完成安全滑块验证…")
		capAns, cerr := p.Ask(ctx, Slice{
			Kind:  "captcha_slider",
			Title: "请完成 vivo 安全滑块验证",
			Extra: map[string]any{
				"sdkUrl":    captchaCh.SDKURL,
				"sdkParams": captchaCh.SDKParams,
			},
		})
		if cerr != nil {
			return Cred{}, cerr
		}
		ticket := strings.TrimSpace(capAns["ticket"])
		constID := strings.TrimSpace(capAns["constID"])
		if ticket == "" {
			return Cred{}, fmt.Errorf("未获取到滑块验证结果")
		}
		p.Phase("waiting", "正在提交滑块验证结果…")
		sess, verifyCh, _, err = c.LoginByPassword(ctx, account, password, vivosdk.LoginOpts{
			SliderVersionType: "2",
			Stoken:            captchaCh.Stoken,
			Ticket:            ticket,
			ConstID:           constID,
		})
	}

	// 分支 B：新设备 / 账号保护二次验证（561/10301/10302）
	// 铁律：严禁自动发送验证码，必须先弹出提示并由用户手动点击「发送验证码」按钮！
	if errors.Is(err, vivosdk.ErrNeedVerify) && verifyCh != nil {
		sess, err = vivoRunVerifyLoop(ctx, p, c, *verifyCh)
	}
	if err != nil {
		return Cred{}, err
	}
	if sess == nil || sess.OpenID == "" || sess.VivoToken == "" {
		return Cred{}, fmt.Errorf("vivo 登录成功但未返回有效会话凭证")
	}

	// 拉取同主号下的游戏小号列表
	p.Phase("waiting", "正在读取 vivo 游戏小号列表…")
	subs, serr := c.GetSubAccounts(ctx, sess.OpenID, sess.VivoToken)
	if serr != nil {
		return Cred{}, fmt.Errorf("拉取 vivo 小号列表失败：%w", serr)
	}
	if len(subs) == 0 {
		return Cred{}, fmt.Errorf("该 vivo 账号下未找到光遇游戏小号，请先在手机游戏内进服创建一次角色")
	}

	chosen := subs[0]
	if len(subs) > 1 {
		picked, perr := vivoChooseSubAccount(ctx, p, subs)
		if perr != nil {
			return Cred{}, perr
		}
		chosen = picked
	}
	if chosen.FrozenFlag {
		return Cred{}, fmt.Errorf("所选 vivo 小号（%s）已被冻结", chosen.Nickname)
	}

	p.Phase("waiting", "正在为所选小号换取登录票据…")
	openToken, uerr := c.UseSubAccount(ctx, sess.OpenID, sess.VivoToken, chosen.SubOpenID)
	if uerr != nil {
		if chosen.OpenToken != "" {
			openToken = chosen.OpenToken
		} else {
			return Cred{}, fmt.Errorf("换取 vivo 小号凭证失败：%w", uerr)
		}
	}

	nick := strings.TrimSpace(chosen.Nickname)
	if nick == "" {
		nick = "vivo " + maskPhone(account)
	}
	return Cred{
		UID:      chosen.SubOpenID,
		Secret:   openToken,
		Nickname: nick,
		Method:   KindPassword,
		Extra: map[string]string{
			"masterOpenId": sess.OpenID,
			"vivoToken":    sess.VivoToken,
			"savedUser":    account,
			"savedPass":    password,
		},
	}, nil
}

// vivoSMS vivo 纯协议手机验证码登录方式（POST joint.vivo.com.cn/login/verCodeLogin）。
//
// 严格遵守「先由用户手动点击发送验证码，绝不自动发短信」；
// 若发码遇到 10110 滑块风控，弹出顶象滑块后自动补发；登录成功后走同款小号选择与换票。
type vivoSMS struct{}

func (vivoSMS) Kind() Kind    { return KindSMS }
func (vivoSMS) Label() string { return "手机验证码（纯协议）" }
func (vivoSMS) Hint() string  { return "输入手机号手动点击发送短信登录，支持多小号与主会话自动续期" }

func (vivoSMS) Available(context.Context) (bool, string) { return true, "" }

func (vivoSMS) Login(ctx context.Context, p Progress) (Cred, error) {
	sent := false
	sendNonce := 0
	seqNo := ""
	sentPhone := ""
	var c *vivosdk.Client

	p.Phase("waiting", "请输入手机号后点击「发送验证码」")
	var sess *vivosdk.Session
	for {
		ans, err := p.Ask(ctx, Slice{
			Kind:  "form",
			Title: "vivo 手机验证码登录",
			Fields: []Field{
				{Name: "phone", Label: "手机号", Type: "tel", Placeholder: "11 位手机号", MaxLen: 11},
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

		phone := strings.TrimSpace(ans["phone"])
		if ans["_action"] == "send_code" {
			if phone == "" {
				p.Phase("waiting", "请先输入 11 位手机号再点击发送验证码")
				continue
			}
			c = VivoClientFor(phone)
			p.Phase("waiting", "正在发送 vivo 登录验证码…")
			newSeq, capCh, serr := c.SendSMSLoginCode(ctx, phone, vivosdk.SMSOpts{})
			if errors.Is(serr, vivosdk.ErrNeedCaptcha) && capCh != nil {
				p.Phase("waiting", "发送验证码需要完成安全滑块…")
				capAns, cerr := p.Ask(ctx, Slice{
					Kind:  "captcha_slider",
					Title: "请完成 vivo 安全滑块以发送验证码",
					Extra: map[string]any{
						"sdkUrl":    capCh.SDKURL,
						"sdkParams": capCh.SDKParams,
					},
				})
				if cerr != nil {
					return Cred{}, cerr
				}
				p.Phase("waiting", "滑块验证完成，正在发送验证码…")
				newSeq, _, serr = c.SendSMSLoginCode(ctx, phone, vivosdk.SMSOpts{
					SeqNo:      newSeq,
					RiskTicket: strings.TrimSpace(capAns["ticket"]),
					ConstID:    strings.TrimSpace(capAns["constID"]),
				})
			}
			if serr != nil {
				p.Phase("waiting", "发送验证码失败："+serr.Error())
				continue
			}
			seqNo = newSeq
			sentPhone = phone
			sent = true
			sendNonce++
			p.Phase("waiting", fmt.Sprintf("验证码已发送至 %s，请查收后输入", maskPhone(phone)))
			continue
		}

		code := strings.TrimSpace(ans["code"])
		if phone == "" || code == "" {
			p.Phase("waiting", "请填写手机号与收到的短信验证码")
			continue
		}
		if seqNo == "" || phone != sentPhone {
			p.Phase("waiting", "请先点击「发送验证码」获取该手机号对应的短信")
			continue
		}
		if c == nil {
			c = VivoClientFor(phone)
		}
		p.Phase("waiting", "正在校验 vivo 短信验证码…")
		s, lerr := c.LoginBySMS(ctx, phone, seqNo, code)
		if lerr != nil {
			p.Phase("waiting", "验证码登录失败（"+lerr.Error()+"），请检查后重试")
			continue
		}
		sess = s
		break
	}

	if sess == nil || sess.OpenID == "" || sess.VivoToken == "" {
		return Cred{}, fmt.Errorf("vivo 短信登录成功但未返回有效主会话")
	}

	p.Phase("waiting", "正在读取 vivo 游戏小号列表…")
	subs, serr := c.GetSubAccounts(ctx, sess.OpenID, sess.VivoToken)
	if serr != nil {
		return Cred{}, fmt.Errorf("拉取 vivo 小号列表失败：%w", serr)
	}
	if len(subs) == 0 {
		return Cred{}, fmt.Errorf("该 vivo 账号下未找到光遇游戏小号，请先在手机游戏内进服创建一次角色")
	}
	chosen := subs[0]
	if len(subs) > 1 {
		picked, perr := vivoChooseSubAccount(ctx, p, subs)
		if perr != nil {
			return Cred{}, perr
		}
		chosen = picked
	}
	if chosen.FrozenFlag {
		return Cred{}, fmt.Errorf("所选 vivo 小号（%s）已被冻结", chosen.Nickname)
	}

	p.Phase("waiting", "正在为所选小号换取登录票据…")
	openToken, uerr := c.UseSubAccount(ctx, sess.OpenID, sess.VivoToken, chosen.SubOpenID)
	if uerr != nil {
		if chosen.OpenToken != "" {
			openToken = chosen.OpenToken
		} else {
			return Cred{}, fmt.Errorf("换取 vivo 小号凭证失败：%w", uerr)
		}
	}

	nick := strings.TrimSpace(chosen.Nickname)
	if nick == "" {
		nick = "vivo " + maskPhone(sentPhone)
	}
	return Cred{
		UID:      chosen.SubOpenID,
		Secret:   openToken,
		Nickname: nick,
		Method:   KindSMS,
		Extra: map[string]string{
			"masterOpenId": sess.OpenID,
			"vivoToken":    sess.VivoToken,
			"savedUser":    sentPhone,
		},
	}, nil
}

// vivoRunVerifyLoop 处理新设备短信/邮箱验证交互循环：
// 只有在用户明确点击「发送验证码」(_action="send_code") 时才会调用 SendIdentityCode。
func vivoRunVerifyLoop(ctx context.Context, p Progress, c *vivosdk.Client, ch vivosdk.VerifyChallenge) (*vivosdk.Session, error) {
	targetLabel := maskVivoTarget(ch.Target)
	channelName := "短信"
	if ch.Type == "1" {
		channelName = "邮箱"
	}
	sent := false
	sendNonce := 0
	p.Phase("waiting", fmt.Sprintf("检测到新设备，需要%s验证（%s），请手动点击发送验证码", channelName, targetLabel))

	for {
		tip := fmt.Sprintf("vivo 新设备%s验证（%s）", channelName, targetLabel)
		ans, err := p.Ask(ctx, Slice{
			Kind:  "form",
			Title: tip,
			Fields: []Field{
				{
					Name:        "code",
					Label:       channelName + "验证码",
					Type:        "code",
					Placeholder: "点击上方「发送验证码」后输入收到的数字",
					MaxLen:      8,
				},
			},
			Extra: map[string]any{
				"canSendCode": true,
				"codeSent":    sent,
				"sendNonce":   sendNonce,
				"target":      targetLabel,
				"submitLabel": "确认验证",
			},
		})
		if err != nil {
			return nil, err
		}

		if ans["_action"] == "send_code" {
			p.Phase("waiting", "正在发送验证码…")
			if serr := c.SendIdentityCode(ctx, ch); serr != nil {
				p.Phase("waiting", "发送验证码失败："+serr.Error())
				continue
			}
			sent = true
			sendNonce++
			p.Phase("waiting", fmt.Sprintf("验证码已发送至 %s，请查收后输入", targetLabel))
			continue
		}

		code := strings.TrimSpace(ans["code"])
		if code == "" {
			p.Phase("waiting", "请先点击「发送验证码」，再输入收到的验证码")
			continue
		}
		p.Phase("waiting", "正在校验验证码…")
		sess, cerr := c.CheckIdentityCode(ctx, ch, code)
		if cerr != nil {
			p.Phase("waiting", "验证码校验失败（"+cerr.Error()+"），请重新输入或重新发送")
			continue
		}
		return sess, nil
	}
}

// vivoChooseSubAccount 弹窗让用户从多个 vivo 小号中选一个。
func vivoChooseSubAccount(ctx context.Context, p Progress, subs []vivosdk.SubAccount) (vivosdk.SubAccount, error) {
	opts := make([]Option, 0, len(subs))
	byID := make(map[string]vivosdk.SubAccount, len(subs))
	for _, s := range subs {
		label := strings.TrimSpace(s.Nickname)
		if label == "" {
			label = s.SubOpenID
		}
		if s.IsLastLogin {
			label += "（最近登录）"
		}
		if s.FrozenFlag {
			label += "（已冻结）"
		}
		opts = append(opts, Option{Value: s.SubOpenID, Label: label})
		byID[s.SubOpenID] = s
	}
	pick, err := p.Ask(ctx, Slice{
		Kind:    "choice",
		Title:   "这个 vivo 账号下有多个游戏小号，选一个",
		Options: opts,
	})
	if err != nil {
		return vivosdk.SubAccount{}, err
	}
	sub, ok := byID[pick["value"]]
	if !ok {
		return vivosdk.SubAccount{}, fmt.Errorf("没有选择 vivo 小号")
	}
	return sub, nil
}

// VivoClientFor 按主账号标识（手机号或 masterOpenID）构造绑定持久设备的 vivo 客户端。
func VivoClientFor(accountKey string) *vivosdk.Client {
	dev := vivosdk.DefaultDevice()
	if accountKey != "" {
		if pd, err := device.LoadOrCreateVivo(accountKey); err == nil && pd != nil {
			if pd.Model != "" {
				dev.Model = pd.Model
			}
			if pd.APILevel > 0 {
				dev.AndroidVer = strconv.Itoa(pd.APILevel)
			}
			if pd.AndroidID != "" {
				dev.EC = pd.AndroidID
			}
		}
	}
	return vivosdk.New(dev)
}

// VivoExchangeToken 刷新主账号 vivotoken（同主号下全部小号共享结果）。
func VivoExchangeToken(ctx context.Context, accountKey, masterOpenID, vivoToken string) (*vivosdk.Session, error) {
	return VivoClientFor(accountKey).ExchangeToken(ctx, masterOpenID, vivoToken)
}

// VivoListSubAccounts 拉取同主号下的全部 vivo 游戏小号列表。
func VivoListSubAccounts(ctx context.Context, accountKey, masterOpenID, vivoToken string) ([]vivosdk.SubAccount, error) {
	return VivoClientFor(accountKey).GetSubAccounts(ctx, masterOpenID, vivoToken)
}

// VivoUseSubAccount 为指定小号（subOpenId）换取最新的 openToken。
func VivoUseSubAccount(ctx context.Context, accountKey, masterOpenID, vivoToken, subOpenID string) (string, error) {
	return VivoClientFor(accountKey).UseSubAccount(ctx, masterOpenID, vivoToken, subOpenID)
}

// VivoSilentReloginByPassword 尝试无头静默重登 vivo 主账号：
// 仅当服务端直接返回 stat=200 时成功；若触发短信/滑块验证，直接返回 ErrNeedVerify/ErrNeedCaptcha，
// 绝对不会在后台自动发送短信验证码。
func VivoSilentReloginByPassword(ctx context.Context, account, password string) (*vivosdk.Session, error) {
	sess, _, _, err := VivoClientFor(account).LoginByPassword(ctx, account, password, vivosdk.LoginOpts{})
	if err != nil {
		return nil, err
	}
	return sess, nil
}

func maskVivoTarget(s string) string {
	s = strings.TrimSpace(s)
	if strings.Contains(s, "@") {
		parts := strings.SplitN(s, "@", 2)
		if len(parts[0]) <= 2 {
			return "*@" + parts[1]
		}
		return parts[0][:2] + "***@" + parts[1]
	}
	return maskPhone(s)
}
