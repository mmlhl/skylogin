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
	"encoding/json"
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
	lastAccount := ""
	formErr := ""
	attempt := 0
	var (
		account  string
		password string
		c        *vivosdk.Client
		sess     *vivosdk.Session
	)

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
			Title: "vivo 账号登录",
			Fields: []Field{
				{Name: "account", Label: "手机号 / vivo 账号", Type: "tel", Placeholder: "手机号、邮箱或 vivo 账号", MaxLen: 64, Default: lastAccount},
				{Name: "password", Label: "密码", Type: "password", Placeholder: "vivo 账号密码"},
			},
			Extra: extra,
		})
		if err != nil {
			return Cred{}, err
		}
		attempt++
		account = strings.TrimSpace(ans["account"])
		password = ans["password"]
		lastAccount = account
		formErr = ""
		if account == "" || password == "" {
			formErr = "账号与密码都不能为空"
			p.Phase("waiting", "请输入完整的账号与密码")
			continue
		}

		p.Phase("waiting", "正在登录 vivo 账号…")
		c = VivoClientFor(account)
		var verifyCh *vivosdk.VerifyChallenge
		var captchaCh *vivosdk.CaptchaChallenge
		sess, verifyCh, captchaCh, err = c.LoginByPassword(ctx, account, password, vivosdk.LoginOpts{})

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
				formErr = "未获取到滑块验证结果，请重试"
				p.Phase("waiting", "滑块未完成，请重新登录")
				continue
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
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return Cred{}, err
			}
		}
		if err != nil {
			if ctx.Err() != nil {
				return Cred{}, ctx.Err()
			}
			formErr = err.Error()
			p.Phase("waiting", "登录未通过，请修改账号或密码后重试")
			continue
		}
		if sess == nil || sess.OpenID == "" || sess.VivoToken == "" {
			formErr = "vivo 登录成功但未返回有效会话凭证，请重试"
			p.Phase("waiting", "请重新尝试登录")
			continue
		}
		break
	}

	return vivoFinalizeSubs(ctx, p, c, sess, account, password, KindPassword)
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
	attempt := 0
	seqNo := ""
	sentPhone := ""
	lastPhone := ""
	formErr := ""
	var c *vivosdk.Client

	p.Phase("waiting", "请输入手机号后点击「发送验证码」")
	var sess *vivosdk.Session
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
		ans, err := p.Ask(ctx, Slice{
			Kind:  "form",
			Title: "vivo 手机验证码登录",
			Fields: []Field{
				{Name: "phone", Label: "手机号", Type: "tel", Placeholder: "11 位手机号", MaxLen: 11, Default: lastPhone},
				{Name: "code", Label: "短信验证码", Type: "code", Placeholder: "先点右侧「发送验证码」，再输入收到的数字", MaxLen: 8},
			},
			Extra: extra,
		})
		if err != nil {
			return Cred{}, err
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
			c = VivoClientFor(phone)
			p.Phase("waiting", "正在发送 vivo 登录验证码…")
			newSeq, capCh, serr := c.SendSMSLoginCode(ctx, phone, vivosdk.SMSOpts{})
			for retry := 0; retry < 3 && errors.Is(serr, vivosdk.ErrNeedCaptcha) && capCh != nil; retry++ {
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
				newSeq, capCh, serr = c.SendSMSLoginCode(ctx, phone, vivosdk.SMSOpts{
					SeqNo:      newSeq,
					RiskTicket: strings.TrimSpace(capAns["ticket"]),
					ConstID:    strings.TrimSpace(capAns["constID"]),
				})
			}
			if serr != nil {
				formErr = "发送验证码失败：" + serr.Error()
				p.Phase("waiting", "发送未完成，请直接重试")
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
			formErr = "请填写手机号与收到的短信验证码"
			continue
		}
		if seqNo == "" || phone != sentPhone {
			formErr = "请先点击「发送验证码」获取该手机号对应的短信"
			continue
		}
		if c == nil {
			c = VivoClientFor(phone)
		}
		p.Phase("waiting", "正在校验 vivo 短信验证码…")
		s, lerr := c.LoginBySMS(ctx, phone, seqNo, code)
		if lerr != nil {
			formErr = "验证码登录失败：" + lerr.Error()
			p.Phase("waiting", "请检查验证码后重试")
			continue
		}
		sess = s
		break
	}

	if sess == nil || sess.OpenID == "" || sess.VivoToken == "" {
		return Cred{}, fmt.Errorf("vivo 短信登录成功但未返回有效主会话")
	}

	return vivoFinalizeSubs(ctx, p, c, sess, sentPhone, "", KindSMS)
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

// FormatSubAccountName 将主号标识与子账号昵称组合为易辨识的展示名（如 "199****3859 · 默认账号"），
// 防止不同主号下都叫「默认账号」导致分不清归属；最长保留 24 个字符。
func FormatSubAccountName(masterLabel, subNick string) string {
	m := strings.TrimSpace(masterLabel)
	s := strings.TrimSpace(subNick)
	var out string
	switch {
	case m != "" && s != "":
		if strings.Contains(s, m) {
			out = s
		} else {
			out = m + " · " + s
		}
	case s != "":
		out = s
	default:
		out = m
	}
	runes := []rune(out)
	if len(runes) > 24 {
		return string(runes[:24])
	}
	return out
}

// vivoMasterLabel 提取 vivo 主账号展示名：优先使用游戏中心真实昵称，否则回退为脱敏手机号/账号名。
func vivoMasterLabel(sess *vivosdk.Session, fallbackUser string) string {
	if sess != nil {
		if nick := strings.TrimSpace(sess.Nickname); nick != "" {
			if looksLikePhone(nick) {
				return maskPhone(nick)
			}
			return nick
		}
		if phone := strings.TrimSpace(sess.PhoneNum); phone != "" {
			if looksLikePhone(phone) {
				return maskPhone(phone)
			}
			return phone
		}
	}
	u := strings.TrimSpace(fallbackUser)
	if u == "" {
		return ""
	}
	if looksLikePhone(u) {
		return maskPhone(u)
	}
	return maskVivoTarget(u)
}

func looksLikePhone(s string) bool {
	if len(s) != 11 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s[0] == '1'
}

// parseMultiPickValues 解析多选弹窗返回的 JSON 数组选中值列表。
func parseMultiPickValues(ans map[string]string) []string {
	if raw := strings.TrimSpace(ans["values"]); raw != "" {
		var list []string
		if json.Unmarshal([]byte(raw), &list) == nil {
			out := make([]string, 0, len(list))
			for _, v := range list {
				if s := strings.TrimSpace(v); s != "" {
					out = append(out, s)
				}
			}
			return out
		}
	}
	if v := strings.TrimSpace(ans["value"]); v != "" {
		return []string{v}
	}
	return nil
}

// vivoFinalizeSubs 统一收尾 vivo 账密/短信登录：拉取游戏中心昵称与小号列表，多小号时允许直接多选批量导入。
func vivoFinalizeSubs(ctx context.Context, p Progress, c *vivosdk.Client, sess *vivosdk.Session, savedUser, savedPass string, method Kind) (Cred, error) {
	if sess != nil {
		if gameNick, err := c.GetGameUserNickname(ctx, sess.OpenID, sess.VivoToken); err == nil && strings.TrimSpace(gameNick) != "" {
			sess.Nickname = strings.TrimSpace(gameNick)
		}
	}

	p.Phase("waiting", "正在读取 vivo 游戏小号列表…")
	subs, serr := c.GetSubAccounts(ctx, sess.OpenID, sess.VivoToken)
	if serr != nil {
		return Cred{}, fmt.Errorf("拉取 vivo 小号列表失败：%w", serr)
	}
	if len(subs) == 0 {
		return Cred{}, fmt.Errorf("该 vivo 账号下未找到光遇游戏小号，请先在手机游戏内进服创建一次角色")
	}

	masterLabel := vivoMasterLabel(sess, savedUser)
	selected := subs
	if len(subs) > 1 {
		picked, perr := vivoChooseSubAccounts(ctx, p, subs, masterLabel)
		if perr != nil {
			return Cred{}, perr
		}
		selected = picked
	}

	batch := make([]Cred, 0, len(selected))
	var firstErr error
	for idx, chosen := range selected {
		if chosen.FrozenFlag {
			if firstErr == nil {
				firstErr = fmt.Errorf("所选 vivo 小号（%s）已被冻结", chosen.Nickname)
			}
			continue
		}
		p.Phase("waiting", fmt.Sprintf("正在为所选小号换取登录票据（%d/%d）…", idx+1, len(selected)))
		openToken, uerr := c.UseSubAccount(ctx, sess.OpenID, sess.VivoToken, chosen.SubOpenID)
		if uerr != nil {
			if chosen.OpenToken != "" {
				openToken = chosen.OpenToken
			} else {
				if firstErr == nil {
					firstErr = fmt.Errorf("换取 vivo 小号凭证失败：%w", uerr)
				}
				continue
			}
		}
		subNick := strings.TrimSpace(chosen.Nickname)
		if subNick == "" {
			subNick = chosen.SubOpenID
		}
		displayNick := FormatSubAccountName(masterLabel, subNick)
		if displayNick == "" {
			displayNick = "vivo " + maskPhone(savedUser)
		}
		extra := map[string]string{
			"masterOpenId": sess.OpenID,
			"vivoToken":    sess.VivoToken,
			"savedUser":    savedUser,
			"masterLabel":  masterLabel,
		}
		if savedPass != "" {
			extra["savedPass"] = savedPass
		}
		batch = append(batch, Cred{
			UID:      chosen.SubOpenID,
			Secret:   openToken,
			Nickname: displayNick,
			Method:   method,
			Extra:    extra,
		})
	}
	if len(batch) == 0 {
		if firstErr != nil {
			return Cred{}, firstErr
		}
		return Cred{}, fmt.Errorf("未能获取任何可用 vivo 小号凭证")
	}
	if len(batch) == 1 {
		return batch[0], nil
	}
	out := batch[0]
	out.Batch = batch
	return out, nil
}

// vivoChooseSubAccounts 弹窗让用户从多个 vivo 小号中多选要添加的小号（默认勾选全部未冻结小号）。
func vivoChooseSubAccounts(ctx context.Context, p Progress, subs []vivosdk.SubAccount, masterLabel string) ([]vivosdk.SubAccount, error) {
	opts := make([]Option, 0, len(subs))
	defaultSelected := make([]string, 0, len(subs))
	byID := make(map[string]vivosdk.SubAccount, len(subs))
	for _, s := range subs {
		label := strings.TrimSpace(s.Nickname)
		if label == "" {
			label = s.SubOpenID
		}
		var hints []string
		if s.IsLastLogin {
			hints = append(hints, "最近登录")
		}
		if s.FrozenFlag {
			hints = append(hints, "已冻结")
		}
		opts = append(opts, Option{
			Value:    s.SubOpenID,
			Label:    label,
			Hint:     strings.Join(hints, " · "),
			Disabled: s.FrozenFlag,
		})
		if !s.FrozenFlag {
			defaultSelected = append(defaultSelected, s.SubOpenID)
		}
		byID[s.SubOpenID] = s
	}
	title := "选择要添加的 vivo 小号（可多选）"
	if masterLabel != "" {
		title = fmt.Sprintf("选择要添加的小号（主号 %s）", masterLabel)
	}
	for {
		pick, err := p.Ask(ctx, Slice{
			Kind:    "multi_choice",
			Title:   title,
			Options: opts,
			Extra: map[string]any{
				"defaultSelected": defaultSelected,
				"submitLabel":     "确认添加",
			},
		})
		if err != nil {
			return nil, err
		}
		ids := parseMultiPickValues(pick)
		selected := make([]vivosdk.SubAccount, 0, len(ids))
		seen := make(map[string]bool, len(ids))
		for _, id := range ids {
			if seen[id] {
				continue
			}
			if sub, ok := byID[id]; ok && !sub.FrozenFlag {
				seen[id] = true
				selected = append(selected, sub)
			}
		}
		if len(selected) == 0 {
			p.Phase("waiting", "请至少勾选一个可用的 vivo 小号")
			continue
		}
		return selected, nil
	}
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
