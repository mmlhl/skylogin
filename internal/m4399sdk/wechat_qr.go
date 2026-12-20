package m4399sdk

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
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

// QRStatus 表示微信/QQ 扫码登录的轮询状态。
type QRStatus string

const (
	QRWaiting   QRStatus = "waiting"
	QRScanned   QRStatus = "scanned"
	QRExpired   QRStatus = "expired"
	QRCancelled QRStatus = "cancelled"
	QRConfirmed QRStatus = "confirmed"
)

// WeChatQRSession 保存一次 4399 微信网页扫码会话。
type WeChatQRSession struct {
	UUID        string
	State       string
	ImageBase64 string
	CallbackURL string
	jar         http.CookieJar
}

var (
	reWeChatQRUUID  = regexp.MustCompile(`/connect/qrcode/([A-Za-z0-9_-]+)`)
	reWeChatErrCode = regexp.MustCompile(`wx_errcode\s*=\s*(\d+)`)
	reWeChatCode    = regexp.MustCompile(`wx_code\s*=\s*['"]([^'"]*)['"]`)
)

// StartWeChatQR 发起 4399 微信网页扫码流程并获取二维码图片。
func (c *Client) StartWeChatQR(ctx context.Context, dev Device) (*WeChatQRSession, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}

	page, err := c.startOAuthPage(ctx, dev, jar)
	if err != nil {
		return nil, err
	}

	form := url.Values{}
	for k, v := range page.ExtLoginFields {
		form.Set(k, v)
	}
	form.Set("extlogin_type", "WEIXIN")

	extURL := c.ptLoginBase() + "/oauth2/redirectToExtLogin.do"
	extReq, err := http.NewRequestWithContext(ctx, http.MethodPost, extURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	extReq.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
	extReq.Header.Set("User-Agent", browserUserAgent)
	if page.LoginURL != "" {
		extReq.Header.Set("Referer", page.LoginURL)
	}

	noRedirectClient := c.httpClient(defaultTimeout, jar, false)
	extResp, err := noRedirectClient.Do(extReq)
	if err != nil {
		if c.HTTPClient == nil {
			netdns.RecoverOnError(err)
		}
		return nil, fmt.Errorf("跳转 4399 微信登录失败: %w", err)
	}
	io.Copy(io.Discard, io.LimitReader(extResp.Body, 64<<10))
	extResp.Body.Close()

	location := extResp.Header.Get("Location")
	if location == "" {
		return nil, fmt.Errorf("4399 微信跳转未返回 Location（HTTP %d）", extResp.StatusCode)
	}
	qrConnectURL, err := resolveLocation(extURL, location)
	if err != nil {
		return nil, fmt.Errorf("解析微信 qrconnect 地址失败: %w", err)
	}
	qrConnectURL = rewriteURLHost(qrConnectURL, defaultWeChatOpenBase, c.weChatOpenBase())

	qU, err := url.Parse(qrConnectURL)
	if err != nil {
		return nil, fmt.Errorf("解析微信 qrconnect 查询参数失败: %w", err)
	}
	callbackURL := qU.Query().Get("redirect_uri")
	state := qU.Query().Get("state")
	if callbackURL == "" {
		return nil, errors.New("微信 qrconnect 跳转缺少 redirect_uri")
	}

	followClient := c.httpClient(defaultTimeout, jar, true)
	qrPageReq, err := http.NewRequestWithContext(ctx, http.MethodGet, qrConnectURL, nil)
	if err != nil {
		return nil, err
	}
	qrPageReq.Header.Set("User-Agent", browserUserAgent)
	qrPageResp, err := followClient.Do(qrPageReq)
	if err != nil {
		if c.HTTPClient == nil {
			netdns.RecoverOnError(err)
		}
		return nil, fmt.Errorf("打开微信扫码页失败: %w", err)
	}
	qrPageBody, err := io.ReadAll(io.LimitReader(qrPageResp.Body, 1<<20))
	qrPageResp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("读取微信扫码页失败: %w", err)
	}

	m := reWeChatQRUUID.FindSubmatch(qrPageBody)
	if m == nil {
		return nil, fmt.Errorf("微信扫码页中未找到二维码 UUID（HTTP %d）", qrPageResp.StatusCode)
	}
	uuid := string(m[1])

	imgURL := c.weChatOpenBase() + "/connect/qrcode/" + url.PathEscape(uuid)
	imgReq, err := http.NewRequestWithContext(ctx, http.MethodGet, imgURL, nil)
	if err != nil {
		return nil, err
	}
	imgReq.Header.Set("User-Agent", browserUserAgent)
	imgReq.Header.Set("Referer", qrConnectURL)

	imgResp, err := followClient.Do(imgReq)
	if err != nil {
		if c.HTTPClient == nil {
			netdns.RecoverOnError(err)
		}
		return nil, fmt.Errorf("下载微信二维码图片失败: %w", err)
	}
	imgBytes, err := io.ReadAll(io.LimitReader(imgResp.Body, 1<<20))
	imgResp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("读取微信二维码图片失败: %w", err)
	}
	if len(imgBytes) == 0 {
		return nil, fmt.Errorf("微信二维码图片为空（HTTP %d）", imgResp.StatusCode)
	}

	mimeType := detectImageMIME(imgResp.Header.Get("Content-Type"), imgBytes, "image/jpeg")
	dataURI := "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(imgBytes)

	return &WeChatQRSession{
		UUID:        uuid,
		State:       state,
		ImageBase64: dataURI,
		CallbackURL: callbackURL,
		jar:         jar,
	}, nil
}

// PollWeChatQR 轮询一次微信扫码状态；当用户确认后自动跟随回调链换取 4399 登录凭证。
func (c *Client) PollWeChatQR(ctx context.Context, s *WeChatQRSession) (QRStatus, *Session, error) {
	if s == nil || s.UUID == "" || s.jar == nil {
		return QRWaiting, nil, errors.New("微信扫码会话无效")
	}

	tsMs := strconv.FormatInt(time.Now().UnixMilli(), 10)
	pollURL := c.weChatPollBase() + "/connect/l/qrconnect?uuid=" + url.QueryEscape(s.UUID) + "&_=" + tsMs
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pollURL, nil)
	if err != nil {
		return QRWaiting, nil, err
	}
	req.Header.Set("User-Agent", browserUserAgent)
	req.Header.Set("Referer", c.weChatOpenBase()+"/")

	pollClient := c.httpClient(defaultLongPollTimeout, s.jar, true)
	resp, err := pollClient.Do(req)
	if err != nil {
		if c.HTTPClient == nil {
			netdns.RecoverOnError(err)
		}
		return QRWaiting, nil, fmt.Errorf("轮询微信扫码状态失败: %w", err)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	resp.Body.Close()
	if err != nil {
		return QRWaiting, nil, fmt.Errorf("读取微信轮询响应失败: %w", err)
	}

	errCode, wxCode, err := parseWeChatPollResult(body)
	if err != nil {
		return QRWaiting, nil, err
	}

	switch errCode {
	case 408:
		return QRWaiting, nil, nil
	case 404:
		return QRScanned, nil, nil
	case 402:
		return QRExpired, nil, nil
	case 403:
		return QRCancelled, nil, nil
	case 405:
		if wxCode == "" {
			return QRConfirmed, nil, errors.New("微信扫码已确认但未返回 wx_code")
		}
		sess, err := c.finishWeChatCallback(ctx, s, wxCode)
		if err != nil {
			return QRConfirmed, nil, err
		}
		return QRConfirmed, sess, nil
	default:
		return QRWaiting, nil, fmt.Errorf("未知微信扫码状态码: %d", errCode)
	}
}

func (c *Client) finishWeChatCallback(ctx context.Context, s *WeChatQRSession, wxCode string) (*Session, error) {
	cbU, err := url.Parse(s.CallbackURL)
	if err != nil {
		return nil, fmt.Errorf("解析微信回调地址失败: %w", err)
	}
	q := cbU.Query()
	q.Set("code", wxCode)
	if s.State != "" {
		q.Set("state", s.State)
	}
	cbU.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cbU.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", browserUserAgent)

	cl := c.httpClient(defaultTimeout, s.jar, true)
	resp, err := cl.Do(req)
	if err != nil {
		if c.HTTPClient == nil {
			netdns.RecoverOnError(err)
		}
		return nil, fmt.Errorf("请求 4399 微信回调失败: %w", err)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	resp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("读取 4399 微信回调响应失败: %w", err)
	}

	finalURL := cbU.String()
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	if !strings.Contains(finalURL, "oauth-callback.html") {
		return nil, fmt.Errorf("微信回调未落到 oauth-callback.html（最终地址: %s，HTTP %d）", finalURL, resp.StatusCode)
	}
	return parseCallback(finalURL, body)
}

func parseWeChatPollResult(body []byte) (int, string, error) {
	text := strings.TrimSpace(string(body))
	if m := reWeChatErrCode.FindStringSubmatch(text); m != nil {
		code, err := strconv.Atoi(m[1])
		if err != nil {
			return 0, "", fmt.Errorf("解析微信 wx_errcode 失败: %w", err)
		}
		wxCode := ""
		if cm := reWeChatCode.FindStringSubmatch(text); cm != nil {
			wxCode = cm[1]
		}
		return code, wxCode, nil
	}

	var out struct {
		WxErrCode int    `json:"wx_errcode"`
		WxCode    string `json:"wx_code"`
	}
	if err := json.Unmarshal(body, &out); err == nil && out.WxErrCode != 0 {
		return out.WxErrCode, out.WxCode, nil
	}
	return 0, "", fmt.Errorf("无法解析微信扫码轮询响应: %s", text)
}
