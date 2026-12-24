package mpay

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"skylogin/internal/fever"
	"skylogin/internal/netdns"
	"skylogin/internal/profile"
	"skylogin/internal/protocol"
)

// 网易账号的"持久化"靠 MPay token：
//
//	token → create_ticket → AAAA 票（给游戏用，游戏自己兑换）
//
// 每次 login/ticket 都会返回新的 token，所以用完要把新 token 存回去。

// postForm 发一个表单 POST，返回解析后的 JSON。
func (c *Client) postForm(path string, q url.Values, form url.Values) (map[string]any, error) {
	return c.postFormWithRetry(path, q, form, false)
}

func (c *Client) postFormWithRetry(path string, q url.Values, form url.Values, retryOnFallback bool) (map[string]any, error) {
	u := c.Base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	encoded := form.Encode()
	send := func() (*http.Response, error) {
		req, err := http.NewRequest(http.MethodPost, u, strings.NewReader(encoded))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return c.http.Do(req)
	}

	resp, err := send()
	if err != nil {
		if netdns.RecoverOnError(err) && retryOnFallback {
			resp, err = send()
		}
		if err != nil {
			netdns.RecoverOnError(err)
			return nil, err
		}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		// 带上真实路径：排障时要能看出是哪一步被中间设备改写了响应
		return nil, &NotJSONError{Path: path, Body: string(b)}
	}
	if code, ok := out["code"].(float64); ok && code != 0 && code != 200 {
		reason, _ := out["reason"].(string)
		return out, &TicketError{Code: int(code), Reason: reason}
	}
	return out, nil
}

// TicketError 表示 MPay 明确拒绝（带错误码）。
type TicketError struct {
	Code   int
	Reason string
}

func (e *TicketError) Error() string {
	if e.Reason == "" {
		return fmt.Sprintf("MPay 拒绝: %d", e.Code)
	}
	return fmt.Sprintf("MPay 拒绝: %d %s", e.Code, e.Reason)
}

// ExchangeQrCode 用二维码里的 code 直接换登录态。
//
// 这是**游戏自己**扫码走的口（10-24 抓包里光遇本体 14:36:49 调的就是它）：
//
//	POST /mpay/api/users/login/qrcode/exchange_token
//	     encrypt_code=<32 位十六进制>   ← mpay.dll 内部算的，我们只会传明文/猜测值
//
// 参数照抄游戏那次请求。encryptCode 传什么由调用方决定——目前只用于诊断，
// 看服务端对明文 code / 各种哈希的反应。
func (c *Client) ExchangeQrCode(encryptCode, deviceID, longGameID, shortGameID string) (map[string]any, error) {
	form := baseForm(deviceID, longGameID, shortGameID, "a50_sdk_cn", "c4.20.0", "0.0.0.0")
	form.Set("encrypt_code", encryptCode)
	form.Set("opt_fields", "nickname,avatar,realname_status,mobile_bind_status,mask_related_mobile,related_login_status")
	form.Set("transid", newTransID())
	form.Set("uni_transaction_id", newTransID())
	return c.postForm("/mpay/api/users/login/qrcode/exchange_token", nil, form)
}

// baseForm 是 MPay PC 端请求的公共参数。
func baseForm(deviceID, longGameID, shortGameID, appChannel, cv, gv string) url.Values {
	form := url.Values{}
	form.Set("app_channel", appChannel)
	form.Set("app_mode", "2")
	form.Set("app_type", "games")
	form.Set("arch", "win_x64")
	form.Set("cv", cv)
	form.Set("device_id", deviceID)
	form.Set("game_id", longGameID)
	form.Set("gv", gv)
	form.Set("jf_game_id", shortGameID)
	form.Set("mcount_app_key", protocol.Get().MpayKey)
	form.Set("mcount_transaction_id", newUUID()+"-2")
	form.Set("process_id", fmt.Sprint(os.Getpid()))
	form.Set("sv", fever.SystemVersion())
	form.Set("updater_cv", "c1.0.0")
	return form
}

// GetUserInfo 用 token 查一个账号的公开资料（显示名、昵称等）。
//
// 为什么需要它：login/ticket 返回的 user 里不一定带 display_username
// （a50 上下文实测会缺），拿不到就只能退回用户 id，界面上就成了
// "别名是一串 id"。官方启动器自己是用下面这个 GET 取用户资料的，
// 返回里有 display_username / username / account / client_username。
func (c *Client) GetUserInfo(token, userID, deviceID, longGameID, shortGameID string) (map[string]any, error) {
	q := baseForm(deviceID, longGameID, shortGameID, "a50_sdk_cn", "c4.20.0", "0.0.0.0")
	q.Set("bill_pid", shortGameID)
	q.Set("is_outer_browser_open", "1")
	q.Set("opt_fields", "nickname,avatar,realname_status,mobile_bind_status")
	q.Set("realname_status", "1")
	q.Set("token", token)

	path := "/mpay/games/" + longGameID + "/devices/" + deviceID + "/users/" + userID
	out, err := c.get(path, q)
	if err != nil {
		return nil, err
	}
	// 这里必须自己看业务码：get 只负责"是不是 JSON"。
	// token 失效时服务端回的是 {"code":1306,...}，没有 user 字段，
	// 旧代码会退化成"用户资料里没有 user"——上层就看不出这是鉴权失败，
	// 只能一律当成"查不到"，日志里全是含糊的"用户资料查询失败"。
	if code, ok := out["code"].(float64); ok && code != 0 && code != 200 {
		reason, _ := out["reason"].(string)
		return nil, &TicketError{Code: int(code), Reason: reason}
	}
	user, _ := out["user"].(map[string]any)
	if user == nil {
		return nil, fmt.Errorf("用户资料里没有 user: %s", truncate(fmt.Sprint(out), 200))
	}
	return user, nil
}

// RememberLoginForm 组一个 is_remember_account=1 的 login/ticket 表单。
//
// 诊断用：想验证"登录时顺便让服务端记住这个账号"（平台third_party_account
// 返回的那个）能不能靠这一个参数完成。
func RememberLoginForm(ticket, deviceID, longGameID, shortGameID string) url.Values {
	form := baseForm(deviceID, longGameID, shortGameID, "a50_sdk_cn", "c4.20.0", "0.0.0.0")
	form.Set("is_remember_account", "1")
	form.Set("opt_fields", "nickname,avatar,realname_status,mobile_bind_status,mask_related_mobile,related_login_status")
	form.Set("ticket", ticket)
	form.Set("transid", newTransID())
	form.Set("uni_transaction_id", newTransID())
	return form
}

// PostRawForm 发一个表单 POST，返回解析后的 JSON（诊断用，不做业务校验）。
func (c *Client) PostRawForm(path string, form url.Values) (map[string]any, error) {
	return c.postForm(path, nil, form)
}

// DisplayNameOf 从用户资料里挑一个能给人看的账号名。
//
// 优先 display_username（网易自己给的就是脱敏后的手机号/邮箱），
// 再退到 username / account / client_username。
func DisplayNameOf(user map[string]any) string {
	for _, k := range []string{"display_username", "username", "account", "client_username"} {
		if v, _ := user[k].(string); strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// LoginTicket 用一张票换用户信息（含新的 MPay token）。
//
// 参数与游戏自己的请求一致：app_channel=a50_sdk_cn、cv=c4.20.0、gv=0.0.0.0。
func (c *Client) LoginTicket(ticket, deviceID, longGameID, shortGameID string) (map[string]any, error) {
	form := baseForm(deviceID, longGameID, shortGameID, "a50_sdk_cn", "c4.20.0", "0.0.0.0")
	form.Set("is_remember_account", "0")
	form.Set("opt_fields", "nickname,avatar,realname_status,mobile_bind_status,mask_related_mobile,related_login_status")
	form.Set("ticket", ticket)
	form.Set("transid", newTransID())
	form.Set("uni_transaction_id", newTransID())

	out, err := c.postForm("/mpay/api/users/login/ticket", nil, form)
	if err != nil {
		return out, err
	}
	if _, ok := out["user"]; !ok {
		return out, fmt.Errorf("login/ticket 没有返回 user: %s", truncate(fmt.Sprint(out), 200))
	}
	return out, nil
}

// CreateTicket 用 MPay token 现签一张票（AAAA 开头），给游戏兑换用。
//
// 参数必须用**光遇自己**的上下文（a50_sdk_cn + ma75 长 id + c4.20.0 + gv=0.0.0.0）。
// 照抄发烧平台的 a50 参数会 403，因为 token 是在光遇上下文里签发的。
func (c *Client) CreateTicket(token, userID, deviceID string) (string, map[string]any, error) {
	return c.CreateTicketFor(token, userID, deviceID, profile.LongGameID, profile.ShortGameID)
}

// CreateTicketFor 用指定游戏上下文签票。
//
// 为什么需要这个：MPay 的 token 是**按应用绑定**的（token 里带 g_i）。
//   - 扫码登录拿到的 token 属于光遇（aecfs5n2y4aaaakd），要用光遇上下文签票
//   - 网页/平台登录拿到的 token 属于发烧平台（aecglf6ee4aaaarz，a50），
//     用光遇上下文签会被拒（1306 用户登录失效），必须用 a50 上下文
//
// 签出来的票游戏都认（平台自己也是用 a50 票启动光遇的）。
func (c *Client) CreateTicketFor(token, userID, deviceID, longGameID, shortGameID string) (string, map[string]any, error) {
	cv := "c4.20.0"
	// 换票用的 app_channel 跟随客户端的渠道配置，不再写死华为：
	// 渠道服账号用别的渠道名去签会被服务端拒掉。
	form := baseForm(deviceID, longGameID, shortGameID, c.channel(), cv, "0.0.0.0")
	form.Set("bill_pid", shortGameID)
	form.Set("is_outer_browser_open", "1")
	form.Set("token", token)
	form.Set("transid", newTransID())
	form.Set("uni_transaction_id", newTransID())
	if userID != "" {
		form.Set("user_id", userID)
	}

	q := url.Values{}
	q.Set("cv", cv)

	out, err := c.postFormWithRetry("/mpay/api/users/create_ticket", q, form, true)
	if err != nil {
		return "", out, err
	}
	t, _ := out["ticket"].(string)
	if t == "" {
		return "", out, fmt.Errorf("create_ticket 没有返回 ticket: %s", truncate(fmt.Sprint(out), 200))
	}
	return t, out, nil
}

// newUUID 生成 mcount_transaction_id 需要的 UUID 形态。
func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// newTransID 生成 transid：<固定前缀>_<毫秒>_<序号>。
func newTransID() string {
	return fmt.Sprintf("21321A2DD37EFE78212D43A4A02FF362_%d_%d",
		time.Now().UnixMilli(), time.Now().UnixNano()%100000000)
}

// SendSMS 给手机号发登录验证码。
//
// 实测：200 且返回 {}，验证码由网易下发；号码格式不对会返回 400/1330。
func (c *Client) SendSMS(mobile, deviceID string) (map[string]any, error) {
	// 短信登录默认走 a50（发烧平台）上下文：官方平台内的短信登录
	// 就是在 a50 里做的，game_id 用 a50 长 id、jf_game_id 仍为 ma75。
	// SMSGameID 非空时改用指定 game（诊断：验证能否拿到游戏身份凭证）。
	gameID := profile.HostedGameID
	if c.SMSGameID != "" {
		gameID = c.SMSGameID
	}
	form := baseForm(deviceID, gameID, profile.ShortGameID, "a50_sdk_cn", "c4.20.0", "0.0.0.0")
	form.Set("mobile", mobile)
	out, err := c.postForm("/mpay/api/users/login/mobile/get_sms", nil, form)
	if err != nil {
		return out, err
	}
	return out, nil
}

// VerifySMS 校验验证码，成功时返回一张 16 位票据（AAAA…）。
//
// 这张票可以换登录态（FinishSMS / LoginTicket），也能直接交给游戏。
// login_for=1 与发烧平台一致（2026-10-29 抓包）。
func (c *Client) VerifySMS(mobile, code, deviceID string) (string, map[string]any, error) {
	gameID := profile.HostedGameID
	if c.SMSGameID != "" {
		gameID = c.SMSGameID
	}
	form := baseForm(deviceID, gameID, profile.ShortGameID, "a50_sdk_cn", "c4.20.0", "0.0.0.0")
	form.Set("mobile", mobile)
	form.Set("login_for", "1")
	form.Set("smscode", code)
	out, err := c.postForm("/mpay/api/users/login/mobile/verify_sms", nil, form)
	if err != nil {
		return "", out, err
	}
	t, _ := out["ticket"].(string)
	if t == "" {
		return "", out, fmt.Errorf("验证码校验没有返回票据: %s", truncate(fmt.Sprint(out), 200))
	}
	return t, out, nil
}

// FinishSMS 用 verify_sms 返回的一次性票据换**账号级**登录态。
//
// 为什么必须有这个口（2026-10-29 对发烧平台的抓包结论）：
// 同一张票据拿去 login/ticket，换出的是 MPay **会话**（token 里带 lt 登录
// 时间 / od 绑定设备，放一阵就失效）；拿去 mobile/finish，换出的是
// **账号级**凭证（token 里 s=yd_…，无 lt/od）——发烧平台自己存的就是
// 后者，所以平台的登录长期有效而我们的容易过期。
// opt_fields 照抄平台。票据一次性：失败别拿同一张票盲目重试。
// longGameID/shortGameID/appChannel/cv 由调用方给：平台抓包参数与我们的
// SMS 上下文各试一路，哪个通记哪个。
func (c *Client) FinishSMS(ticket, deviceID, longGameID, shortGameID, appChannel, cv string) (map[string]any, error) {
	form := baseForm(deviceID, longGameID, shortGameID, appChannel, cv, "0.0.0.0")
	form.Set("login_for", "1")
	form.Set("opt_fields", "nickname,avatar,realname_status,mobile_bind_status,mask_related_mobile,related_login_status")
	form.Set("ticket", ticket)
	form.Set("transid", newTransID())
	form.Set("uni_transaction_id", newTransID())
	out, err := c.postForm("/mpay/api/users/login/mobile/finish", nil, form)
	if err != nil {
		return out, err
	}
	if _, ok := out["user"]; !ok {
		return out, fmt.Errorf("finish 没有返回 user: %s", truncate(fmt.Sprint(out), 200))
	}
	return out, nil
}
