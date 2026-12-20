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

const (
	qqPtAppID      = "716027609"
	qqPtDaid       = "383"
	qqDefault3rdID = "100266617"
	qqXLoginOrigin = "https://xui.ptlogin2.qq.com"
)

// QQQRSession 保存一次 4399 QQ 网页扫码会话。
type QQQRSession struct {
	QRBase64     string
	QRSig        string
	LoginSig     string
	AuthorizeURL string
	ShowURL      string
	XLoginURL    string
	ClientID     string
	RedirectURI  string
	State        string
	jar          http.CookieJar
}

// Hash33 计算 QQ ptqrtoken 所需的哈希值（与 QQ 网页端 hash33 算法一致）。
func Hash33(s string) int {
	e := 0
	for _, c := range s {
		e += (e << 5) + int(c)
	}
	return 0x7fffffff & e
}

// GTK 计算 QQ 互联授权提交所需的 g_tk（hash5381 算法）。
func GTK(skey string) int {
	hash := 5381
	for i := 0; i < len(skey); i++ {
		hash += (hash << 5) + int(skey[i])
	}
	return hash & 0x7fffffff
}

// StartQQQR 发起 4399 QQ 网页扫码流程并获取二维码 PNG 及会话 Cookie。
func (c *Client) StartQQQR(ctx context.Context, dev Device) (*QQQRSession, error) {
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
	form.Set("extlogin_type", "QQ")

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
		return nil, fmt.Errorf("跳转 4399 QQ 登录失败: %w", err)
	}
	io.Copy(io.Discard, io.LimitReader(extResp.Body, 64<<10))
	extResp.Body.Close()

	location := extResp.Header.Get("Location")
	if location == "" {
		return nil, fmt.Errorf("4399 QQ 跳转未返回 Location（HTTP %d）", extResp.StatusCode)
	}
	authRawURL, err := resolveLocation(extURL, location)
	if err != nil {
		return nil, fmt.Errorf("解析 QQ authorize 地址失败: %w", err)
	}
	authRawURL = rewriteURLHost(authRawURL, defaultQQGraphBase, c.qqGraphBase())

	authU, err := url.Parse(authRawURL)
	if err != nil {
		return nil, fmt.Errorf("解析 QQ authorize 参数失败: %w", err)
	}
	aq := authU.Query()
	aq.Del("display")
	authU.RawQuery = aq.Encode()
	authorizeURL := authU.String()

	clientID := aq.Get("client_id")
	if clientID == "" {
		clientID = qqDefault3rdID
	}
	redirectURI := aq.Get("redirect_uri")
	state := aq.Get("state")

	// 请求 authorize（不跟随跳转），拿到 graph.qq.com/oauth2.0/show 地址。
	authReq, err := http.NewRequestWithContext(ctx, http.MethodGet, authorizeURL, nil)
	if err != nil {
		return nil, err
	}
	authReq.Header.Set("User-Agent", browserUserAgent)
	authResp, err := noRedirectClient.Do(authReq)
	if err != nil {
		if c.HTTPClient == nil {
			netdns.RecoverOnError(err)
		}
		return nil, fmt.Errorf("请求 QQ authorize 页面失败: %w", err)
	}
	io.Copy(io.Discard, io.LimitReader(authResp.Body, 64<<10))
	authResp.Body.Close()

	showLoc := authResp.Header.Get("Location")
	if showLoc == "" {
		return nil, fmt.Errorf("QQ authorize 未返回 show 地址（HTTP %d）", authResp.StatusCode)
	}
	showURL, err := resolveLocation(authorizeURL, showLoc)
	if err != nil {
		return nil, fmt.Errorf("解析 QQ show 地址失败: %w", err)
	}
	showURL = rewriteURLHost(showURL, defaultQQGraphBase, c.qqGraphBase())

	followClient := c.httpClient(defaultTimeout, jar, true)
	showReq, err := http.NewRequestWithContext(ctx, http.MethodGet, showURL, nil)
	if err != nil {
		return nil, err
	}
	showReq.Header.Set("User-Agent", browserUserAgent)
	showReq.Header.Set("Referer", authorizeURL)
	showResp, err := followClient.Do(showReq)
	if err != nil {
		if c.HTTPClient == nil {
			netdns.RecoverOnError(err)
		}
		return nil, fmt.Errorf("打开 QQ show 页面失败: %w", err)
	}
	io.Copy(io.Discard, io.LimitReader(showResp.Body, 512<<10))
	showResp.Body.Close()

	xloginBase := qqXLoginOrigin
	if c.qqPtLoginBase() != defaultQQPtLoginBase {
		xloginBase = c.qqPtLoginBase()
	}
	sURL := c.qqGraphBase() + "/oauth2.0/login_jump"
	xloginURL := xloginBase + "/cgi-bin/xlogin?appid=" + qqPtAppID +
		"&daid=" + qqPtDaid +
		"&style=33&login_text=%E7%99%BB%E5%BD%95&hide_title_bar=1&hide_border=1&target=self" +
		"&s_url=" + url.QueryEscape(sURL) +
		"&pt_3rd_aid=" + url.QueryEscape(clientID)

	xloginReq, err := http.NewRequestWithContext(ctx, http.MethodGet, xloginURL, nil)
	if err != nil {
		return nil, err
	}
	xloginReq.Header.Set("User-Agent", browserUserAgent)
	xloginReq.Header.Set("Referer", showURL)
	xloginResp, err := followClient.Do(xloginReq)
	if err != nil {
		if c.HTTPClient == nil {
			netdns.RecoverOnError(err)
		}
		return nil, fmt.Errorf("建立 QQ xlogin 会话失败: %w", err)
	}
	io.Copy(io.Discard, io.LimitReader(xloginResp.Body, 512<<10))
	xloginResp.Body.Close()

	loginSig := findCookieValue(jar, xloginURL, xloginResp.Cookies(), "pt_login_sig")

	qrURL := c.qqPtLoginBase() + "/ptqrshow?appid=" + qqPtAppID +
		"&e=2&l=M&s=3&d=72&v=4&t=0.5&daid=" + qqPtDaid +
		"&pt_3rd_aid=" + url.QueryEscape(clientID)
	qrReq, err := http.NewRequestWithContext(ctx, http.MethodGet, qrURL, nil)
	if err != nil {
		return nil, err
	}
	qrReq.Header.Set("User-Agent", browserUserAgent)
	qrReq.Header.Set("Referer", xloginURL)

	qrResp, err := followClient.Do(qrReq)
	if err != nil {
		if c.HTTPClient == nil {
			netdns.RecoverOnError(err)
		}
		return nil, fmt.Errorf("获取 QQ 二维码失败: %w", err)
	}
	pngBytes, err := io.ReadAll(io.LimitReader(qrResp.Body, 1<<20))
	qrResp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("读取 QQ 二维码失败: %w", err)
	}
	if len(pngBytes) == 0 {
		return nil, fmt.Errorf("QQ 二维码内容为空（HTTP %d）", qrResp.StatusCode)
	}

	qrsig := findCookieValue(jar, qrURL, qrResp.Cookies(), "qrsig")
	if qrsig == "" {
		return nil, errors.New("QQ 二维码未下发 qrsig")
	}

	mimeType := detectImageMIME(qrResp.Header.Get("Content-Type"), pngBytes, "image/png")
	qrBase64 := "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(pngBytes)

	return &QQQRSession{
		QRBase64:     qrBase64,
		QRSig:        qrsig,
		LoginSig:     loginSig,
		AuthorizeURL: authorizeURL,
		ShowURL:      showURL,
		XLoginURL:    xloginURL,
		ClientID:     clientID,
		RedirectURI:  redirectURI,
		State:        state,
		jar:          jar,
	}, nil
}

// PollQQQR 轮询一次 QQ 扫码状态；确认登录后自动完成 check_sig 与 OAuth 授权，换取 4399 登录凭证。
func (c *Client) PollQQQR(ctx context.Context, s *QQQRSession) (QRStatus, *Session, error) {
	if s == nil || s.QRSig == "" || s.jar == nil {
		return QRWaiting, nil, errors.New("QQ 扫码会话无效")
	}

	ptqrtoken := Hash33(s.QRSig)
	u1 := c.qqGraphBase() + "/oauth2.0/login_jump"
	q := url.Values{
		"u1":         {u1},
		"ptqrtoken":  {strconv.Itoa(ptqrtoken)},
		"ptredirect": {"0"},
		"h":          {"1"},
		"t":          {"1"},
		"g":          {"1"},
		"from_ui":    {"1"},
		"ptlang":     {"2052"},
		"action":     {fmt.Sprintf("0-0-%d", time.Now().UnixMilli())},
		"js_ver":     {"23041915"},
		"js_type":    {"1"},
		"login_sig":  {s.LoginSig},
		"pt_uistyle": {"40"},
		"aid":        {qqPtAppID},
		"daid":       {qqPtDaid},
		"pt_3rd_aid": {s.ClientID},
	}

	pollURL := c.qqPtLoginBase() + "/ptqrlogin?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pollURL, nil)
	if err != nil {
		return QRWaiting, nil, err
	}
	req.Header.Set("User-Agent", browserUserAgent)
	req.Header.Set("Referer", s.XLoginURL)
	req.Header.Set("Accept", "*/*")

	cl := c.httpClient(defaultTimeout, s.jar, true)
	resp, err := cl.Do(req)
	if err != nil {
		if c.HTTPClient == nil {
			netdns.RecoverOnError(err)
		}
		return QRWaiting, nil, fmt.Errorf("轮询 QQ 扫码状态失败: %w", err)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	resp.Body.Close()
	if err != nil {
		return QRWaiting, nil, fmt.Errorf("读取 QQ 轮询响应失败: %w", err)
	}

	args, ok := parsePtuiCB(string(body))
	if !ok || len(args) == 0 {
		return QRWaiting, nil, fmt.Errorf("无法解析 QQ ptqrlogin 响应: %s", strings.TrimSpace(string(body)))
	}

	code := args[0]
	switch code {
	case "66":
		return QRWaiting, nil, nil
	case "67":
		return QRScanned, nil, nil
	case "65":
		return QRExpired, nil, nil
	case "68":
		return QRCancelled, nil, nil
	case "0":
		redirectURL := ""
		if len(args) >= 3 {
			redirectURL = args[2]
		}
		if redirectURL == "" {
			return QRConfirmed, nil, errors.New("QQ 扫码已确认但未返回 check_sig 跳转地址")
		}
		sess, err := c.finishQQAuthorize(ctx, s, redirectURL)
		if err != nil {
			return QRConfirmed, nil, err
		}
		return QRConfirmed, sess, nil
	default:
		msg := ""
		if len(args) >= 5 {
			msg = args[4]
		}
		return QRWaiting, nil, fmt.Errorf("QQ 扫码返回未知状态（code=%s msg=%s）", code, msg)
	}
}

func (c *Client) finishQQAuthorize(ctx context.Context, s *QQQRSession, checkSigURL string) (*Session, error) {
	cl := c.httpClient(defaultTimeout, s.jar, true)

	checkReq, err := http.NewRequestWithContext(ctx, http.MethodGet, checkSigURL, nil)
	if err != nil {
		return nil, err
	}
	checkReq.Header.Set("User-Agent", browserUserAgent)
	checkReq.Header.Set("Referer", s.XLoginURL)

	checkResp, err := cl.Do(checkReq)
	if err != nil {
		if c.HTTPClient == nil {
			netdns.RecoverOnError(err)
		}
		return nil, fmt.Errorf("访问 QQ check_sig 失败: %w", err)
	}
	checkBody, err := io.ReadAll(io.LimitReader(checkResp.Body, 2<<20))
	checkResp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("读取 QQ check_sig 响应失败: %w", err)
	}

	checkFinalURL := checkSigURL
	if checkResp.Request != nil && checkResp.Request.URL != nil {
		checkFinalURL = checkResp.Request.URL.String()
	}
	if strings.Contains(checkFinalURL, "oauth-callback.html") {
		return parseCallback(checkFinalURL, checkBody)
	}

	pSkey := findCookieValue(s.jar, c.qqGraphBase()+"/", checkResp.Cookies(), "p_skey")
	if pSkey == "" && s.AuthorizeURL != "" {
		authReq, err := http.NewRequestWithContext(ctx, http.MethodGet, s.AuthorizeURL, nil)
		if err != nil {
			return nil, err
		}
		authReq.Header.Set("User-Agent", browserUserAgent)
		authReq.Header.Set("Referer", s.ShowURL)

		authResp, err := cl.Do(authReq)
		if err != nil {
			if c.HTTPClient == nil {
				netdns.RecoverOnError(err)
			}
			return nil, fmt.Errorf("重试 QQ authorize 页面失败: %w", err)
		}
		authBody, err := io.ReadAll(io.LimitReader(authResp.Body, 2<<20))
		authResp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("读取 QQ authorize 响应失败: %w", err)
		}

		authFinalURL := s.AuthorizeURL
		if authResp.Request != nil && authResp.Request.URL != nil {
			authFinalURL = authResp.Request.URL.String()
		}
		if strings.Contains(authFinalURL, "oauth-callback.html") {
			return parseCallback(authFinalURL, authBody)
		}
		pSkey = findCookieValue(s.jar, c.qqGraphBase()+"/", authResp.Cookies(), "p_skey")
	}

	if pSkey == "" {
		return nil, errors.New("QQ 扫码已确认但未获取到 p_skey")
	}

	gtk := GTK(pSkey)
	form := url.Values{}
	form.Set("response_type", "code")
	form.Set("client_id", s.ClientID)
	form.Set("redirect_uri", s.RedirectURI)
	form.Set("state", s.State)
	form.Set("g_tk", strconv.Itoa(gtk))
	form.Set("switch", "")
	form.Set("from_ptlogin", "1")
	form.Set("src", "1")
	form.Set("update_auth", "1")
	form.Set("openapi", "80901010")

	postURL := c.qqGraphBase() + "/oauth2.0/authorize"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, postURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
	req.Header.Set("User-Agent", browserUserAgent)
	if s.ShowURL != "" {
		req.Header.Set("Referer", s.ShowURL)
	}
	req.Header.Set("Origin", c.qqGraphBase())

	resp, err := cl.Do(req)
	if err != nil {
		if c.HTTPClient == nil {
			netdns.RecoverOnError(err)
		}
		return nil, fmt.Errorf("提交 QQ 授权确认失败: %w", err)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	resp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("读取 QQ 授权确认响应失败: %w", err)
	}

	finalURL := postURL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	if !strings.Contains(finalURL, "oauth-callback.html") {
		return nil, fmt.Errorf("QQ 授权回调未落到 oauth-callback.html（最终地址: %s，HTTP %d）", finalURL, resp.StatusCode)
	}
	return parseCallback(finalURL, body)
}

func findCookieValue(jar http.CookieJar, targetURL string, directCookies []*http.Cookie, name string) string {
	if jar != nil && targetURL != "" {
		if u, err := url.Parse(targetURL); err == nil {
			for _, ck := range jar.Cookies(u) {
				if ck.Name == name && ck.Value != "" {
					return ck.Value
				}
			}
		}
	}
	for _, ck := range directCookies {
		if ck.Name == name && ck.Value != "" {
			return ck.Value
		}
	}
	return ""
}

// parsePtuiCB 解析 ptqrlogin 返回的 ptuiCB('a','b','c',...) 参数列表。
func parsePtuiCB(text string) ([]string, bool) {
	idx := strings.Index(text, "ptuiCB(")
	if idx < 0 {
		return nil, false
	}
	s := text[idx+len("ptuiCB("):]
	var args []string
	i := 0
	for i < len(s) {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\r' || s[i] == '\n' || s[i] == ',') {
			i++
		}
		if i >= len(s) || s[i] == ')' {
			break
		}
		quote := s[i]
		if quote == '\'' || quote == '"' {
			i++
			var b strings.Builder
			for i < len(s) {
				if s[i] == '\\' && i+1 < len(s) {
					b.WriteByte(s[i+1])
					i += 2
					continue
				}
				if s[i] == quote {
					i++
					break
				}
				b.WriteByte(s[i])
				i++
			}
			args = append(args, b.String())
		} else {
			start := i
			for i < len(s) && s[i] != ',' && s[i] != ')' {
				i++
			}
			args = append(args, strings.TrimSpace(s[start:i]))
		}
	}
	return args, len(args) > 0
}
