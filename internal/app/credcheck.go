package app

// 凭证定时查看：后台静默地隔一段时间看一眼每个网易账号的凭证还在不在。
//
// 它做什么
//
//	每隔几小时，对每个网易账号走一次"现签票据"的流程（签出来就丢掉），
//	把结果写进账号的凭证状态：
//	  - 成功 → 标记 ok，更新 LastCheck
//	  - 失败 → 标记 expired，记下原因，界面上就会出现刷新入口
//
// 它不做什么
//
//	不替换 token、不改上下文、不动账号文件里除状态以外的东西。
//	也**不假设**这个动作能让凭证活得更久——只是"看一眼"。
//	如果哪天观察到定期访问确实影响了寿命，再另外记录，不要在代码或文案里下结论。
//
// 为什么值得跑
//
//	用户反馈"扫码的凭证老是过期"，而我们自己几乎不掉。差别可能在"用不用"：
//	本机十几个号天天在签票，用户可能一周才开一次。定时看一眼，至少能：
//	  1. 在凭证真的失效时立刻把状态标出来，而不是等用户点启动才发现
//	  2. 攒出一份"什么时候失效"的记录，回答"到底能活多久"

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"time"

	"skylogin/internal/channel"
	"skylogin/internal/device"
	"skylogin/internal/mpay"
)

const (
	// credCheckInterval 两次后台全量体检之间的间隔（4 小时）。
	credCheckInterval = 4 * time.Hour
	// credCheckFirstDelay 程序启动后先等 1 秒再起步，避免抢占首屏加载。
	credCheckFirstDelay = 1 * time.Second
	// credCheckCooldown 持久化冷却期（10 分钟）：近期确认有效的账号，短时间重开启动器不再重复联网。
	credCheckCooldown = 10 * time.Minute
	// credCheckGap 单个账号之间的轻量间隔，单线程串行避免一下子集中打接口。
	credCheckGap = 500 * time.Millisecond
)

// startCredCheck 在后台有序执行「旧会话续期 → 慢速轻量体检」（静默，不弹窗）。
func startCredCheck() {
	go func() {
		time.Sleep(credCheckFirstDelay)
		for {
			rollStaleTokens()
			checkAllCredentials()
			time.Sleep(credCheckInterval)
		}
	}()
}

// shouldSkipCredCheck 判断某个账号本轮是否可以跳过后台体检：
// 正在运行、或 10 分钟内刚确认有效的账号直接跳过（临近过期的微信除外）。
func shouldSkipCredCheck(a Account, now time.Time) bool {
	if accountRunning(accountKey(a)) {
		return true
	}
	if a.CredState != "ok" || a.LastCheck <= 0 {
		return false
	}
	if now.Sub(time.Unix(a.LastCheck, 0)) >= credCheckCooldown {
		return false
	}
	if a.Channel == channel.KeyMyapp && a.MyappCred != "" {
		var mc struct {
			LoginType string `json:"loginType"`
			ATKExpire int64  `json:"atkExpire"`
		}
		if json.Unmarshal([]byte(a.MyappCred), &mc) == nil && mc.LoginType == "wx" && mc.ATKExpire > 0 {
			if mc.ATKExpire-now.Unix() < int64((30 * time.Minute).Seconds()) {
				return false
			}
		}
	}
	return true
}

// checkNetEaseCredential 对网易账号做轻量级凭证验活，不再为体检白跑 6 步 channelMint 签废票。
func checkNetEaseCredential(a Account) error {
	var verr error
	if a.MpayToken != "" {
		verr = validateNetEaseToken(a)
		if verr == nil {
			return nil
		}
		if credUnverified(verr) {
			return verr
		}
	}
	// MpayToken 失效或缺失时：寄宿号尝试用宿主记住槽续期，平台号尝试验证 A50Token
	if _, ok := slotBindingOf(a.UserID); ok && healHostedCred(a) {
		return nil
	}
	if a.A50Token != "" && platformCodeOf(a.Region) == "" {
		a50Dev := a.A50DeviceID
		if a50Dev == "" {
			a50Dev = a.DeviceID
		}
		if _, err := mpay.New().GetUserInfo(a.A50Token, a.UserID, a50Dev, a50Long, a50Short); err == nil {
			return nil
		} else if credUnverified(credErrFrom(err)) {
			return credErrFrom(err)
		}
	}
	if verr != nil {
		return verr
	}
	return errCredExpired
}

// checkAllCredentials 在后台慢速、轻量地检查账号凭证是否过期。
func checkAllCredentials() {
	list, err := loadAccounts()
	if err != nil || len(list) == 0 {
		return
	}
	dev, derr := device.LoadOrCreateClient(filepath.Join(dataDir(), "sdk_device.json"))
	if derr != nil {
		logf("凭证查看：设备标识不可用，跳过本轮")
		return
	}

	now := time.Now()
	checked, skipped, bad, relogin := 0, 0, 0, 0
	// 同主号多身份合并去重表：
	//   - vivoMasterDone：同一 MasterOpenID 本轮只调一次 exchange.do 验证/续期主会话，
	//     子账号复用主会话结论（各自 openToken 仅约 1h 寿命，留待启动前按需 useSubAccount 换新）。
	//   - ucMasterBadPwd：同一手机号下任一小号密码失效时，同手机号其余小号本轮不再撞密码防风控。
	vivoMasterDone := map[string]error{}
	ucMasterBadPwd := map[string]bool{}
	// 网易多渠道副本（如同一网易号的安卓/iOS 副本）共享同一份通行证凭证：
	// 本轮按 PlayerID 去重，避免原件自动重登恢复后，后续副本行仍拿循环开始前的旧快照
	// 去验活并把原件与副本一并误覆写回 expired。
	neteaseDone := map[string]bool{}
	for _, a := range list {
		if shouldSkipCredCheck(a, now) {
			skipped++
			continue
		}
		switch a.Channel {
		case channel.KeyUC:
			if (a.RefreshToken == "" || a.GameAuthSign == "") && !hasSavedPassword(a) {
				continue
			}
			if a.SavedUser != "" && ucMasterBadPwd[a.SavedUser] && (a.RefreshToken == "" || a.GameAuthSign == "") {
				continue
			}
			checked++
			if uerr := ensureUCCredential(&a); uerr != nil {
				bad++
				if a.SavedUser != "" && looksLikeWrongPassword(uerr.Error()) {
					ucMasterBadPwd[a.SavedUser] = true
				}
				logf("凭证查看：%s 九游保活失败（%v）", displayName(a), uerr)
			} else {
				markAccountChecked(accountKey(a), "ok", "")
			}
			time.Sleep(credCheckGap)
			continue
		case channel.KeyM4399, channel.KeyBili, channel.KeyMyapp:
			if a.GameAuthSign == "" && a.MyappCred == "" && !(a.Channel == channel.KeyM4399 && hasSavedPassword(a)) {
				continue
			}
			checked++
			if cerr := ensureChannelCredential(&a); cerr != nil {
				bad++
				logf("凭证查看：%s %s保活失败（%v）", displayName(a), channel.LabelOf(a.Channel), cerr)
			} else {
				markAccountChecked(accountKey(a), "ok", "")
			}
			time.Sleep(credCheckGap)
			continue
		case channel.KeyVivo:
			if isVivoProtocolAccount(a) {
				checked++
				merr, seen := vivoMasterDone[a.MasterOpenID]
				if !seen {
					_, merr = ensureVivoMasterToken(&a, false)
					vivoMasterDone[a.MasterOpenID] = merr
					time.Sleep(credCheckGap)
				}
				if merr != nil {
					if !channel.IsNetwork(merr) && hasVivoCookies(a) {
						cerr := checkVivoCookieAccount(&a)
						if cerr == nil || isVivoCookieTransient(cerr) {
							if cerr == nil {
								markAccountChecked(accountKey(a), "ok", "")
							}
							continue
						}
						merr = cerr
					}
					if !channel.IsNetwork(merr) && !isVivoCookieTransient(merr) {
						bad++
						markAccountChecked(accountKey(a), "expired", merr.Error())
						logf("凭证查看：%s vivo 主会话保活失败（%v）", displayName(a), merr)
					}
				} else {
					markAccountChecked(accountKey(a), "ok", "")
				}
				continue
			}
			if hasVivoCookies(a) {
				checked++
				if cerr := checkVivoCookieAccount(&a); cerr != nil {
					if !isVivoCookieTransient(cerr) {
						bad++
						markAccountChecked(accountKey(a), "expired", cerr.Error())
						logf("凭证查看：%s vivo Cookie 校验失败（%v）", displayName(a), cerr)
					}
				} else {
					markAccountChecked(accountKey(a), "ok", "")
				}
				time.Sleep(credCheckGap)
				continue
			}
			continue
		}
		if a.Channel != "netease" {
			// 华为账号轻刷新：无凭证时跳过
			if a.ServiceToken == "" && a.RefreshToken == "" {
				continue
			}
			checked++
			if _, rerr := refreshFn(a); rerr != nil {
				if !channel.IsNetwork(rerr) && a.Source == "channelscan" {
					bad++
					markAccountChecked(accountKey(a), "expired", rerr.Error())
					logf("凭证查看：%s 华为凭证失效（%v）", displayName(a), rerr)
				}
			} else {
				markAccountChecked(accountKey(a), "ok", "")
			}
			time.Sleep(credCheckGap)
			continue
		}
		if a.MpayToken == "" && a.A50Token == "" {
			continue
		}
		if a.PlayerID != "" {
			if neteaseDone[a.PlayerID] {
				continue
			}
			neteaseDone[a.PlayerID] = true
		}
		checked++
		if terr := checkNetEaseCredential(a); terr != nil {
			if credUnverified(terr) {
				logf("凭证查看：%s 暂时无法确认（%v），保持原状态", displayName(a), terr)
				time.Sleep(credCheckGap)
				continue
			}
			if relogin < maxReloginPerRound && hasSavedPassword(a) {
				relogin++
				if fresh, rerr := autoReloginAndVerify(a, dev); rerr == nil {
					setAccountCredState(a.PlayerID, "ok", "")
					logf("凭证查看：%s 已自动重登恢复", displayName(fresh))
					time.Sleep(credCheckGap)
					continue
				} else {
					logf("凭证查看：%s 自动重登没成功（%v）", displayName(a), rerr)
				}
			}
			bad++
			setAccountCredState(a.PlayerID, "expired", terr.Error())
			logf("凭证查看：%s 不可用（%v）", displayName(a), terr)
		} else {
			setAccountCredState(a.PlayerID, "ok", "")
			logf("凭证查看：%s 可用", displayName(a))
		}
		time.Sleep(credCheckGap)
	}
	if checked > 0 || skipped > 0 {
		logf("凭证查看完成：本次检查 %d 个（10 分钟冷却跳过 %d 个），%d 个不可用（自动重登 %d 次）", checked, skipped, bad, relogin)
	}
}

// maxReloginPerRound 是一轮凭证查看里最多自动重登几个账号。
const maxReloginPerRound = 2

// autoReloginAndVerify 自动重登，并用新凭证真的签一次票确认可用。
// 光看"登录成功"不够：服务端可能给出一个换不了票的凭证。
func autoReloginAndVerify(acc Account, dev *device.ClientProfile) (Account, error) {
	// 走同一套冷却：mintTicket 里已经重登过的号，这里不该再来一次。
	// 两处都重登的话，同一个号一轮里会登录两遍，白打接口还更容易触发风控。
	if !allowRelogin(reloginKey(acc)) {
		return acc, errors.New("刚自动重登过，本轮不再重试")
	}
	if _, err := autoRelogin(acc); err != nil {
		return acc, err
	}
	fresh, ok := reloadSameAccount(acc)
	if !ok {
		return acc, errors.New("重登后账号不见了")
	}
	if _, _, err := mintTicket(fresh, dev); err != nil {
		return fresh, err
	}
	return fresh, nil
}
