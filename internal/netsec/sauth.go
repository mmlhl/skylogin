package netsec

// uni_sauth：把渠道登录结果换成 MPay 认的登录包。
//
// 分两步：先用 SAUTH 参数请求 uni_sauth 拿到 unisdk_login_json，
// 再把它拼成 confirm_login 需要的 body。

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"skylogin/internal/device"
	"skylogin/internal/netdns"
	"skylogin/internal/profile"
	"skylogin/internal/protocol"
)

// uniSdkHTTP 是所有 uni_sauth 请求共用的客户端。
//
// 必须走 netdns：2026-11-18 用户反馈华为渠道启动时报
//
//	生成登录包失败: Post "https://mgbsdk.matrix.netease.com/ma75/sdk/uni_sauth":
//	dial tcp: lookup mgbsdk.matrix.netease.com: no such host
//
// 而同一台机器上的 mpay 链路是通的——因为那边早就接了 DNS 兜底。根因就是这里
// 原来用的是一个裸 http.Client，11-10 给 mkey 加兜底时漏了这一条：本机 DNS
// 解析不了 *.matrix.netease.com 的用户（路由器 DNS / hosts / 安全软件按域名拦）
// 正好卡在"华为渠道账号"这一步，界面上看着像凭证坏了，其实一次公共 DNS 就能过。
//
// 同时全局共享一个客户端也保住了连接池：签票是连续请求，别每次重开 TCP + TLS。
var uniSdkHTTP = netdns.NewClient(15 * time.Second)

// ChannelInfo 描述渠道身份差异：SAUTH 和登录包里的 login_channel /
// app_channel / pay_channel / sdk_version，以及 get_access_token / realname
// 这两个按渠道不同的固定字段。
type ChannelInfo struct {
	Login          string
	SDKVersion     string
	GetAccessToken string
	Realname       string

	// ExtraData 是 uni_sauth 的 extra_data 原文，空表示用调用方给的默认值。
	//
	// 只有应用宝（myapp）需要：它的 extra_data 是一整段渠道会话 JSON
	// （login_type / session_id / session_type / openid / openkey / pf / pfkey），
	// 而且必须和 SessionOverride 是同一枚 atk。为空时服务端直接回
	// code=400 "invalid param: extra_data"，票据签不出来。
	ExtraData string
	// SessionOverride 覆盖 SAUTH 的 sessionid（应用宝用 atk）。
	SessionOverride string
}

// HuaweiChannelInfo 华为渠道（存量账号，默认值）。
// 渠道服（B站/4399/vivo）的身份参数在 internal/channel 包里维护。
func HuaweiChannelInfo() ChannelInfo {
	return ChannelInfo{
		Login:          profile.HuaweiChannel,
		SDKVersion:     protocol.Get().SdkVersion,
		GetAccessToken: "0",
		Realname:       `{"realname_type": 0, "duration": 0}`,
	}
}

// NewSAUTH 生成 uni_sauth 的请求体。custom 里的字段会覆盖同名默认值。
func NewSAUTH(uid, session, gameID string, custom map[string]any, dev *device.ClientProfile) map[string]any {
	sdklog, _ := json.Marshal(dev)
	ip := OutboundIP()
	data := map[string]any{
		"gameid":             gameID,
		"login_channel":      profile.HuaweiChannel,
		"app_channel":        profile.HuaweiChannel,
		"platform":           "ad",
		"sdkuid":             uid,
		"udid":               dev.Udid,
		"sessionid":          session,
		"sdk_version":        protocol.Get().SdkVersion,
		"is_unisdk_guest":    0,
		"ip":                 ip,
		"aim_info":           fmt.Sprintf(`{"tz":"+0800","tzid":"Asia/Shanghai","aim":"%s","country":"CN"}`, ip),
		"source_app_channel": profile.HuaweiChannel,
		"source_platform":    "ad",
		"client_login_sn":    randHex(16),
		"step":               randDigits(10),
		"step2":              randDigits(9),
		"hostid":             0,
		"sdklog":             string(sdklog),
	}
	for k, v := range custom {
		data[k] = v
	}
	return data
}

// OutboundIP 查一下出口公网 IP（拿不到就空着，不影响主流程）。
//
// 也走 DNS 兜底：ip / aim_info 是 SAUTH 的固定字段。解析不出来时留空虽不致命，
// 但和"本机 DNS 坏了"叠在一起，服务端更容易回 code=400 invalid param，
// 排错时就分不清是网络还是参数问题了。
func OutboundIP() string {
	client := netdns.NewClient(4 * time.Second)
	resp, err := client.Get("https://who.nie.netease.com/")
	if err != nil {
		netdns.RecoverOnError(err)
		return ""
	}
	defer resp.Body.Close()
	var v struct {
		IP string `json:"ip"`
	}
	if json.NewDecoder(resp.Body).Decode(&v) != nil {
		return ""
	}
	return v.IP
}

// PostSigned 请求 uni_sauth（带 X-Client-Sign）。
func PostSigned(data map[string]any, shortGameID string) (map[string]any, error) {
	return PostSignedWithKey(data, shortGameID, protocol.Get().LogKey)
}

// PostSignedWithKey 供跨应用授权实验显式选择签名密钥，避免把 ma75 密钥当作 a50 密钥。
// 原有调用仍通过 PostSigned 使用协议配置；这里不猜测或自动寻找密钥。
func PostSignedWithKey(data map[string]any, shortGameID, signingKey string) (map[string]any, error) {
	if signingKey == "" {
		return nil, fmt.Errorf("缺少当前应用的签名密钥")
	}
	endpoint := profile.UniSdkBaseURL + "/" + shortGameID + "/sdk/uni_sauth"
	payload, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	sig := HMACSign(http.MethodPost, endpoint, string(payload), signingKey)
	send := func() (*http.Response, error) {
		req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("X-Client-Sign", sig)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "Dalvik/2.1.0 (Linux; U; Android 12; M2102K1AC Build/V417IR)")
		return uniSdkHTTP.Do(req)
	}

	resp, err := send()
	if err != nil {
		if netdns.RecoverOnError(err) {
			resp, err = send()
		}
		if err != nil {
			netdns.RecoverOnError(err)
			return nil, err
		}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("uni_sauth 解析失败: %s", string(raw))
	}
	return out, nil
}

// LoginPayload 是 confirm_login 需要的渠道登录包。
type LoginPayload struct {
	Body            map[string]string
	ExtraUnisdkData string
	UserName        string
}

// NewLoginPayload 把 uni_sauth 的结果组装成 MPay 认的登录包（华为渠道，默认值）。
func NewLoginPayload(authResp map[string]any, gameAuthSign, playerID, playerLevel, ts string, dev *device.ClientProfile) (*LoginPayload, error) {
	return NewLoginPayloadChan(authResp, gameAuthSign, gameAuthSign, playerID, playerLevel, ts, dev, HuaweiChannelInfo())
}

// NewLoginPayloadChan 把 uni_sauth 的结果组装成 MPay 认的登录包，
// 渠道字段（login_channel / sdk_version / get_access_token / realname）按 ch 取值。
//
// sauthSession 是 SAUTH 的 sessionid；payloadToken 是 confirm 表单里的 token。
// 大多数渠道两者是同一个值；4399 例外——SAUTH 用业务 state，表单 token 用
// access_token，所以要拆开传。
func NewLoginPayloadChan(authResp map[string]any, sauthSession, payloadToken, playerID, playerLevel, ts string, dev *device.ClientProfile, ch ChannelInfo) (*LoginPayload, error) {
	userName, err := DecodeUnisdkUserName(authResp)
	if err != nil {
		return nil, err
	}

	// 应用宝的 extra_data 来自渠道会话（ch.ExtraData），不是 playerLevel 那个字段。
	// 这里以前写死 playerLevel，导致票据里的 extra_data 恒为空，游戏拿到票也不认。
	extraData := playerLevel
	if ch.ExtraData != "" {
		extraData = ch.ExtraData
	}
	if ch.SessionOverride != "" {
		sauthSession = ch.SessionOverride
		payloadToken = ch.SessionOverride
	}
	custom := map[string]any{
		"anonymous":          "",
		"get_access_token":   ch.GetAccessToken,
		"extra_data":         extraData,
		"timestamp":          ts,
		"realname":           ch.Realname,
		"login_channel":      ch.Login,
		"app_channel":        ch.Login,
		"source_app_channel": ch.Login,
		"sdk_version":        ch.SDKVersion,
	}
	extraUnisdk := buildExtraUnisdk(NewSAUTH(playerID, sauthSession, profile.ShortGameID, custom, dev), userName, extraData, ts, dev, ch)
	extraJSON, _ := json.Marshal(extraUnisdk)

	body := map[string]string{
		"user_id":           playerID,
		"token":             base64.StdEncoding.EncodeToString([]byte(payloadToken)),
		"login_channel":     ch.Login,
		"udid":              dev.Udid,
		"app_channel":       ch.Login,
		"sdk_version":       ch.SDKVersion,
		"jf_game_id":        profile.ShortGameID,
		"pay_channel":       ch.Login,
		"extra_data":        "",
		"extra_unisdk_data": string(extraJSON),
		"gv":                profile.MpayGV,
		"gvn":               profile.MpayGvn,
		"cv":                profile.MpayCv,
	}
	return &LoginPayload{Body: body, ExtraUnisdkData: string(extraJSON), UserName: userName}, nil
}

// DecodeUnisdkUserName 从 uni_sauth 响应里解出 unisdk_login_json 里的用户名。
func DecodeUnisdkUserName(resp map[string]any) (string, error) {
	encoded, ok := resp["unisdk_login_json"].(string)
	if !ok || encoded == "" {
		return "", fmt.Errorf("uni_sauth 未返回 unisdk_login_json: %v", resp)
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", err
	}
	var sdk map[string]any
	if err := json.Unmarshal(raw, &sdk); err != nil {
		return "", err
	}
	name, _ := sdk["username"].(string)
	return name, nil
}

// buildExtraUnisdk 组装 confirm_login 里的 extra_unisdk_data。
//
// 里面有两份"同一份 SAUTH"：SAUTH_JSON 是原样的 JSON，
// SAUTH_STR 则是 k=v&k=v 拼接后再 base64（顺序无所谓）。
func buildExtraUnisdk(sauth map[string]any, userName, playerLevel, ts string, dev *device.ClientProfile, ch ChannelInfo) map[string]any {
	fields := map[string]any{
		"extra_data":       playerLevel,
		"get_access_token": ch.GetAccessToken,
		"sdk_udid":         dev.Udid,
		"realname":         ch.Realname,
	}
	for k, v := range sauth {
		fields[k] = v
	}
	fields["username"] = userName

	var pairs strings.Builder
	first := true
	for k, v := range fields {
		if !first {
			pairs.WriteByte('&')
		}
		first = false
		pairs.WriteString(k)
		pairs.WriteByte('=')
		pairs.WriteString(url.QueryEscape(fmt.Sprint(v)))
	}
	strBlob := base64.StdEncoding.EncodeToString([]byte(pairs.String()))

	jsonBlob, _ := json.Marshal(fields)
	jsonStr := base64.StdEncoding.EncodeToString(jsonBlob)

	return map[string]any{
		"SAUTH_STR":        strBlob,
		"SAUTH_JSON":       jsonStr,
		"anonymous":        "",
		"get_access_token": "0",
		"extra_data":       playerLevel,
		"timestamp":        ts,
		"realname":         `{"realname_type": 0, "duration": 0}`,
	}
}

// NeteaseChannelInfo 网易渠道（官方窗登录的号走这套身份参数）。
func NeteaseChannelInfo() ChannelInfo {
	return ChannelInfo{
		Login:          "netease",
		SDKVersion:     "4.21.0",
		GetAccessToken: "0",
		Realname:       `{"realname_type": 0, "duration": 0}`,
	}
}
