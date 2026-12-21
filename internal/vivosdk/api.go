package vivosdk

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"skylogin/internal/netdns"
)

// 哨兵错误：供调用方通过 errors.Is 区分分支流程。
var (
	// ErrNeedVerify 表示需要完成新设备或账号保护二次验证（短信或邮箱验证码）。
	ErrNeedVerify = errors.New("需要二次验证")
	// ErrNeedCaptcha 表示触发了滑块风控，需要前端完成 VivoCaptcha 验证后重试。
	ErrNeedCaptcha = errors.New("需要滑块验证")
	// ErrTokenExpired 表示主号 vivotoken 已过期或失效（stat=441）。
	ErrTokenExpired = errors.New("vivo token 已过期")
)

// Session 表示主号登录或续期成功后拿到的完整登录态。
type Session struct {
	OpenID    string
	VivoToken string
	SK        string
	UUID      string
	Name      string
	Nickname  string
	PhoneNum  string
	Email     string
}

// VerifyChallenge 表示二次验证（短信/邮箱验证码）所需的挑战上下文。
type VerifyChallenge struct {
	OpenID string
	Stoken string
	Type   string // "0" 表示手机短信验证，"1" 表示邮箱验证
	Target string // 脱敏或完整的手机号 / 邮箱地址
	Stat   string
	Msg    string
}

// CaptchaChallenge 表示滑块风控验证所需的挑战参数。
type CaptchaChallenge struct {
	Stoken    string
	PicURL    string
	SDKURL    string
	Stat      string
	Msg       string
	SDKParams map[string]any
}

// SubAccount 表示联运账号下的单个游戏小号信息。
type SubAccount struct {
	SubOpenID     string
	Nickname      string
	OpenToken     string
	SubRole       string
	SubLevel      string
	LastLoginTime string
	SubID         int64
	IsLastLogin   bool
	FrozenFlag    bool
}

// LoginOpts 是账密登录的可选参数。
//
// 默认 SliderVersionType 为空串，即不提交 sliderVersionType 字段，
// 使新设备优先进入纯 HTTP 短信二次验证流程，而非优先触发滑块。
type LoginOpts struct {
	SliderVersionType string
	Stoken            string
	Ticket            string
	ConstID           string
}

// Client 是 vivo 纯协议认证客户端。
type Client struct {
	BaseURL     string
	JointURL    string
	JointWebURL string
	GameVIPURL  string
	Device      Device
	HTTPClient  *http.Client
}

// New 创建并初始化一个 vivo 协议客户端。
func New(dev Device) *Client {
	if dev == (Device{}) {
		dev = DefaultDevice()
	} else {
		def := DefaultDevice()
		if dev.Model == "" {
			dev.Model = def.Model
		}
		if dev.IMEI == "" {
			dev.IMEI = def.IMEI
		}
		if dev.AndroidVer == "" {
			dev.AndroidVer = def.AndroidVer
		}
	}
	return &Client{
		BaseURL:     UsrsysDomain,
		JointURL:    JointAccountDomain,
		JointWebURL: JointDomain,
		GameVIPURL:  GameVIPDomain,
		Device:      dev,
		HTTPClient:  newVivoHTTPClient(),
	}
}

// newVivoHTTPClient 构造专用于 vivo 认证接口的 HTTP/1.1 短连接客户端：
//   - 禁用 Keep-Alive 复用：避免用户完成滑块/输入验证码耗时十余秒后复用网关已静默断开的半开连接，
//     引发 "net/http: timeout awaiting response headers"；
//   - 新建纯净 Transport 并显式限定 ALPN 为 http/1.1（绝不克隆已启用 h2 的 DefaultTransport，
//     否则 TLSClientConfig.NextProtos 仍会向 usrsys.vivo.com.cn 声明 h2 导致服务端回 HTTP/2 帧而报错）；
//   - 放宽响应头超时至 20s，兼顾短信网关偶发慢响应，同时保留 netdns 的 DNS 兜底。
func newVivoHTTPClient() *http.Client {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DisableKeepAlives:     true,
		ForceAttemptHTTP2:     false,
		TLSNextProto:          map[string]func(string, *tls.Conn) http.RoundTripper{},
		TLSClientConfig:       &tls.Config{NextProtos: []string{"http/1.1"}},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		ExpectContinueTimeout: 2 * time.Second,
	}
	return &http.Client{
		Timeout:   25 * time.Second,
		Transport: netdns.Wrap(tr),
	}
}

// LoginByPassword 使用账号与密码发起账密登录（POST /login/union/main）。
func (c *Client) LoginByPassword(ctx context.Context, account, password string, opts LoginOpts) (*Session, *VerifyChallenge, *CaptchaChallenge, error) {
	params := c.commonParams()
	params["account"] = account
	params["pwd"] = MD5Hex(password)
	params["e"] = "1"
	params["pkgName"] = PkgName
	if opts.SliderVersionType != "" {
		params["sliderVersionType"] = opts.SliderVersionType
	}
	if opts.Stoken != "" {
		params["stoken"] = opts.Stoken
	}
	if opts.Ticket != "" {
		params["ticket"] = opts.Ticket
	}
	if opts.ConstID != "" {
		params["constID"] = opts.ConstID
	}

	var resp authResponse
	if err := c.postForm(ctx, c.BaseURL, "/login/union/main", params, &resp); err != nil {
		return nil, nil, nil, err
	}

	stat := resp.Stat.String()
	switch stat {
	case "200":
		return resp.toSession(""), nil, nil, nil
	case "561", "10301":
		return nil, &VerifyChallenge{
			OpenID: resp.OpenID,
			Stoken: resp.Stoken,
			Type:   "0",
			Target: resp.PhoneNum,
			Stat:   stat,
			Msg:    resp.Msg,
		}, nil, ErrNeedVerify
	case "10302":
		return nil, &VerifyChallenge{
			OpenID: resp.OpenID,
			Stoken: resp.Stoken,
			Type:   "1",
			Target: resp.Email,
			Stat:   stat,
			Msg:    resp.Msg,
		}, nil, ErrNeedVerify
	case "10300", "10303":
		sdkURL, sdkParams := parsePicURL(resp.PicURL)
		return nil, nil, &CaptchaChallenge{
			Stoken:    resp.Stoken,
			PicURL:    resp.PicURL,
			SDKURL:    sdkURL,
			Stat:      stat,
			Msg:       resp.Msg,
			SDKParams: sdkParams,
		}, ErrNeedCaptcha
	default:
		return nil, nil, nil, formatLoginError(stat, resp.Msg)
	}
}

// SendIdentityCode 发送二次验证短信或邮箱验证码（POST /login/union/identity/getcode）。
func (c *Client) SendIdentityCode(ctx context.Context, ch VerifyChallenge) error {
	params := c.commonParams()
	fillChallengeParams(params, ch)

	var resp baseResponse
	if err := c.postForm(ctx, c.BaseURL, "/login/union/identity/getcode", params, &resp); err != nil {
		return err
	}

	stat := resp.Stat.String()
	if stat != "200" {
		return formatAPIError("发送验证码失败", stat, resp.Msg)
	}
	return nil
}

// CheckIdentityCode 校验二次验证码并直接获取完整登录态（POST /login/union/identity/checkcode）。
func (c *Client) CheckIdentityCode(ctx context.Context, ch VerifyChallenge, code string) (*Session, error) {
	params := c.commonParams()
	fillChallengeParams(params, ch)
	params["code"] = code

	var resp authResponse
	if err := c.postForm(ctx, c.BaseURL, "/login/union/identity/checkcode", params, &resp); err != nil {
		return nil, err
	}

	stat := resp.Stat.String()
	if stat != "200" {
		return nil, formatAPIError("校验验证码失败", stat, resp.Msg)
	}
	return resp.toSession(ch.OpenID), nil
}

// ExchangeToken 使用主号 openID 与 vivotoken 校验并刷新登录态（POST /login/token/exchange.do）。
func (c *Client) ExchangeToken(ctx context.Context, openID, vivoToken string) (*Session, error) {
	params := c.commonParams()
	params["openid"] = openID
	params["authtoken"] = vivoToken
	params["writeCookie"] = "0"

	var resp authResponse
	if err := c.postForm(ctx, c.BaseURL, "/login/token/exchange.do", params, &resp); err != nil {
		return nil, err
	}

	stat := resp.Stat.String()
	switch stat {
	case "200":
		sess := resp.toSession(openID)
		if sess.VivoToken == "" {
			sess.VivoToken = vivoToken
		}
		return sess, nil
	case "441":
		if resp.Msg != "" {
			return nil, fmt.Errorf("%w（stat=441）：%s", ErrTokenExpired, resp.Msg)
		}
		return nil, fmt.Errorf("%w（stat=441）", ErrTokenExpired)
	default:
		return nil, formatAPIError("刷新 vivo token 失败", stat, resp.Msg)
	}
}

// GetSubAccounts 拉取主号名下的联运小号列表（POST /union/getSubAccountInfo）。
func (c *Client) GetSubAccounts(ctx context.Context, openID, vivoToken string) ([]SubAccount, error) {
	params := c.commonParams()
	params["vivotoken"] = vivoToken
	params["openid"] = openID
	params["type"] = "5"
	params["pkgName"] = PkgName
	params["requestFrom"] = "0"
	params["hasJointSdk"] = "true"
	params["functionFlag"] = "3"

	var resp subAccountListResponse
	if err := c.postForm(ctx, c.JointURL, "/union/getSubAccountInfo", params, &resp); err != nil {
		return nil, err
	}

	stat := resp.Stat.String()
	if stat != "200" {
		if stat == "441" {
			return nil, fmt.Errorf("%w（stat=441）：%s", ErrTokenExpired, resp.Msg)
		}
		return nil, formatAPIError("获取小号列表失败", stat, resp.Msg)
	}

	out := make([]SubAccount, 0, len(resp.SubInfo))
	for _, item := range resp.SubInfo {
		out = append(out, SubAccount{
			SubOpenID:     item.SubOpenID,
			Nickname:      item.Nickname,
			OpenToken:     item.OpenToken,
			SubRole:       item.SubRole.String(),
			SubLevel:      item.SubLevel.String(),
			LastLoginTime: item.LastLoginTime.String(),
			SubID:         item.SubID.Int64(),
			IsLastLogin:   bool(item.IsLastLogin),
			FrozenFlag:    bool(item.FrozenFlag),
		})
	}
	return out, nil
}

// UseSubAccount 选中指定小号并换取游戏进服所需的 opentoken（POST /union/useSubAccount）。
func (c *Client) UseSubAccount(ctx context.Context, openID, vivoToken, subOpenID string) (string, error) {
	params := c.commonParams()
	params["vivotoken"] = vivoToken
	params["openid"] = openID
	params["subopenid"] = subOpenID
	params["pkgName"] = PkgName
	params["type"] = "5"
	params["requestFrom"] = "0"
	params["hasJointSdk"] = "true"
	params["functionFlag"] = "3"

	var resp useSubAccountResponse
	if err := c.postForm(ctx, c.JointURL, "/union/useSubAccount", params, &resp); err != nil {
		return "", err
	}

	stat := resp.Stat.String()
	if stat != "200" {
		if stat == "441" {
			return "", fmt.Errorf("%w（stat=441）：%s", ErrTokenExpired, resp.Msg)
		}
		return "", formatAPIError("切换小号失败", stat, resp.Msg)
	}
	if resp.OpenToken == "" {
		return "", errors.New("切换小号成功但服务端未返回 opentoken")
	}
	return resp.OpenToken, nil
}

// GetGameUserNickname 查询 vivo 游戏中心真实主号昵称（POST gamevip.vivo.com.cn/api/user/info/query.do）。
// 该接口返回 data.vipInfo.nickname（与网页登录 /h5/union/get 的主号昵称一致），
// 区别于 usrsys 登录接口返回的内部 vid_xxx 或默认 vivo+随机数字。
func (c *Client) GetGameUserNickname(ctx context.Context, openID, vivoToken string) (string, error) {
	if openID == "" || vivoToken == "" {
		return "", errors.New("openid 或 vivotoken 不能为空")
	}
	base := c.GameVIPURL
	if base == "" {
		base = GameVIPDomain
	}
	params := c.commonParams()
	params["pkgName"] = PkgName
	params["openid"] = openID
	params["vivotoken"] = vivoToken
	params["authtoken"] = vivoToken
	params["token"] = vivoToken

	var resp gameVIPUserInfoResponse
	if err := c.postForm(ctx, base, "/api/user/info/query.do", params, &resp); err != nil {
		return "", err
	}
	if resp.Code.String() != "0" && resp.Code.String() != "200" {
		return "", formatAPIError("查询 vivo 游戏中心昵称失败", resp.Code.String(), resp.Msg)
	}
	if resp.Data == nil || resp.Data.VIPInfo == nil {
		return "", nil
	}
	return strings.TrimSpace(resp.Data.VIPInfo.Nickname), nil
}

// commonParams 构造每个请求必带的公共设备与客户端参数。
func (c *Client) commonParams() map[string]string {
	return map[string]string{
		"model":      c.Device.Model,
		"from":       PkgName + "_game",
		"locale":     "zh_CN",
		"verCode":    VerCode,
		"androidVer": c.Device.AndroidVer,
		"imei":       c.Device.IMEI,
		"ec":         c.Device.EC,
		"cloud_game": "1",
	}
}

// fillChallengeParams 将二次验证挑战参数填入请求表单映射。
func fillChallengeParams(params map[string]string, ch VerifyChallenge) {
	params["openid"] = ch.OpenID
	params["stoken"] = ch.Stoken
	params["type"] = ch.Type
	switch ch.Type {
	case "0":
		params["phonenum"] = ch.Target
	case "1":
		params["email"] = ch.Target
	default:
		if ch.Target != "" {
			params["phonenum"] = ch.Target
		}
	}
}

// postForm 对参数计算签名 s，并以 x-www-form-urlencoded POST 发出请求及解析 JSON 响应。
func (c *Client) postForm(ctx context.Context, baseURL, path string, params map[string]string, dst any) error {
	params["s"] = Sign(params)

	form := make(url.Values, len(params))
	for k, v := range params {
		form.Set(k, v)
	}
	encoded := form.Encode()

	endpoint := strings.TrimRight(baseURL, "/") + path
	httpClient := c.HTTPClient
	if httpClient == nil {
		httpClient = newVivoHTTPClient()
	}

	// 非短信下发类接口遇到偶发网络抖动/超时时，重置 DNS 缓存后重连重试一次；
	// 短信下发接口严禁自动重发，避免重复发送验证码。
	maxAttempts := 1
	if path != "/login/verCodeLogin" && path != "/login/union/identity/getcode" {
		maxAttempts = 2
	}

	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(encoded))
		if err != nil {
			return fmt.Errorf("构造请求 %s 失败: %w", path, err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", c.userAgent())

		resp, err := httpClient.Do(req)
		if err != nil {
			netdns.RecoverOnError(err)
			lastErr = fmt.Errorf("请求 %s 失败: %w", path, err)
			if attempt+1 < maxAttempts && ctx.Err() == nil {
				continue
			}
			return lastErr
		}

		body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		resp.Body.Close()
		if err != nil {
			netdns.RecoverOnError(err)
			lastErr = fmt.Errorf("读取 %s 响应失败: %w", path, err)
			if attempt+1 < maxAttempts && ctx.Err() == nil {
				continue
			}
			return lastErr
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("请求 %s 返回异常 HTTP 状态码 %d", path, resp.StatusCode)
		}
		if err := json.Unmarshal(body, dst); err != nil {
			return fmt.Errorf("解析 %s 响应 JSON 失败: %w", path, err)
		}
		return nil
	}
	return lastErr
}

func (c *Client) userAgent() string {
	model := c.Device.Model
	if model == "" {
		model = "V2241A"
	}
	return fmt.Sprintf("Dalvik/2.1.0 (Linux; U; Android 13; %s Build/TP1A.220624.014)", model)
}

// parsePicURL 解析风控响应中的 picUrl JSON 字符串，提取 sdkUrl 与 sdkParams。
func parsePicURL(raw string) (string, map[string]any) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	var pic struct {
		SDKURL    string          `json:"sdkUrl"`
		SDKParams json.RawMessage `json:"sdkParams"`
	}
	if err := json.Unmarshal([]byte(raw), &pic); err != nil {
		return "", nil
	}

	var sdkParams map[string]any
	trimmed := bytes.TrimSpace(pic.SDKParams)
	if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if trimmed[0] == '{' {
			_ = json.Unmarshal(trimmed, &sdkParams)
		} else if trimmed[0] == '"' {
			// 兼容服务端把 sdkParams 序列化成嵌套 JSON 字符串的情况。
			var inner string
			if json.Unmarshal(trimmed, &inner) == nil && strings.TrimSpace(inner) != "" {
				_ = json.Unmarshal([]byte(inner), &sdkParams)
			}
		}
	}
	return pic.SDKURL, sdkParams
}

// formatLoginError 生成账密登录失败错误，若服务端消息提示密码相关错误则保留中文密码提示。
func formatLoginError(stat, msg string) error {
	if strings.Contains(msg, "密码") {
		return fmt.Errorf("账号或密码错误（stat=%s）：%s", stat, msg)
	}
	return formatAPIError("vivo 登录失败", stat, msg)
}

func formatAPIError(prefix, stat, msg string) error {
	if msg == "" {
		return fmt.Errorf("%s（stat=%s）", prefix, stat)
	}
	return fmt.Errorf("%s（stat=%s）：%s", prefix, stat, msg)
}

type baseResponse struct {
	Stat flexString `json:"stat"`
	Msg  string     `json:"msg"`
}

type authResponse struct {
	Stat      flexString `json:"stat"`
	Msg       string     `json:"msg"`
	OpenID    string     `json:"openid"`
	VivoToken string     `json:"vivotoken"`
	AuthToken string     `json:"authtoken"`
	SK        string     `json:"sk"`
	UUID      string     `json:"uuid"`
	Name      string     `json:"name"`
	Nickname  string     `json:"nickname"`
	PhoneNum  string     `json:"phonenum"`
	Email     string     `json:"email"`
	Stoken    string     `json:"stoken"`
	PicURL    string     `json:"picUrl"`
}

func (r authResponse) toSession(fallbackOpenID string) *Session {
	openID := r.OpenID
	if openID == "" {
		openID = fallbackOpenID
	}
	token := r.VivoToken
	if token == "" {
		token = r.AuthToken
	}
	return &Session{
		OpenID:    openID,
		VivoToken: token,
		SK:        r.SK,
		UUID:      r.UUID,
		Name:      r.Name,
		Nickname:  r.Nickname,
		PhoneNum:  r.PhoneNum,
		Email:     r.Email,
	}
}

type subAccountListResponse struct {
	Stat    flexString      `json:"stat"`
	Msg     string          `json:"msg"`
	SubInfo []subAccountDTO `json:"subinfo"`
}

type subAccountDTO struct {
	SubOpenID     string     `json:"subopenid"`
	Nickname      string     `json:"nickname"`
	OpenToken     string     `json:"opentoken"`
	SubRole       flexString `json:"subrole"`
	SubLevel      flexString `json:"sublevel"`
	LastLoginTime flexString `json:"lastlogintime"`
	SubID         flexInt64  `json:"subid"`
	IsLastLogin   flexBool   `json:"islastlogin"`
	FrozenFlag    flexBool   `json:"frozenFlag"`
}

type useSubAccountResponse struct {
	Stat      flexString `json:"stat"`
	Msg       string     `json:"msg"`
	OpenToken string     `json:"opentoken"`
}

type gameVIPUserInfoResponse struct {
	Code flexString `json:"code"`
	Msg  string     `json:"msg"`
	Data *struct {
		VIPInfo *struct {
			UserID   string `json:"userId"`
			Nickname string `json:"nickname"`
		} `json:"vipInfo"`
	} `json:"data"`
}

// flexString 兼容服务端返回 JSON 字符串、数字或 null 的字段。
type flexString string

func (f *flexString) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = ""
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*f = flexString(s)
		return nil
	}
	*f = flexString(trimmed)
	return nil
}

func (f flexString) String() string {
	return string(f)
}

// flexInt64 兼容 subid 在 JSON 中以数字或字符串形式返回的情况。
type flexInt64 int64

func (f *flexInt64) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte(`""`)) {
		*f = 0
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			*f = 0
			return nil
		}
		v, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return err
		}
		*f = flexInt64(v)
		return nil
	}
	var v int64
	if err := json.Unmarshal(trimmed, &v); err != nil {
		return err
	}
	*f = flexInt64(v)
	return nil
}

func (f flexInt64) Int64() int64 {
	return int64(f)
}

// flexBool 兼容 JSON 布尔值、字符串 "true"/"false" 或数字 0/1。
type flexBool bool

func (f *flexBool) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = false
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		b, err := strconv.ParseBool(strings.TrimSpace(s))
		if err != nil {
			*f = s == "1"
			return nil
		}
		*f = flexBool(b)
		return nil
	}
	if bytes.Equal(trimmed, []byte("1")) {
		*f = true
		return nil
	}
	if bytes.Equal(trimmed, []byte("0")) {
		*f = false
		return nil
	}
	var b bool
	if err := json.Unmarshal(trimmed, &b); err != nil {
		return err
	}
	*f = flexBool(b)
	return nil
}
