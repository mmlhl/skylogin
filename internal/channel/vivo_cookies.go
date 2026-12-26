package channel

// vivo 网页 Cookie 持久化与纯 HTTP 静默换票（对齐 idv-login 的 vivoChannel_windows.py）。
//
// 用于承接 idv2sky 导入（及后续持久化 Cookie 形态）的 vivo 账号：
//   1. GET  joint.vivo.com.cn/h5/union/get?gamePackage=com.netease.sky.vivo  → 验活 + 拿小号列表
//   2. POST joint.vivo.com.cn/h5/union/use                                   → 换取约 1h 的 openToken
//
// 每次请求都会捕获响应头中的 Set-Cookie 并合并回 VivoCookieStore，
// 以便上层持久化写回 accounts.json，避免仅存 ~1h openToken 导致快速过期。

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"time"

	"skylogin/internal/netdns"
)

const vivoCookieEdgeUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
	"(KHTML, like Gecko) Chrome/105.0.0.0 Safari/537.36 Edg/105.0.1343.27"

// ErrVivoCookieExpired 表示持久化 vivo Cookie 已失效（服务端返回非 0 业务码、重定向登录或无有效 Cookie）。
var ErrVivoCookieExpired = errors.New("vivo Cookie 已失效")

// ErrVivoCookieTemporary 表示服务端偶发 5xx/限流或返回非 JSON 繁忙页，不能判定为 Cookie 过期。
var ErrVivoCookieTemporary = errors.New("vivo 服务暂时不可用")

// vivoJointWebBase 允许单测替换为 httptest.Server 地址。
var vivoJointWebBase = "https://joint.vivo.com.cn"

// VivoCookieRecord 与 idv-login 的 cookieRecords 结构对齐。
type VivoCookieRecord struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain,omitempty"`
	Path     string  `json:"path,omitempty"`
	Secure   bool    `json:"secure,omitempty"`
	HTTPOnly bool    `json:"httpOnly,omitempty"`
	Expires  float64 `json:"expires,omitempty"` // unix 秒；<=0 或 Session==true 表示会话级
	Session  bool    `json:"session,omitempty"`
}

// VivoCookieStore 保存 vivo 网页会话的扁平映射与完整 Cookie 记录。
type VivoCookieStore struct {
	Cookies       map[string]string  `json:"cookies,omitempty"`
	CookieRecords []VivoCookieRecord `json:"cookieRecords,omitempty"`
}

// ParseVivoCookieStore 解析 JSON 文本为 VivoCookieStore。
func ParseVivoCookieStore(raw string) (*VivoCookieStore, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, ErrVivoCookieExpired
	}
	var s VivoCookieStore
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return nil, fmt.Errorf("解析 vivo Cookie 失败: %w", err)
	}
	if !s.HasValidCookies() {
		return nil, ErrVivoCookieExpired
	}
	return &s, nil
}

// MarshalVivoCookieStore 序列化 VivoCookieStore 为紧凑 JSON。
func MarshalVivoCookieStore(s *VivoCookieStore) (string, error) {
	if s == nil {
		return "", ErrVivoCookieExpired
	}
	b, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// HasValidCookies 判断 store 中是否至少含有一条未过期的 vivo 域 Cookie。
// 与 normalizeRecordsFromStore 口径一致：存在 CookieRecords 时仅按记录列表判断，
// 仅当 CookieRecords 为空时才回退检查扁平 Cookies。
func (s *VivoCookieStore) HasValidCookies() bool {
	if s == nil {
		return false
	}
	now := float64(time.Now().Unix())
	if len(s.CookieRecords) > 0 {
		for _, r := range s.CookieRecords {
			if r.Name == "" || !isVivoCookieDomain(r.Domain) {
				continue
			}
			if !r.Session && r.Expires > 0 && r.Expires <= now {
				continue
			}
			return true
		}
		return false
	}
	for k := range s.Cookies {
		if strings.TrimSpace(k) != "" {
			return true
		}
	}
	return false
}

func isVivoCookieDomain(domain string) bool {
	d := strings.ToLower(strings.TrimSpace(domain))
	if d == "" {
		return true
	}
	d = strings.TrimPrefix(d, ".")
	return d == "vivo.com.cn" || strings.HasSuffix(d, ".vivo.com.cn")
}

func cloneVivoCookieStore(s *VivoCookieStore) *VivoCookieStore {
	out := &VivoCookieStore{
		Cookies: make(map[string]string, len(s.Cookies)),
	}
	for k, v := range s.Cookies {
		out.Cookies[k] = v
	}
	if len(s.CookieRecords) > 0 {
		out.CookieRecords = make([]VivoCookieRecord, len(s.CookieRecords))
		copy(out.CookieRecords, s.CookieRecords)
	}
	return out
}

func normalizeRecordsFromStore(s *VivoCookieStore, now float64) []VivoCookieRecord {
	if len(s.CookieRecords) > 0 {
		out := make([]VivoCookieRecord, 0, len(s.CookieRecords))
		for _, r := range s.CookieRecords {
			if r.Name == "" || !isVivoCookieDomain(r.Domain) {
				continue
			}
			if !r.Session && r.Expires > 0 && r.Expires <= now {
				continue
			}
			if r.Domain == "" {
				r.Domain = ".vivo.com.cn"
			}
			if r.Path == "" {
				r.Path = "/"
			}
			out = append(out, r)
		}
		return out
	}
	out := make([]VivoCookieRecord, 0, len(s.Cookies))
	for k, v := range s.Cookies {
		if strings.TrimSpace(k) == "" {
			continue
		}
		out = append(out, VivoCookieRecord{
			Name:    k,
			Value:   v,
			Domain:  ".vivo.com.cn",
			Path:    "/",
			Secure:  true,
			Session: true,
		})
	}
	return out
}

func newVivoCookieHTTPClient(records []VivoCookieRecord, endpoint string) (*http.Client, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, err
	}
	httpCookies := make([]*http.Cookie, 0, len(records))
	for _, r := range records {
		c := &http.Cookie{
			Name:     r.Name,
			Value:    r.Value,
			Path:     r.Path,
			Secure:   r.Secure,
			HttpOnly: r.HTTPOnly,
		}
		if !r.Session && r.Expires > 0 {
			c.Expires = time.Unix(int64(r.Expires), 0)
		}
		// 若单测指向 127.0.0.1 / localhost，cookiejar 要求不写不匹配的 Domain 才发得出去；
		// 线上 joint.vivo.com.cn 则保留原 Domain。
		if strings.HasSuffix(strings.ToLower(u.Hostname()), "vivo.com.cn") {
			c.Domain = r.Domain
		}
		httpCookies = append(httpCookies, c)
	}
	jar.SetCookies(u, httpCookies)

	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DisableKeepAlives:     true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
	}
	return &http.Client{
		Timeout:   15 * time.Second,
		Jar:       jar,
		Transport: netdns.Wrap(tr),
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

func mergeVivoResponseCookies(records []VivoCookieRecord, respCookies []*http.Cookie) ([]VivoCookieRecord, bool) {
	if len(respCookies) == 0 {
		return records, false
	}
	changed := false
	now := float64(time.Now().Unix())
	for _, rc := range respCookies {
		if rc == nil || rc.Name == "" {
			continue
		}
		dom := rc.Domain
		if dom == "" {
			dom = ".vivo.com.cn"
		}
		if !isVivoCookieDomain(dom) {
			continue
		}
		pth := rc.Path
		if pth == "" {
			pth = "/"
		}
		expired := rc.MaxAge < 0 || (!rc.Expires.IsZero() && float64(rc.Expires.Unix()) <= now)

		idx := -1
		for i, existing := range records {
			exDom := existing.Domain
			if exDom == "" {
				exDom = ".vivo.com.cn"
			}
			exPth := existing.Path
			if exPth == "" {
				exPth = "/"
			}
			if existing.Name == rc.Name && strings.EqualFold(exDom, dom) && exPth == pth {
				idx = i
				break
			}
		}

		if expired {
			if idx >= 0 {
				records = append(records[:idx], records[idx+1:]...)
				changed = true
			}
			continue
		}

		rec := VivoCookieRecord{
			Name:     rc.Name,
			Value:    rc.Value,
			Domain:   dom,
			Path:     pth,
			Secure:   rc.Secure,
			HTTPOnly: rc.HttpOnly,
			Session:  rc.Expires.IsZero() && rc.MaxAge <= 0,
		}
		if !rc.Expires.IsZero() {
			rec.Expires = float64(rc.Expires.Unix())
			rec.Session = false
		} else if rc.MaxAge > 0 {
			rec.Expires = float64(time.Now().Add(time.Duration(rc.MaxAge) * time.Second).Unix())
			rec.Session = false
		}

		if idx >= 0 {
			if records[idx] != rec {
				records[idx] = rec
				changed = true
			}
		} else {
			records = append(records, rec)
			changed = true
		}
	}
	return records, changed
}

func rebuildFlatCookies(records []VivoCookieRecord) map[string]string {
	out := make(map[string]string, len(records))
	for _, r := range records {
		if r.Name != "" {
			out[r.Name] = r.Value
		}
	}
	return out
}

type vivoUnionSub struct {
	SubOpenID string `json:"subOpenId"`
	NickName  string `json:"nickName"`
	OpenToken string `json:"openToken"`
}

type vivoUnionGetResp struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data *struct {
		OpenID      string         `json:"openId"`
		SubAccounts []vivoUnionSub `json:"subAccounts"`
	} `json:"data"`
}

func doVivoUnionGet(ctx context.Context, client *http.Client, records []VivoCookieRecord) (*vivoUnionGetResp, []VivoCookieRecord, bool, error) {
	endpoint := strings.TrimRight(vivoJointWebBase, "/") + "/h5/union/get?gamePackage=" + url.QueryEscape(VivoGamePackage)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, records, false, err
	}
	req.Header.Set("User-Agent", vivoCookieEdgeUA)
	req.Header.Set("Accept", "application/json, text/plain, */*")

	resp, err := client.Do(req)
	if err != nil {
		return nil, records, false, err
	}
	defer resp.Body.Close()

	var changed bool
	records, changed = mergeVivoResponseCookies(records, resp.Cookies())

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, records, changed, err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden ||
		(resp.StatusCode >= 300 && resp.StatusCode < 400) {
		return nil, records, changed, fmt.Errorf("%w（union/get HTTP %d）", ErrVivoCookieExpired, resp.StatusCode)
	}
	if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
		return nil, records, changed, fmt.Errorf("%w（union/get HTTP %d）", ErrVivoCookieTemporary, resp.StatusCode)
	}
	var out vivoUnionGetResp
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, records, changed, fmt.Errorf("%w（union/get 非 JSON 响应: %v）", ErrVivoCookieTemporary, err)
	}
	if out.Code != 0 {
		return &out, records, changed, fmt.Errorf("%w（union/get code=%d %s）", ErrVivoCookieExpired, out.Code, out.Msg)
	}
	return &out, records, changed, nil
}

func doVivoUnionUse(ctx context.Context, client *http.Client, records []VivoCookieRecord, subOpenID string) (string, []VivoCookieRecord, bool, error) {
	endpoint := strings.TrimRight(vivoJointWebBase, "/") + "/h5/union/use"
	form := url.Values{}
	form.Set("noLoading", "true")
	form.Set("subOpenId", subOpenID)
	form.Set("gamePackage", VivoGamePackage)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", records, false, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded;charset=UTF-8")
	req.Header.Set("User-Agent", vivoCookieEdgeUA)
	req.Header.Set("Accept", "application/json, text/plain, */*")

	resp, err := client.Do(req)
	if err != nil {
		return "", records, false, err
	}
	defer resp.Body.Close()

	var changed bool
	records, changed = mergeVivoResponseCookies(records, resp.Cookies())

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", records, changed, err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden ||
		(resp.StatusCode >= 300 && resp.StatusCode < 400) {
		return "", records, changed, fmt.Errorf("%w（union/use HTTP %d）", ErrVivoCookieExpired, resp.StatusCode)
	}
	if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
		return "", records, changed, fmt.Errorf("%w（union/use HTTP %d）", ErrVivoCookieTemporary, resp.StatusCode)
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return "", records, changed, fmt.Errorf("%w（union/use 非 JSON 响应: %v）", ErrVivoCookieTemporary, err)
	}
	code, _ := raw["code"].(float64)
	if code != 0 {
		return "", records, changed, fmt.Errorf("%w（union/use code=%v %v）", ErrVivoCookieExpired, raw["code"], raw["msg"])
	}
	switch t := raw["data"].(type) {
	case string:
		if strings.TrimSpace(t) != "" {
			return t, records, changed, nil
		}
	case map[string]any:
		if s, _ := t["openToken"].(string); strings.TrimSpace(s) != "" {
			return s, records, changed, nil
		}
	}
	return "", records, changed, fmt.Errorf("%w（union/use 未返回 openToken）", ErrVivoCookieExpired)
}

// VivoCookieCheck 纯 HTTP 验证持久化 vivo Cookie 是否仍有效，并捕获响应 Set-Cookie。
func VivoCookieCheck(ctx context.Context, store *VivoCookieStore) (*VivoCookieStore, bool, error) {
	if !store.HasValidCookies() {
		return nil, false, ErrVivoCookieExpired
	}
	now := float64(time.Now().Unix())
	records := normalizeRecordsFromStore(store, now)
	if len(records) == 0 {
		return nil, false, ErrVivoCookieExpired
	}
	baseURL := strings.TrimRight(vivoJointWebBase, "/") + "/"
	client, err := newVivoCookieHTTPClient(records, baseURL)
	if err != nil {
		return nil, false, err
	}
	_, updatedRecords, changed, err := doVivoUnionGet(ctx, client, records)
	if !changed && err != nil {
		return nil, false, err
	}
	updated := cloneVivoCookieStore(store)
	if changed {
		updated.CookieRecords = updatedRecords
		updated.Cookies = rebuildFlatCookies(updatedRecords)
	}
	return updated, changed, err
}

// VivoCookieRefreshOpenToken 纯 HTTP 使用持久化 Cookie 换取指定小号的新 openToken，并捕获响应 Set-Cookie。
func VivoCookieRefreshOpenToken(ctx context.Context, store *VivoCookieStore, subOpenID string) (string, *VivoCookieStore, bool, error) {
	if !store.HasValidCookies() {
		return "", nil, false, ErrVivoCookieExpired
	}
	now := float64(time.Now().Unix())
	records := normalizeRecordsFromStore(store, now)
	if len(records) == 0 {
		return "", nil, false, ErrVivoCookieExpired
	}
	baseURL := strings.TrimRight(vivoJointWebBase, "/") + "/"
	client, err := newVivoCookieHTTPClient(records, baseURL)
	if err != nil {
		return "", nil, false, err
	}

	getResp, records, changed1, err := doVivoUnionGet(ctx, client, records)
	if err != nil {
		if changed1 {
			updated := cloneVivoCookieStore(store)
			updated.CookieRecords = records
			updated.Cookies = rebuildFlatCookies(records)
			return "", updated, true, err
		}
		return "", nil, false, err
	}

	var fallbackToken string
	if getResp != nil && getResp.Data != nil {
		for _, sub := range getResp.Data.SubAccounts {
			if sub.SubOpenID == subOpenID && sub.OpenToken != "" {
				fallbackToken = sub.OpenToken
				break
			}
		}
	}

	openToken, records, changed2, uerr := doVivoUnionUse(ctx, client, records, subOpenID)
	changed := changed1 || changed2
	if uerr != nil {
		if fallbackToken != "" && !IsNetwork(uerr) {
			openToken = fallbackToken
		} else {
			if changed {
				updated := cloneVivoCookieStore(store)
				updated.CookieRecords = records
				updated.Cookies = rebuildFlatCookies(records)
				return "", updated, true, uerr
			}
			return "", nil, false, uerr
		}
	}

	updated := cloneVivoCookieStore(store)
	if changed {
		updated.CookieRecords = records
		updated.Cookies = rebuildFlatCookies(records)
	}
	return openToken, updated, changed, nil
}
