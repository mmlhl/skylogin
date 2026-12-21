package m4399sdk

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"time"

	"skylogin/internal/netdns"
)

// PhoneUser 表示手机号在 4399 绑定的单个候选账号信息。
type PhoneUser struct {
	Username string
	Nick     string
	UID      string
}

// SMSFlow 保存一次 4399 手机短信验证码登录流程的页面表单与 Cookie 会话。
type SMSFlow struct {
	LoginURL string
	Fields   map[string]string
	jar      http.CookieJar
}

// StartSMSFlow 初始化 4399 短信验证码登录流程，拉取 OAuth 授权页并提取表单隐藏域。
func (c *Client) StartSMSFlow(ctx context.Context, dev Device) (*SMSFlow, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}

	page, err := c.startOAuthPage(ctx, dev, jar)
	if err != nil {
		return nil, err
	}

	return &SMSFlow{
		LoginURL: page.LoginURL,
		Fields:   cloneStringMap(page.AuthorizeFields),
		jar:      jar,
	}, nil
}

// SendPhoneCode 发送手机登录短信验证码。
// 若触发图形验证码风控（响应前缀为 "2,<captchaId>"），抓取验证码图片并返回 CaptchaChallenge 与 ErrNeedCaptcha。
func (c *Client) SendPhoneCode(ctx context.Context, flow *SMSFlow, phone, captchaID, captchaCode string) (*CaptchaChallenge, error) {
	if flow == nil || flow.jar == nil {
		return nil, errors.New("短信登录会话无效")
	}
	phone = strings.TrimSpace(phone)
	if phone == "" {
		return nil, errors.New("手机号不能为空")
	}

	q := url.Values{}
	q.Set("phone", phone)
	if id := strings.TrimSpace(captchaID); id != "" {
		q.Set("captchaId", id)
	}
	if code := strings.TrimSpace(captchaCode); code != "" {
		q.Set("captcha", code)
	}

	sendURL := c.ptLoginBase() + "/oauth2/sendPhoneLoginCode.do?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sendURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", browserUserAgent)
	if flow.LoginURL != "" {
		req.Header.Set("Referer", flow.LoginURL)
	}

	cl := c.httpClient(defaultTimeout, flow.jar, true)
	resp, err := cl.Do(req)
	if err != nil {
		if c.HTTPClient == nil {
			netdns.RecoverOnError(err)
		}
		return nil, fmt.Errorf("请求发送 4399 短信验证码失败: %w", err)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("读取 4399 短信发送响应失败: %w", err)
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("4399 发送短信验证码返回异常状态 HTTP %d", resp.StatusCode)
	}

	txt := strings.TrimSpace(string(body))
	parts := strings.Split(txt, ",")
	flag := strings.TrimSpace(parts[0])
	switch flag {
	case "1", "3", "4":
		return nil, nil
	case "2":
		capID := ""
		if len(parts) > 1 {
			capID = strings.TrimSpace(parts[1])
		}
		if capID == "" {
			return nil, errors.New("4399 短信发送触发图形验证码，但未返回 captchaId")
		}
		imgBase64, err := c.fetchPhoneCaptchaImage(ctx, cl, flow.LoginURL, capID, false)
		if err != nil {
			return nil, err
		}
		return &CaptchaChallenge{
			CaptchaID:   capID,
			ImageBase64: imgBase64,
			LoginURL:    flow.LoginURL,
			Fields:      cloneStringMap(flow.Fields),
			jar:         flow.jar,
		}, ErrNeedCaptcha
	default:
		if txt == "" {
			return nil, errors.New("发送 4399 短信验证码失败：服务端返回空响应")
		}
		// 4399 官方 oauthValidation.js：输错图形验证码时服务端返回“验证码错误”，
		// 原 captchaId 仍有效，需附带防缓存参数刷新图片后重新提交。
		if strings.Contains(txt, "验证码错误") && strings.TrimSpace(captchaID) != "" {
			capID := strings.TrimSpace(captchaID)
			imgBase64, err := c.fetchPhoneCaptchaImage(ctx, cl, flow.LoginURL, capID, true)
			if err == nil {
				return &CaptchaChallenge{
					CaptchaID:   capID,
					ImageBase64: imgBase64,
					LoginURL:    flow.LoginURL,
					Fields:      cloneStringMap(flow.Fields),
					jar:         flow.jar,
				}, ErrNeedCaptcha
			}
		}
		return nil, fmt.Errorf("发送 4399 短信验证码失败: %s", txt)
	}
}

// RefreshPhoneCaptcha 刷新指定 captchaId 对应的 4399 短信发送图形验证码（点击“换一张”用）。
func (c *Client) RefreshPhoneCaptcha(ctx context.Context, flow *SMSFlow, captchaID string) (*CaptchaChallenge, error) {
	if flow == nil || flow.jar == nil {
		return nil, errors.New("短信登录会话无效")
	}
	capID := strings.TrimSpace(captchaID)
	if capID == "" {
		return nil, errors.New("图形验证码标识为空")
	}
	cl := c.httpClient(defaultTimeout, flow.jar, true)
	imgBase64, err := c.fetchPhoneCaptchaImage(ctx, cl, flow.LoginURL, capID, true)
	if err != nil {
		return nil, err
	}
	return &CaptchaChallenge{
		CaptchaID:   capID,
		ImageBase64: imgBase64,
		LoginURL:    flow.LoginURL,
		Fields:      cloneStringMap(flow.Fields),
		jar:         flow.jar,
	}, nil
}

func (c *Client) fetchPhoneCaptchaImage(ctx context.Context, cl *http.Client, referer, captchaID string, bustCache bool) (string, error) {
	q := url.Values{}
	q.Set("captchaId", captchaID)
	if bustCache {
		q.Set("xx", strconv.FormatInt(time.Now().UnixMilli(), 10))
	}
	imgURL := c.ptLoginBase() + "/ptlogin/captcha.do?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, imgURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", browserUserAgent)
	req.Header.Set("Accept", "image/avif,image/webp,image/apng,image/*,*/*;q=0.8")
	if referer != "" {
		req.Header.Set("Referer", referer)
	}

	resp, err := cl.Do(req)
	if err != nil {
		if c.HTTPClient == nil {
			netdns.RecoverOnError(err)
		}
		return "", fmt.Errorf("获取 4399 图形验证码失败: %w", err)
	}
	imgBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if err != nil {
		return "", fmt.Errorf("读取 4399 图形验证码失败: %w", err)
	}
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("获取 4399 图形验证码返回异常状态 HTTP %d", resp.StatusCode)
	}
	if len(imgBytes) == 0 {
		return "", errors.New("4399 图形验证码内容为空")
	}

	mimeType := detectImageMIME(resp.Header.Get("Content-Type"), imgBytes, "")
	if mimeType == "" {
		return "", fmt.Errorf("4399 图形验证码返回的不是有效图片（HTTP %d，Content-Type=%q）", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	return "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(imgBytes), nil
}

// GetPhoneUsers 查询手机号关联的 4399 账号列表（多账号场景）。
// 当仅有一个账号或列表为空（无需用户选择）时返回 nil, nil。
func (c *Client) GetPhoneUsers(ctx context.Context, flow *SMSFlow, phone, phoneCaptcha string) ([]PhoneUser, error) {
	if flow == nil || flow.jar == nil {
		return nil, errors.New("短信登录会话无效")
	}
	phone = strings.TrimSpace(phone)
	if phone == "" {
		return nil, errors.New("手机号不能为空")
	}
	phoneCaptcha = strings.TrimSpace(phoneCaptcha)
	if phoneCaptcha == "" {
		return nil, errors.New("短信验证码不能为空")
	}

	q := url.Values{}
	q.Set("phone", phone)
	q.Set("phoneCaptcha", phoneCaptcha)

	queryURL := c.ptLoginBase() + "/oauth2/getPhoneLoginUsers.do?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, queryURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", browserUserAgent)
	if flow.LoginURL != "" {
		req.Header.Set("Referer", flow.LoginURL)
	}

	cl := c.httpClient(defaultTimeout, flow.jar, true)
	resp, err := cl.Do(req)
	if err != nil {
		if c.HTTPClient == nil {
			netdns.RecoverOnError(err)
		}
		return nil, fmt.Errorf("查询手机号关联账号失败: %w", err)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("读取手机号关联账号响应失败: %w", err)
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("查询手机号关联账号返回异常状态 HTTP %d", resp.StatusCode)
	}

	out, err := decodeJSONMap(body)
	if err != nil {
		return nil, fmt.Errorf("解析手机号关联账号响应 JSON 失败: %w", err)
	}

	code := anyToString(out["code"])
	rawList, hasList := extractPhoneUserRawList(out)
	if code == "300" || hasList {
		users := parsePhoneUserList(rawList)
		if len(users) <= 1 {
			return nil, nil
		}
		return users, nil
	}

	if code == "100" || code == "200" || code == "" {
		return nil, nil
	}

	msg := anyToString(out["message"])
	if msg == "" {
		msg = anyToString(out["msg"])
	}
	if msg != "" {
		return nil, fmt.Errorf("查询手机号关联账号失败（code=%s: %s）", code, msg)
	}
	return nil, fmt.Errorf("查询手机号关联账号失败（code=%s）", code)
}

func extractPhoneUserRawList(out map[string]any) ([]any, bool) {
	for _, key := range []string{"result", "data"} {
		if list, ok := out[key].([]any); ok {
			return list, true
		}
	}
	return nil, false
}

func parsePhoneUserList(list []any) []PhoneUser {
	if len(list) == 0 {
		return nil
	}
	users := make([]PhoneUser, 0, len(list))
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		users = append(users, PhoneUser{
			Username: anyToString(m["username"]),
			Nick:     anyToString(m["nick"]),
			UID:      anyToString(m["uid"]),
		})
	}
	return users
}

// LoginByPhone 提交手机号与短信验证码完成 4399 OAuth 授权登录。
// 当手机号绑定多个账号时可通过 username 指定目标账号，单账号场景传空串即可。
func (c *Client) LoginByPhone(ctx context.Context, flow *SMSFlow, phone, phoneCaptcha, username string) (*Session, error) {
	if flow == nil || flow.jar == nil {
		return nil, errors.New("短信登录会话无效")
	}
	phone = strings.TrimSpace(phone)
	if phone == "" {
		return nil, errors.New("手机号不能为空")
	}
	phoneCaptcha = strings.TrimSpace(phoneCaptcha)
	if phoneCaptcha == "" {
		return nil, errors.New("短信验证码不能为空")
	}

	form := url.Values{}
	for k, v := range flow.Fields {
		form.Set(k, v)
	}
	form.Set("phone", phone)
	form.Set("phone_captcha", phoneCaptcha)
	form.Set("username", strings.TrimSpace(username))

	postURL := c.ptLoginBase() + "/oauth2/phoneLoginAndAuthorize.do"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, postURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
	req.Header.Set("User-Agent", browserUserAgent)
	req.Header.Set("Origin", c.ptLoginBase())
	if flow.LoginURL != "" {
		req.Header.Set("Referer", flow.LoginURL)
	}

	cl := c.httpClient(defaultTimeout, flow.jar, true)
	resp, err := cl.Do(req)
	if err != nil {
		if c.HTTPClient == nil {
			netdns.RecoverOnError(err)
		}
		return nil, fmt.Errorf("提交 4399 短信登录请求失败: %w", err)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	resp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("读取 4399 短信登录响应失败: %w", err)
	}

	finalURL := postURL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}

	if strings.Contains(finalURL, "oauth-callback.html") {
		return parseCallback(finalURL, body)
	}

	if errMsg := extractHTMLErrorText(string(body)); errMsg != "" {
		return nil, fmt.Errorf("4399 短信登录失败: %s", errMsg)
	}
	return nil, fmt.Errorf("4399 短信登录未跳转到回调页（HTTP %d）", resp.StatusCode)
}
