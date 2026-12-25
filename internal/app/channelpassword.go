package app

// 渠道的「协议型」登录（账号密码 / 短信）：不开窗，Go 侧直接跟渠道服务端对话。
//
// 与网页登录（channellogin.go）的区别只有一个：凭证是算出来的，不是从页面捡的。
// 所以落库前的 uni_sauth 校验、账号字段组装、保存流程完全复用同一套。

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"skylogin/internal/channel"
)

func init() {
	// 把 app 层的 4399 设备持久化加载器注入 channel 层，避免 channel 依赖 app。
	channel.M4399DeviceLoader = loadM4399Device
}

// StartChannelMethodLogin 用指定方式登录某个渠道（不开窗）。
//
// method 为空时按「账号密码」处理，兼容只认 password 的旧调用。
func StartChannelMethodLogin(key, method string) error {
	pv, ok := channel.Lookup(key)
	if !ok {
		return fmt.Errorf("不支持的渠道: %s", key)
	}
	want := channel.Kind(method)
	if want == "" {
		want = channel.KindPassword
	}
	var m channel.Method
	for _, x := range pv.Methods() {
		// method 既可以是 Kind（"qr"），也可以是方式名（"微信扫码"）。
		// 后者用来区分同类方式：应用宝的微信扫码和 QQ 扫码都是 KindQR，
		// 只按 Kind 取会永远落到第一个。
		if x.Kind() == want || (method != "" && x.Label() == method) {
			m = x
			break
		}
	}
	if m == nil {
		return fmt.Errorf("%s 不支持「%s」这种方式", pv.Label(), method)
	}

	tr := trackerOf(key)
	if !tr.begin(m.Hint()) {
		return fmt.Errorf("%s 登录已经在进行中", pv.Label())
	}

	go runChannelMethod(key, tr, m)
	return nil
}

// StartChannelPasswordLogin 只走账号密码，保留给旧调用点。
func StartChannelPasswordLogin(key string) error {
	return StartChannelMethodLogin(key, string(channel.KindPassword))
}

// runChannelMethod 跑一次 Method.Login，成功后校验并落库。
//
// 单独抽出来是为了让短信方式以后能复用同一套壳，不用再写一遍收尾逻辑。
func runChannelMethod(key string, tr *loginTracker, m channel.Method) {
	defer tr.finish()

	// 用户可能一直不填表单（或扫完码不确认），给个上限，别让 goroutine 永久挂着
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	// 注册取消入口：界面关掉对话框时要能立刻结束，否则 tracker 一直占着，
	// 用户在 5 分钟内既不能重新登录、也看不到新的二维码。
	registerChannelCancel(key, cancel)
	defer unregisterChannelCancel(key)

	cred, err := m.Login(ctx, &channelProgress{tr: tr, ask: askOf(key)})
	if err != nil {
		// 用户主动关掉对话框：这不是"失败"，别把 context canceled 甩给用户看
		if errors.Is(err, context.Canceled) {
			tr.set("idle", "已取消登录", "", "")
			logf("%s 登录已取消", channel.LabelOf(key))
			return
		}
		tr.set("failed", err.Error(), "", "")
		logf("%s 登录失败: %v", channel.LabelOf(key), err)
		return
	}

	creds := cred.Batch
	if len(creds) == 0 {
		creds = []channel.Cred{cred}
	}

	var saved []Account
	var firstErr error
	for _, item := range creds {
		acc, ferr := finalizeChannelCred(key, item)
		if ferr != nil {
			if firstErr == nil {
				firstErr = ferr
			}
			logf("%s 批量导入校验账号失败: %v", channel.LabelOf(key), ferr)
			continue
		}
		if serr := saveChannelAccount(acc); serr != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("保存账号失败: %w", serr)
			}
			logf("%s 批量保存账号失败: %v", channel.LabelOf(key), serr)
			continue
		}
		if item.Extra["savedUser"] != "" && item.Extra["savedPass"] != "" {
			if perr := saveAccountPassword(acc.PlayerID, item.Extra["savedUser"], item.Extra["savedPass"]); perr != nil {
				logf("%s 保存自动重登密码失败: %v", channel.LabelOf(key), perr)
			}
		}
		if item.Extra["masterOpenId"] != "" && item.Extra["vivoToken"] != "" {
			if verr := saveVivoMasterToken(acc.PlayerID, item.Extra["masterOpenId"], item.Extra["vivoToken"]); verr != nil {
				logf("%s 保存主账号会话凭证失败: %v", channel.LabelOf(key), verr)
			}
		}
		saved = append(saved, acc)
		logf("%s账号登录成功并已保存: %s (playerId=%s)", channel.LabelOf(key), acc.Name, acc.PlayerID)
	}
	if len(saved) == 0 {
		if firstErr == nil {
			firstErr = fmt.Errorf("未能保存任何%s账号", channel.LabelOf(key))
		}
		tr.set("failed", firstErr.Error(), "", "")
		return
	}
	lastAcc := saved[len(saved)-1]
	doneMsg := channel.LabelOf(key) + "账号登录成功，已保存"
	if len(saved) > 1 {
		doneMsg = fmt.Sprintf("已成功添加 %d 个%s账号", len(saved), channel.LabelOf(key))
	}
	tr.set("done", doneMsg, lastAcc.Name, lastAcc.PlayerID)
}

// finalizeChannelCred 把渠道给的 Cred 组装成可以落库的 Account。
//
// 落库前必须先过一遍 uni_sauth：那才是"这个凭证真能换到光遇登录态"的
// 唯一证据，光拿到渠道侧的 sid 不算数。
func finalizeChannelCred(key string, cred channel.Cred) (Account, error) {
	switch key {
	case channel.KeyUC:
		return finalizeUC(key, cred)
	case channel.KeyMyapp:
		return finalizeMyapp(key, cred)
	case channel.KeyVivo:
		return finalizeVivoProtocol(key, cred)
	case channel.KeyM4399:
		return finalizeM4399Protocol(key, cred)
	}
	return Account{}, fmt.Errorf("渠道 %s 还没有接协议登录的落库逻辑", channel.LabelOf(key))
}

// finalizeUC 九游：accountId 是账号唯一标识（PlayerID/UserID 均存 accountId，避免多小号撞 "0"），
// 发往网易 uni_sauth 时 sdkuid 仍固定传 "0"。
func finalizeUC(key string, cred channel.Cred) (Account, error) {
	accountID := cred.Extra["accountId"]
	if accountID == "" {
		return Account{}, fmt.Errorf("九游登录材料不完整（缺 accountId）")
	}
	if err := channelSAUTH(key, "0", cred.Secret); err != nil {
		// 网络不通时保留登录结果：凭证是刚登录拿到的，启动时还会再验一次
		if channel.IsNetwork(err) {
			logf("%s凭证在线验证暂时失败（%v），保留本次登录结果", channel.LabelOf(key), err)
		} else {
			return Account{}, err
		}
	}
	name := cred.Nickname
	if name == "" {
		name = accountID
	}
	method := "password"
	if cred.Method == channel.KindSMS {
		method = "sms"
	}
	a50dev, _ := ensureA50DeviceID()
	return Account{
		Name:         name,
		NickName:     name,
		Username:     maskVivoOrPhone(cred.Extra["savedUser"], name),
		Channel:      key,
		UserID:       accountID,
		PlayerID:     accountID,
		GameAuthSign: cred.Secret,
		RefreshToken: cred.Extra["refreshToken"],
		DeviceID:     a50dev,
		Source:       "ucpassword",
		LoginMethod:  method,
		CredState:    "ok",
		LastCheck:    time.Now().Unix(),
		UpdatedAt:    time.Now().Unix(),
	}, nil
}

// finalizeVivoProtocol vivo 纯协议：PlayerID/UserID 存小号 subOpenId，MasterOpenID 存主号 openid。
func finalizeVivoProtocol(key string, cred channel.Cred) (Account, error) {
	subOpenID := cred.UID
	if subOpenID == "" || cred.Secret == "" {
		return Account{}, fmt.Errorf("vivo 登录材料不完整（缺 subOpenId 或 openToken）")
	}
	if err := channelSAUTH(key, subOpenID, cred.Secret); err != nil {
		if channel.IsNetwork(err) {
			logf("vivo凭证在线验证暂时失败（%v），保留本次登录结果", err)
		} else {
			return Account{}, err
		}
	}
	name := cred.Nickname
	if name == "" {
		name = "vivo " + tailOf(subOpenID, 6)
	}
	method := "password"
	if cred.Method == channel.KindSMS {
		method = "sms"
	}
	username := strings.TrimSpace(cred.Extra["masterLabel"])
	if username == "" {
		username = maskVivoOrPhone(cred.Extra["savedUser"], name)
	}
	a50dev, _ := ensureA50DeviceID()
	now := time.Now().Unix()
	return Account{
		Name:              name,
		NickName:          name,
		Username:          username,
		Channel:           key,
		UserID:            subOpenID,
		PlayerID:          subOpenID,
		MasterOpenID:      cred.Extra["masterOpenId"],
		GameAuthSign:      cred.Secret,
		SavedUser:         strings.TrimSpace(cred.Extra["savedUser"]),
		DeviceID:          a50dev,
		Source:            "vivoprotocol",
		LoginMethod:       method,
		CredState:         "ok",
		VivoMasterCheckAt: now,
		VivoOpenTokenAt:   now,
		LastCheck:         now,
		UpdatedAt:         now,
	}, nil
}

// finalizeM4399Protocol 4399 纯协议（账密 / 微信扫码 / QQ 扫码）：
// GameAuthSign 存 state（uni_sauth 用），AccessToken 存 access_token（confirm_login 用），
// RefreshToken 存长效 refresh_token。
func finalizeM4399Protocol(key string, cred channel.Cred) (Account, error) {
	uid := cred.UID
	accessToken := cred.Extra["accessToken"]
	if uid == "" || cred.Secret == "" || accessToken == "" {
		return Account{}, fmt.Errorf("4399 登录材料不完整（缺 uid / state / access_token）")
	}
	if err := channelSAUTH(key, uid, cred.Secret); err != nil {
		if channel.IsNetwork(err) {
			logf("4399凭证在线验证暂时失败（%v），保留本次登录结果", err)
		} else {
			return Account{}, err
		}
	}
	name := cred.Nickname
	if name == "" {
		name = "4399 " + uid
	}
	method := "password"
	source := "m4399protocol"
	switch cred.Method {
	case channel.KindQR:
		method = "qrcode"
		source = "m4399qr"
	case channel.KindSMS:
		method = "sms"
		source = "m4399sms"
	}
	a50dev, _ := ensureA50DeviceID()
	return Account{
		Name:         name,
		NickName:     name,
		Username:     maskVivoOrPhone(cred.Extra["savedUser"], cred.Extra["username"]),
		Channel:      key,
		UserID:       uid,
		PlayerID:     uid,
		GameAuthSign: cred.Secret,
		AccessToken:  accessToken,
		RefreshToken: cred.Extra["refreshToken"],
		DeviceID:     a50dev,
		Source:       source,
		LoginMethod:  method,
		CredState:    "ok",
		LastCheck:    time.Now().Unix(),
		UpdatedAt:    time.Now().Unix(),
	}, nil
}



// ── 协议登录的取消入口 ──────────────────────────────────────────
//
// 扫码类流程（应用宝微信 / QQ）会一直阻塞等用户扫，最长 5 分钟。
// 用户关掉对话框必须能立刻结束，否则 tracker.begin 会一直拦着，
// 表现为"点了没反应"。

var (
	channelCancelsMu sync.Mutex
	channelCancels   = map[string]context.CancelFunc{}
)

func registerChannelCancel(key string, cancel context.CancelFunc) {
	channelCancelsMu.Lock()
	channelCancels[key] = cancel
	channelCancelsMu.Unlock()
}

func unregisterChannelCancel(key string) {
	channelCancelsMu.Lock()
	delete(channelCancels, key)
	channelCancelsMu.Unlock()
}

// StopChannelMethodLogin 取消正在进行的协议登录（关对话框时调）。
func StopChannelMethodLogin(key string) {
	channelCancelsMu.Lock()
	cancel := channelCancels[key]
	channelCancelsMu.Unlock()
	if cancel != nil {
		cancel()
	}
}




