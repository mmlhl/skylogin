package vivosdk

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// SMSOpts 是短信验证码发送与滑块风控重试的可选参数。
type SMSOpts struct {
	SeqNo      string
	RiskTicket string
	ConstID    string
}

// SendSMSLoginCode 发送联运短信登录验证码（POST /login/verCodeLogin, requestType=1）。
// 若触发滑块风控（code=10110/10300/10303），返回 seqNo、CaptchaChallenge（其中 Stoken 携带 seqNo）与 ErrNeedCaptcha。
func (c *Client) SendSMSLoginCode(ctx context.Context, phone string, opts SMSOpts) (string, *CaptchaChallenge, error) {
	phone = strings.TrimSpace(phone)
	if phone == "" {
		return "", nil, errors.New("手机号不能为空")
	}

	params := c.smsCommonParams()
	params["requestType"] = "1"
	params["account"] = phone
	if opts.SeqNo != "" {
		params["seqNo"] = opts.SeqNo
	}
	if opts.RiskTicket != "" {
		params["riskTicket"] = opts.RiskTicket
	}
	if opts.ConstID != "" {
		// 联运短信接口风控重提字段名为小写 d 的 constId。
		params["constId"] = opts.ConstID
	}

	var resp verCodeLoginResponse
	if err := c.postForm(ctx, c.jointWebURL(), "/login/verCodeLogin", params, &resp); err != nil {
		return "", nil, err
	}

	codeStr := resp.statusCode()
	seqNo := resp.seqNo()
	switch codeStr {
	case "10147", "10209", "0", "200":
		return seqNo, nil, nil
	case "10110", "10300", "10303":
		return seqNo, resp.toCaptchaChallenge(codeStr, seqNo), ErrNeedCaptcha
	default:
		return "", nil, formatVerCodeError("发送短信验证码失败", codeStr, resp.Msg)
	}
}

// LoginBySMS 使用手机号与短信验证码完成联运登录（POST /login/verCodeLogin, requestType=2）。
func (c *Client) LoginBySMS(ctx context.Context, phone, seqNo, smsCode string) (*Session, error) {
	phone = strings.TrimSpace(phone)
	if phone == "" {
		return nil, errors.New("手机号不能为空")
	}
	smsCode = strings.TrimSpace(smsCode)
	if smsCode == "" {
		return nil, errors.New("短信验证码不能为空")
	}

	params := c.smsCommonParams()
	params["requestType"] = "2"
	params["account"] = phone
	params["seqNo"] = strings.TrimSpace(seqNo)
	params["smsVerifyCode"] = smsCode

	var resp verCodeLoginResponse
	if err := c.postForm(ctx, c.jointWebURL(), "/login/verCodeLogin", params, &resp); err != nil {
		return nil, err
	}

	codeStr := resp.statusCode()
	if codeStr != "0" && codeStr != "200" {
		return nil, formatVerCodeError("短信验证码登录失败", codeStr, resp.Msg)
	}
	return resp.toSession(), nil
}

func (c *Client) jointWebURL() string {
	if c.JointWebURL != "" {
		return c.JointWebURL
	}
	return JointDomain
}

// smsCommonParams 构造 /login/verCodeLogin 所需的公共业务与设备参数（不包含 functionFlag）。
func (c *Client) smsCommonParams() map[string]string {
	params := c.commonParams()
	params["areaCode"] = "86"
	params["countryCode"] = "CN"
	params["regionCode"] = "CN"
	params["detail"] = "verify_code_login"
	params["platform"] = "app"
	params["timeStamp"] = strconv.FormatInt(time.Now().UnixMilli(), 10)
	params["nounce"] = randomDigits8()
	params["pkgName"] = PkgName
	return params
}

// randomDigits8 生成 8 位十进制随机数字串，用于请求防重放 nounce。
func randomDigits8() string {
	var buf [4]byte
	if _, err := rand.Read(buf[:]); err == nil {
		n := binary.BigEndian.Uint32(buf[:]) % 100000000
		return fmt.Sprintf("%08d", n)
	}
	return fmt.Sprintf("%08d", time.Now().UnixNano()%100000000)
}

func formatVerCodeError(prefix, code, msg string) error {
	if msg == "" {
		return fmt.Errorf("%s（code=%s）", prefix, code)
	}
	return fmt.Errorf("%s（code=%s）：%s", prefix, code, msg)
}

type verCodeLoginResponse struct {
	Code      flexString        `json:"code"`
	RetCode   flexString        `json:"retcode"`
	Stat      flexString        `json:"stat"`
	Msg       string            `json:"msg"`
	SeqNo     string            `json:"seqNo"`
	Stoken    string            `json:"stoken"`
	PicURL    string            `json:"picUrl"`
	SDKURL    string            `json:"sdkUrl"`
	SDKParams json.RawMessage   `json:"sdkParams"`
	OpenID    string            `json:"openid"`
	VivoToken string            `json:"vivotoken"`
	AuthToken string            `json:"authtoken"`
	SK        string            `json:"sk"`
	UUID      string            `json:"uuid"`
	Name      string            `json:"name"`
	Nickname  string            `json:"nickname"`
	PhoneNum  string            `json:"phonenum"`
	Email     string            `json:"email"`
	Data      *verCodeLoginData `json:"data"`
}

type verCodeLoginData struct {
	SeqNo     string          `json:"seqNo"`
	Stoken    string          `json:"stoken"`
	PicURL    string          `json:"picUrl"`
	SDKURL    string          `json:"sdkUrl"`
	SDKParams json.RawMessage `json:"sdkParams"`
	OpenID    string          `json:"openid"`
	VivoToken string          `json:"vivotoken"`
	AuthToken string          `json:"authtoken"`
	SK        string          `json:"sk"`
	UUID      string          `json:"uuid"`
	Name      string          `json:"name"`
	Nickname  string          `json:"nickname"`
	PhoneNum  string          `json:"phonenum"`
	Email     string          `json:"email"`
}

func (r verCodeLoginResponse) statusCode() string {
	return firstNonEmpty(r.Code.String(), r.RetCode.String(), r.Stat.String())
}

func (r verCodeLoginResponse) seqNo() string {
	if r.Data != nil && r.Data.SeqNo != "" {
		return r.Data.SeqNo
	}
	return r.SeqNo
}

func (r verCodeLoginResponse) toCaptchaChallenge(codeStr, seqNo string) *CaptchaChallenge {
	var dataSeq, dataStoken, dataPic, dataSDK string
	var dataSDKParams json.RawMessage
	if r.Data != nil {
		dataSeq = r.Data.SeqNo
		dataStoken = r.Data.Stoken
		dataPic = r.Data.PicURL
		dataSDK = r.Data.SDKURL
		dataSDKParams = r.Data.SDKParams
	}

	picURL := firstNonEmpty(dataPic, r.PicURL)
	sdkURL := firstNonEmpty(dataSDK, r.SDKURL)
	sdkParams := parseRawSDKParams(dataSDKParams)
	if sdkParams == nil {
		sdkParams = parseRawSDKParams(r.SDKParams)
	}
	if picURL != "" && (sdkURL == "" || sdkParams == nil) {
		parsedURL, parsedParams := parsePicURL(picURL)
		if sdkURL == "" {
			sdkURL = parsedURL
		}
		if sdkParams == nil {
			sdkParams = parsedParams
		}
	}

	return &CaptchaChallenge{
		// 在 Stoken 中携带 seqNo，便于调用方通过统一滑块流程回传。
		Stoken:    firstNonEmpty(seqNo, dataSeq, dataStoken, r.Stoken),
		PicURL:    picURL,
		SDKURL:    sdkURL,
		Stat:      codeStr,
		Msg:       r.Msg,
		SDKParams: sdkParams,
	}
}

func (r verCodeLoginResponse) toSession() *Session {
	d := r.Data
	if d == nil {
		d = &verCodeLoginData{}
	}
	return &Session{
		OpenID:    firstNonEmpty(d.OpenID, r.OpenID),
		VivoToken: firstNonEmpty(d.VivoToken, d.AuthToken, r.VivoToken, r.AuthToken),
		SK:        firstNonEmpty(d.SK, r.SK),
		UUID:      firstNonEmpty(d.UUID, r.UUID),
		Name:      firstNonEmpty(d.Name, r.Name),
		Nickname:  firstNonEmpty(d.Nickname, r.Nickname),
		PhoneNum:  firstNonEmpty(d.PhoneNum, r.PhoneNum),
		Email:     firstNonEmpty(d.Email, r.Email),
	}
}

func parseRawSDKParams(raw json.RawMessage) map[string]any {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var out map[string]any
	if trimmed[0] == '{' {
		if json.Unmarshal(trimmed, &out) == nil {
			return out
		}
		return nil
	}
	if trimmed[0] == '"' {
		var inner string
		if json.Unmarshal(trimmed, &inner) == nil && strings.TrimSpace(inner) != "" {
			if json.Unmarshal([]byte(inner), &out) == nil {
				return out
			}
		}
	}
	return nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
