package m4399sdk

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"

	"skylogin/internal/netdns"
)

// ErrNeedCaptcha 表示 4399 账密登录触发了图形验证码，需要调用 SubmitCaptcha 继续完成登录。
var ErrNeedCaptcha = errors.New("4399 需要图形验证码")

// CaptchaChallenge 保存一次图形验证码质询所需的表单字段与 Cookie 会话。
type CaptchaChallenge struct {
	CaptchaID   string
	ImageBase64 string
	LoginURL    string
	Fields      map[string]string
	jar         http.CookieJar
}

// LoginByPassword 使用 4399 账号密码进行纯 HTTP OAuth 登录。
// 若服务端要求图形验证码，返回 nil, challenge, ErrNeedCaptcha。
func (c *Client) LoginByPassword(ctx context.Context, dev Device, username, password string) (*Session, *CaptchaChallenge, error) {
	if username == "" || password == "" {
		return nil, nil, errors.New("用户名或密码不能为空")
	}

	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, nil, err
	}

	page, err := c.startOAuthPage(ctx, dev, jar)
	if err != nil {
		return nil, nil, err
	}

	fields := cloneStringMap(page.AuthorizeFields)
	return c.submitPasswordForm(ctx, jar, page.LoginURL, fields, username, password, "", false)
}

// SubmitCaptcha 提交用户输入的图形验证码并完成 4399 账密登录。
func (c *Client) SubmitCaptcha(ctx context.Context, ch *CaptchaChallenge, username, password, captchaCode string) (*Session, *CaptchaChallenge, error) {
	if ch == nil || ch.jar == nil {
		return nil, nil, errors.New("图形验证码会话无效")
	}
	if username == "" || password == "" {
		return nil, nil, errors.New("用户名或密码不能为空")
	}
	if strings.TrimSpace(captchaCode) == "" {
		return nil, nil, errors.New("图形验证码不能为空")
	}

	return c.submitPasswordForm(ctx, ch.jar, ch.LoginURL, cloneStringMap(ch.Fields), username, password, strings.TrimSpace(captchaCode), true)
}

func (c *Client) submitPasswordForm(
	ctx context.Context,
	jar http.CookieJar,
	loginURL string,
	fields map[string]string,
	username string,
	password string,
	captchaCode string,
	withCaptcha bool,
) (*Session, *CaptchaChallenge, error) {
	form := url.Values{}
	for k, v := range fields {
		form.Set(k, v)
	}
	form.Set("username", username)
	form.Set("password", password)
	if withCaptcha {
		form.Set("input_captcha", captchaCode)
		if _, hasCaptcha := fields["captcha"]; hasCaptcha {
			form.Set("captcha", captchaCode)
		}
	}

	postURL := c.ptLoginBase() + "/oauth2/loginAndAuthorize.do"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, postURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
	req.Header.Set("User-Agent", browserUserAgent)
	if loginURL != "" {
		req.Header.Set("Referer", loginURL)
	}
	req.Header.Set("Origin", c.ptLoginBase())

	cl := c.httpClient(defaultTimeout, jar, true)
	resp, err := cl.Do(req)
	if err != nil {
		if c.HTTPClient == nil {
			netdns.RecoverOnError(err)
		}
		return nil, nil, fmt.Errorf("提交 4399 登录请求失败: %w", err)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	resp.Body.Close()
	if err != nil {
		return nil, nil, fmt.Errorf("读取 4399 登录响应失败: %w", err)
	}

	finalURL := postURL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}

	if strings.Contains(finalURL, "oauth-callback.html") {
		sess, err := parseCallback(finalURL, body)
		if err != nil {
			return nil, nil, err
		}
		return sess, nil, nil
	}

	htmlText := string(body)
	if imgSrc, ok := extractCaptchaImageSrc(htmlText); ok {
		imgURL, err := resolveLocation(finalURL, imgSrc)
		if err != nil {
			return nil, nil, fmt.Errorf("解析验证码图片地址失败: %w", err)
		}
		imgURL = rewriteURLHost(imgURL, defaultPtLoginBase, c.ptLoginBase())

		imgReq, err := http.NewRequestWithContext(ctx, http.MethodGet, imgURL, nil)
		if err != nil {
			return nil, nil, err
		}
		imgReq.Header.Set("User-Agent", browserUserAgent)
		imgReq.Header.Set("Referer", finalURL)

		imgResp, err := cl.Do(imgReq)
		if err != nil {
			if c.HTTPClient == nil {
				netdns.RecoverOnError(err)
			}
			return nil, nil, fmt.Errorf("获取 4399 图形验证码失败: %w", err)
		}
		imgBytes, err := io.ReadAll(io.LimitReader(imgResp.Body, 1<<20))
		imgResp.Body.Close()
		if err != nil {
			return nil, nil, fmt.Errorf("读取 4399 图形验证码失败: %w", err)
		}
		if len(imgBytes) == 0 {
			return nil, nil, fmt.Errorf("4399 图形验证码内容为空（HTTP %d）", imgResp.StatusCode)
		}

		mimeType := detectImageMIME(imgResp.Header.Get("Content-Type"), imgBytes, "")
		if mimeType == "" {
			return nil, nil, fmt.Errorf("4399 图形验证码返回的不是有效图片（HTTP %d，Content-Type=%q）", imgResp.StatusCode, imgResp.Header.Get("Content-Type"))
		}
		dataURI := "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(imgBytes)

		updatedFields := cloneStringMap(fields)
		parsedHidden := parseFormHiddenByAttr(htmlText, "id", "authorizeForm")
		if len(parsedHidden) == 0 {
			parsedHidden = parseAllHiddenInputs(htmlText)
		}
		for k, v := range parsedHidden {
			updatedFields[k] = v
		}
		if formHasInputName(htmlText, "captcha") {
			if _, exists := updatedFields["captcha"]; !exists {
				updatedFields["captcha"] = ""
			}
		}

		captchaID := extractCaptchaID(updatedFields, imgURL)
		return nil, &CaptchaChallenge{
			CaptchaID:   captchaID,
			ImageBase64: dataURI,
			LoginURL:    finalURL,
			Fields:      updatedFields,
			jar:         jar,
		}, ErrNeedCaptcha
	}

	if errMsg := extractHTMLErrorText(htmlText); errMsg != "" {
		return nil, nil, fmt.Errorf("4399 登录失败: %s", errMsg)
	}
	return nil, nil, fmt.Errorf("4399 登录未跳转到回调页（HTTP %d）", resp.StatusCode)
}

var (
	reImgTag    = regexp.MustCompile(`(?is)<img\b([^>]*)>`)
	reHTMLTags  = regexp.MustCompile(`(?s)<[^>]+>`)
	reErrElem   = regexp.MustCompile(`(?is)<(div|p|span|li|em|strong|label)\b([^>]*)>(.*?)</(?:div|p|span|li|em|strong|label)>`)
	reSpaceRuns = regexp.MustCompile(`\s+`)
)

func extractCaptchaImageSrc(htmlText string) (string, bool) {
	matches := reImgTag.FindAllStringSubmatch(htmlText, -1)
	for _, m := range matches {
		attrs := parseHTMLAttrs(m[1])
		src := attrs["src"]
		if src == "" {
			continue
		}
		if strings.EqualFold(attrs["id"], "captcha_img") || strings.Contains(src, "/ptlogin/captcha.do") || strings.Contains(src, "captcha.do") {
			return src, true
		}
	}
	return "", false
}

func extractCaptchaID(fields map[string]string, imgURL string) string {
	if v := fields["captchaId"]; v != "" {
		return v
	}
	if v := fields["captcha_id"]; v != "" {
		return v
	}
	if u, err := url.Parse(imgURL); err == nil {
		q := u.Query()
		for _, key := range []string{"captchaId", "captcha_id", "id"} {
			if v := q.Get(key); v != "" {
				return v
			}
		}
	}
	return ""
}

func parseAllHiddenInputs(htmlText string) map[string]string {
	fields := make(map[string]string)
	inputs := reInputTag.FindAllStringSubmatch(htmlText, -1)
	for _, inp := range inputs {
		attrs := parseHTMLAttrs(inp[1])
		if !strings.EqualFold(attrs["type"], "hidden") {
			continue
		}
		if name := attrs["name"]; name != "" {
			fields[name] = attrs["value"]
		}
	}
	return fields
}

func formHasInputName(htmlText, targetName string) bool {
	inputs := reInputTag.FindAllStringSubmatch(htmlText, -1)
	for _, inp := range inputs {
		attrs := parseHTMLAttrs(inp[1])
		if attrs["name"] == targetName {
			return true
		}
	}
	return false
}

func extractHTMLErrorText(htmlText string) string {
	matches := reErrElem.FindAllStringSubmatch(htmlText, -1)
	var fallback string
	for _, m := range matches {
		attrs := parseHTMLAttrs(m[2])
		marker := strings.ToLower(attrs["id"] + " " + attrs["class"])
		if !strings.Contains(marker, "err") &&
			!strings.Contains(marker, "tip") &&
			!strings.Contains(marker, "msg") &&
			!strings.Contains(marker, "warn") {
			continue
		}
		plain := reHTMLTags.ReplaceAllString(m[3], " ")
		plain = html.UnescapeString(plain)
		plain = strings.TrimSpace(reSpaceRuns.ReplaceAllString(plain, " "))
		if plain == "" {
			continue
		}
		if strings.Contains(plain, "密码") || strings.Contains(plain, "错误") || strings.Contains(plain, "失败") || strings.Contains(plain, "账号") {
			return plain
		}
		if fallback == "" {
			fallback = plain
		}
	}
	return fallback
}
