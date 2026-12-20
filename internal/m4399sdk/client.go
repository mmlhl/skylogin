// Package m4399sdk 实现 4399 开放平台（m.4399api.com + ptlogin.4399.com/oauth2）纯 HTTP 登录协议。
//
// 支持三种无浏览器登录方式：
//  1. 账密登录（含图形验证码兜底）
//  2. 微信网页扫码登录
//  3. QQ 网页扫码登录
package m4399sdk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"skylogin/internal/netdns"
)

const (
	defaultOAuthURL       = "https://m.4399api.com/openapiv2/oauth.html"
	defaultPtLoginBase    = "https://ptlogin.4399.com"
	defaultWeChatOpenBase = "https://open.weixin.qq.com"
	defaultWeChatPollBase = "https://lp.open.weixin.qq.com"
	defaultQQGraphBase    = "https://graph.qq.com"
	defaultQQPtLoginBase  = "https://ssl.ptlogin2.qq.com"

	defaultSDKVersion      = "3.16.0"
	defaultGameKey         = "114816"
	defaultPackageName     = "com.netease.sky.m4399"
	defaultCanalIdentifier = "4399com"

	defaultTimeout         = 15 * time.Second
	defaultLongPollTimeout = 25 * time.Second

	androidUserAgent = "Mozilla/5.0 (Linux; Android 13; Pixel 7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Mobile Safari/537.36"
	browserUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/142.0.0.0 Safari/537.36"
)

// Device 描述 4399 渠道侧设备标识，与 channel.M4399Device 字段语义一致。
type Device struct {
	DeviceIdentifier string
	Udid             string
}

func (d Device) payload(uid string) map[string]any {
	return map[string]any{
		"DEVICE_IDENTIFIER": d.DeviceIdentifier,
		"PLATFORM_TYPE":     "android",
		"SDK_VERSION":       defaultSDKVersion,
		"GAME_KEY":          defaultGameKey,
		"GAME_VERSION":      "1.0.286",
		"GAME_VERSION_CODE": 286,
		"BID":               defaultPackageName,
		"RUNTIME":           "android",
		"CANAL_IDENTIFIER":  defaultCanalIdentifier,
		"UDID":              d.Udid,
		"DEBUG":             "false",
		"VIP_INFO":          "",
		"TEAM":              0,
		"UID":               uid,
		"SCREEN_RESOLUTION": "1080*1920",
		"DEVICE_MODEL":      "Pixel 7",
		"SYSTEM_VERSION":    "13",
		"NETWORK_TYPE":      "wifi",
	}
}

// Session 表示一次 4399 网页 OAuth 授权成功后拿到的完整登录凭证。
type Session struct {
	UID          string
	State        string
	AccessToken  string
	RefreshToken string
	Nick         string
	Username     string
}

// Client 封装 4399 纯 HTTP OAuth 客户端；各服务端基址均可在测试时覆盖。
type Client struct {
	OAuthURL       string
	PtLoginBase    string
	WeChatOpenBase string
	WeChatPollBase string
	QQGraphBase    string
	QQPtLoginBase  string
	HTTPClient     *http.Client
}

// New 创建带官方默认端点的 4399 客户端。
func New() *Client {
	return &Client{
		OAuthURL:       defaultOAuthURL,
		PtLoginBase:    defaultPtLoginBase,
		WeChatOpenBase: defaultWeChatOpenBase,
		WeChatPollBase: defaultWeChatPollBase,
		QQGraphBase:    defaultQQGraphBase,
		QQPtLoginBase:  defaultQQPtLoginBase,
	}
}

type oauthPage struct {
	LoginURL        string
	AuthorizeFields map[string]string
	ExtLoginFields  map[string]string
}

func (c *Client) httpClient(timeout time.Duration, jar http.CookieJar, followRedirects bool) *http.Client {
	var cl *http.Client
	if c.HTTPClient != nil {
		cloned := *c.HTTPClient
		cl = &cloned
		if timeout > 0 && cl.Timeout == 0 {
			cl.Timeout = timeout
		}
	} else {
		if timeout <= 0 {
			timeout = defaultTimeout
		}
		cl = netdns.NewClient(timeout)
	}
	cl.Jar = jar
	if !followRedirects {
		cl.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
	}
	return cl
}

func (c *Client) oauthEndpoint() string {
	if c.OAuthURL != "" {
		return c.OAuthURL
	}
	return defaultOAuthURL
}

func (c *Client) ptLoginBase() string {
	if c.PtLoginBase != "" {
		return strings.TrimRight(c.PtLoginBase, "/")
	}
	return defaultPtLoginBase
}

func (c *Client) weChatOpenBase() string {
	if c.WeChatOpenBase != "" {
		return strings.TrimRight(c.WeChatOpenBase, "/")
	}
	return defaultWeChatOpenBase
}

func (c *Client) weChatPollBase() string {
	if c.WeChatPollBase != "" {
		return strings.TrimRight(c.WeChatPollBase, "/")
	}
	return defaultWeChatPollBase
}

func (c *Client) qqGraphBase() string {
	if c.QQGraphBase != "" {
		return strings.TrimRight(c.QQGraphBase, "/")
	}
	return defaultQQGraphBase
}

func (c *Client) qqPtLoginBase() string {
	if c.QQPtLoginBase != "" {
		return strings.TrimRight(c.QQPtLoginBase, "/")
	}
	return defaultQQPtLoginBase
}

// startOAuthPage 执行三路登录共用的前置步骤：
// 1. POST oauth.html 申请授权页 login_url；
// 2. GET login_url 并提取 authorizeForm 与 extLoginForm 的隐藏字段。
func (c *Client) startOAuthPage(ctx context.Context, dev Device, jar http.CookieJar) (*oauthPage, error) {
	if jar == nil {
		var err error
		jar, err = cookiejar.New(nil)
		if err != nil {
			return nil, err
		}
	}

	devJSON, err := json.Marshal(dev.payload(""))
	if err != nil {
		return nil, fmt.Errorf("序列化设备参数失败: %w", err)
	}
	form := url.Values{}
	form.Set("top_bar", "1")
	form.Set("device", string(devJSON))

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.oauthEndpoint(), strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
	req.Header.Set("User-Agent", androidUserAgent)

	cl := c.httpClient(defaultTimeout, jar, true)
	resp, err := cl.Do(req)
	if err != nil {
		if c.HTTPClient == nil {
			netdns.RecoverOnError(err)
		}
		return nil, fmt.Errorf("请求 4399 OAuth 入口失败: %w", err)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("读取 4399 OAuth 响应失败: %w", err)
	}

	loginURL, err := extractLoginURL(body)
	if err != nil {
		return nil, err
	}
	loginURL = rewriteURLHost(loginURL, defaultPtLoginBase, c.ptLoginBase())

	pageReq, err := http.NewRequestWithContext(ctx, http.MethodGet, loginURL, nil)
	if err != nil {
		return nil, err
	}
	pageReq.Header.Set("User-Agent", browserUserAgent)
	pageReq.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")

	pageResp, err := cl.Do(pageReq)
	if err != nil {
		if c.HTTPClient == nil {
			netdns.RecoverOnError(err)
		}
		return nil, fmt.Errorf("打开 4399 授权登录页失败: %w", err)
	}
	pageBody, err := io.ReadAll(io.LimitReader(pageResp.Body, 2<<20))
	pageResp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("读取 4399 授权登录页失败: %w", err)
	}
	if pageResp.StatusCode >= 400 {
		return nil, fmt.Errorf("4399 授权登录页返回异常状态 HTTP %d", pageResp.StatusCode)
	}

	finalLoginURL := loginURL
	if pageResp.Request != nil && pageResp.Request.URL != nil {
		finalLoginURL = pageResp.Request.URL.String()
	}

	htmlText := string(pageBody)
	authFields := parseFormHiddenByAttr(htmlText, "id", "authorizeForm")
	extFields := parseFormHiddenByAttr(htmlText, "name", "extLoginForm")

	return &oauthPage{
		LoginURL:        finalLoginURL,
		AuthorizeFields: authFields,
		ExtLoginFields:  extFields,
	}, nil
}

func extractLoginURL(body []byte) (string, error) {
	out, err := decodeJSONMap(body)
	if err != nil {
		return "", fmt.Errorf("解析 4399 OAuth 响应失败: %w", err)
	}
	code := anyToString(out["code"])
	if code != "607" {
		return "", fmt.Errorf("4399 授权接口未返回登录页（code=%s）", code)
	}
	res, _ := out["result"].(map[string]any)
	loginURL := anyToString(res["login_url"])
	if loginURL == "" {
		loginURL = anyToString(res["login_url_backup"])
	}
	if loginURL == "" {
		return "", errors.New("4399 授权接口返回里没有 login_url")
	}
	return loginURL, nil
}

// parseCallback 从 oauth-callback.html 的最终 URL query 与正文 JSON 提取凭证。
func parseCallback(finalURL string, body []byte) (*Session, error) {
	refreshToken := ""
	if u, err := url.Parse(finalURL); err == nil {
		refreshToken = u.Query().Get("refresh_token")
	}

	out, err := decodeJSONMap(body)
	if err != nil {
		return nil, fmt.Errorf("解析回调响应 JSON 失败: %w", err)
	}
	code := anyToString(out["code"])
	if code != "100" && code != "200" {
		msg := anyToString(out["message"])
		if msg == "" {
			msg = anyToString(out["msg"])
		}
		if msg != "" {
			return nil, fmt.Errorf("4399 回调返回失败（code=%s: %s）", code, msg)
		}
		return nil, fmt.Errorf("4399 回调返回失败（code=%s）", code)
	}

	res, ok := out["result"].(map[string]any)
	if !ok {
		return nil, errors.New("4399 回调响应缺少 result 字段")
	}

	sess := &Session{
		UID:          anyToString(res["uid"]),
		State:        anyToString(res["state"]),
		AccessToken:  anyToString(res["access_token"]),
		RefreshToken: refreshToken,
		Nick:         anyToString(res["nick"]),
		Username:     anyToString(res["username"]),
	}
	if sess.UID == "" || sess.State == "" || sess.AccessToken == "" {
		return nil, errors.New("4399 回调凭证不完整（缺少 uid、state 或 access_token）")
	}
	return sess, nil
}

func decodeJSONMap(body []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimSpace(body)))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func anyToString(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case int64:
		return strconv.FormatInt(x, 10)
	case int:
		return strconv.Itoa(x)
	default:
		return ""
	}
}

var (
	reFormBlock = regexp.MustCompile(`(?is)<form\b([^>]*)>(.*?)</form>`)
	reInputTag  = regexp.MustCompile(`(?is)<input\b([^>]*)>`)
	reHTMLAttr  = regexp.MustCompile(`(?is)([a-zA-Z_:][-a-zA-Z0-9_:.]*)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>` + "`" + `]+)))?`)
)

func parseHTMLAttrs(attrText string) map[string]string {
	attrs := make(map[string]string)
	matches := reHTMLAttr.FindAllStringSubmatch(attrText, -1)
	for _, m := range matches {
		key := strings.ToLower(m[1])
		val := m[2]
		if val == "" && m[3] != "" {
			val = m[3]
		} else if val == "" && m[4] != "" {
			val = m[4]
		}
		attrs[key] = html.UnescapeString(val)
	}
	return attrs
}

// parseFormHiddenByAttr 提取指定属性匹配（如 id="authorizeForm"）表单内的全部 hidden 输入框。
func parseFormHiddenByAttr(htmlText, attrName, attrVal string) map[string]string {
	fields := make(map[string]string)
	forms := reFormBlock.FindAllStringSubmatch(htmlText, -1)
	for _, f := range forms {
		fAttrs := parseHTMLAttrs(f[1])
		if !strings.EqualFold(fAttrs[strings.ToLower(attrName)], attrVal) {
			continue
		}
		inputs := reInputTag.FindAllStringSubmatch(f[2], -1)
		for _, inp := range inputs {
			iAttrs := parseHTMLAttrs(inp[1])
			if !strings.EqualFold(iAttrs["type"], "hidden") {
				continue
			}
			name := iAttrs["name"]
			if name == "" {
				continue
			}
			fields[name] = iAttrs["value"]
		}
		break
	}
	return fields
}

// rewriteURLHost 在测试覆盖了官方基址时，把匹配默认域名的跳转地址改写到自定义基址。
func rewriteURLHost(rawURL, defaultBase, overrideBase string) string {
	if overrideBase == "" || strings.TrimRight(overrideBase, "/") == strings.TrimRight(defaultBase, "/") {
		return rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	defU, err := url.Parse(defaultBase)
	if err != nil {
		return rawURL
	}
	ovU, err := url.Parse(overrideBase)
	if err != nil {
		return rawURL
	}
	if strings.EqualFold(u.Host, defU.Host) {
		u.Scheme = ovU.Scheme
		u.Host = ovU.Host
		if ovU.Path != "" && ovU.Path != "/" {
			u.Path = strings.TrimRight(ovU.Path, "/") + "/" + strings.TrimLeft(u.Path, "/")
		}
		return u.String()
	}
	return rawURL
}

func resolveLocation(baseRaw, location string) (string, error) {
	baseU, err := url.Parse(baseRaw)
	if err != nil {
		return "", err
	}
	locU, err := url.Parse(location)
	if err != nil {
		return "", err
	}
	return baseU.ResolveReference(locU).String(), nil
}

func detectImageMIME(contentType string, data []byte, fallback string) string {
	if contentType != "" {
		ct := strings.TrimSpace(strings.Split(contentType, ";")[0])
		if strings.HasPrefix(strings.ToLower(ct), "image/") {
			return strings.ToLower(ct)
		}
	}
	if len(data) > 0 {
		detected := http.DetectContentType(data)
		if strings.HasPrefix(detected, "image/") {
			return detected
		}
	}
	return fallback
}

func cloneStringMap(src map[string]string) map[string]string {
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}
