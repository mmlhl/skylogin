package app

// vivo 纯协议凭证保活、主会话合并续期与子账号按需换票。
//
// 协议分层与合并策略（基于 Phase 2 实测）：
//   1. 主会话层（vivotoken，按 MasterOpenID 合并）：
//      - 同一 vivo 主账号下的所有小号共享同一份 MasterOpenID + DPAPI 加密 VivoToken。
//      - 无论后台体检还是多开并发，同一个 MasterOpenID 在 vivoMasterCheckCooldown 内
//        只调用一次 POST /login/token/exchange.do，刷新结果立刻同步给同主号全部小号行。
//      - 仅当 exchange.do 返回 441（主会话彻底失效）时才尝试一次静默账密重登；
//        若服务端要求新设备短信/滑块验证，绝不自动发短信，直接返回需手动验证提示。
//   2. 子账号层（openToken，按 subOpenId 独立）：
//      - openToken 寿命约 1 小时，启动游戏前（或 uni_sauth 拒绝时）按即将启动的
//        subOpenId 调用一次 useSubAccount 即可秒换新票，零交互、零浏览器。

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"skylogin/internal/channel"
	"skylogin/internal/vivosdk"
)

const (
	// vivoMasterExchangeInterval 主会话 vivotoken 主动续期间隔（12 小时）。
	vivoMasterExchangeInterval = 12 * time.Hour
	// vivoMasterDedupeWindow 同主号并发/连续启动时的主会话验证内存去重窗（5 分钟）。
	vivoMasterDedupeWindow = 5 * time.Minute
	// vivoOpenTokenTTL 子账号 openToken 经验安全寿命（45 分钟内直接复用，超期主动换新）。
	vivoOpenTokenTTL = 45 * time.Minute
)

var (
	vivoMasterMu    sync.Mutex
	vivoMasterCache = map[string]vivoMasterCheckRecord{}

	// 便于单测注入替身
	vivoExchangeFn      = channel.VivoExchangeToken
	vivoUseSubAccountFn = channel.VivoUseSubAccount
	vivoListSubsFn      = channel.VivoListSubAccounts
	vivoSilentReloginFn = channel.VivoSilentReloginByPassword
	vivoCookieRefreshFn = channel.VivoCookieRefreshOpenToken
	vivoCookieCheckFn   = channel.VivoCookieCheck
)

type vivoMasterCheckRecord struct {
	checkedAt time.Time
	err       error
}

// resetVivoMasterCache 清空指定主账号的内存去重记录（用户手动刷新或单测时使用）。
func resetVivoMasterCache(masterOpenID string) {
	vivoMasterMu.Lock()
	if masterOpenID == "" {
		vivoMasterCache = map[string]vivoMasterCheckRecord{}
	} else {
		delete(vivoMasterCache, masterOpenID)
	}
	vivoMasterMu.Unlock()
}

// isVivoProtocolAccount 判断该 vivo 账号行是否拥有纯协议主会话凭证。
func isVivoProtocolAccount(acc Account) bool {
	return acc.Channel == channel.KeyVivo && acc.MasterOpenID != "" && acc.VivoToken != ""
}

// vivoDeviceKey 优先用主号登录名（手机号），缺失时退回 MasterOpenID，保证同主号共用同一设备画像。
func vivoDeviceKey(acc Account) string {
	if acc.SavedUser != "" {
		return acc.SavedUser
	}
	if acc.MasterOpenID != "" {
		return acc.MasterOpenID
	}
	return acc.PlayerID
}

// ensureVivoMasterToken 按 MasterOpenID 合并校验/续期 vivo 主会话 vivotoken。
//
// force 为 true 时跳过 5 分钟去重与 12 小时节流（例如 exchange 或 useSubAccount 刚失败、
// 或用户手动点刷新凭证）。成功后把最新 vivotoken 同步给同 MasterOpenID 的所有小号行，
// 并顺手更新 acc.VivoToken。
func ensureVivoMasterToken(acc *Account, force bool) (string, error) {
	if !isVivoProtocolAccount(*acc) {
		return "", fmt.Errorf("该 vivo 账号尚未使用纯协议登录")
	}
	vtoken, err := vivoMasterToken(*acc)
	if err != nil {
		return "", err
	}

	masterID := acc.MasterOpenID
	if !force {
		vivoMasterMu.Lock()
		rec, ok := vivoMasterCache[masterID]
		vivoMasterMu.Unlock()
		if ok && time.Since(rec.checkedAt) < vivoMasterDedupeWindow {
			if rec.err != nil {
				return "", rec.err
			}
			// 内存缓存认为主会话健康：从磁盘取可能被同主号其他行刚刷新的最新 vivotoken
			if list, lerr := loadAccounts(); lerr == nil {
				if fresh, fok := findAccount(list, accountKey(*acc)); fok && fresh.VivoToken != "" {
					if fv, ferr := vivoMasterToken(fresh); ferr == nil && fv != "" {
						acc.VivoToken = fresh.VivoToken
						return fv, nil
					}
				}
			}
			return vtoken, nil
		}
		if acc.CredState == "ok" && acc.VivoMasterCheckAt > 0 && time.Since(time.Unix(acc.VivoMasterCheckAt, 0)) < vivoMasterExchangeInterval {
			return vtoken, nil
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	sess, err := vivoExchangeFn(ctx, vivoDeviceKey(*acc), masterID, vtoken)
	if err == nil && sess != nil {
		newToken := sess.VivoToken
		if newToken == "" {
			newToken = vtoken
		}
		if enc, perr := protectSecret(newToken); perr == nil {
			acc.VivoToken = enc
		}
		acc.VivoMasterCheckAt = time.Now().Unix()
		syncVivoMasterToken(masterID, newToken)
		vivoMasterMu.Lock()
		vivoMasterCache[masterID] = vivoMasterCheckRecord{checkedAt: time.Now()}
		vivoMasterMu.Unlock()
		logf("vivo 主账号 %s：vivotoken 续期/验活成功（已同步同主号小号）", maskID(masterID))
		return newToken, nil
	}

	if err != nil && channel.IsNetwork(err) {
		logf("vivo账号 %s：网络不可达，跳过主会话续期（%v）", displayName(*acc), err)
		return vtoken, nil
	}

	// 441：主会话 vivotoken 彻底失效 → 尝试无头静默重登（仅 200 直通，绝不自动发短信）
	if errors.Is(err, vivosdk.ErrTokenExpired) && hasSavedPassword(*acc) {
		if nt, rerr := tryVivoSilentRelogin(ctx, acc); rerr == nil {
			vivoMasterMu.Lock()
			vivoMasterCache[masterID] = vivoMasterCheckRecord{checkedAt: time.Now()}
			vivoMasterMu.Unlock()
			return nt, nil
		} else {
			err = rerr
		}
	}

	vivoMasterMu.Lock()
	vivoMasterCache[masterID] = vivoMasterCheckRecord{checkedAt: time.Now(), err: err}
	vivoMasterMu.Unlock()
	return "", err
}

// tryVivoSilentRelogin 尝试用 DPAPI 保存的账密静默重登 vivo 主账号。
// 遇到新设备短信验证或滑块风控时直接返回明确提示，绝不自动发送验证码。
func tryVivoSilentRelogin(ctx context.Context, acc *Account) (string, error) {
	user, pass, err := accountPassword(*acc)
	if err != nil {
		return "", err
	}
	if !allowRelogin("vivo-master:" + acc.MasterOpenID) {
		return "", fmt.Errorf("vivo 主账号刚尝试过重登，本轮不再重试")
	}
	logf("vivo账号 %s：主会话已过期，尝试静默重登", displayName(*acc))
	sess, err := vivoSilentReloginFn(ctx, user, pass)
	if err != nil {
		if errors.Is(err, vivosdk.ErrNeedVerify) {
			return "", fmt.Errorf("vivo 主会话已过期且需要手动发送短信验证码，请点击刷新凭证")
		}
		if errors.Is(err, vivosdk.ErrNeedCaptcha) {
			return "", fmt.Errorf("vivo 主会话已过期且需要完成滑块验证，请点击刷新凭证")
		}
		if looksLikeWrongPassword(err.Error()) {
			clearPasswordIfMatches(user, pass)
			acc.SavedUser = ""
			acc.SavedPass = ""
		}
		return "", err
	}
	if sess == nil || sess.VivoToken == "" {
		return "", fmt.Errorf("vivo 静默重登未返回有效 vivotoken")
	}
	masterID := sess.OpenID
	if masterID == "" {
		masterID = acc.MasterOpenID
	}
	acc.MasterOpenID = masterID
	if enc, perr := protectSecret(sess.VivoToken); perr == nil {
		acc.VivoToken = enc
	}
	acc.VivoMasterCheckAt = time.Now().Unix()
	syncVivoMasterToken(masterID, sess.VivoToken)
	logf("vivo账号 %s：静默重登成功，已同步同主号全部小号", displayName(*acc))
	return sess.VivoToken, nil
}

// ensureVivoProtocolCredential 启动前为纯协议 vivo 小号准备最新可用的 openToken。
//
// 步骤：1) 合并校验/续期主会话 vivotoken（同主号 5 分钟内只验一次）；
//       2) 若当前小号的 openToken 缺失、状态异常或距上次换票超过 45 分钟，
//          为当前 subOpenId 单独调用一次 useSubAccount 换新票。
func ensureVivoProtocolCredential(acc *Account, forceSub bool) error {
	if !isVivoProtocolAccount(*acc) {
		return nil
	}
	vtoken, err := ensureVivoMasterToken(acc, false)
	if err != nil {
		if channel.IsNetwork(err) {
			return nil
		}
		markVivoMasterExpired(acc.MasterOpenID, acc.PlayerID, err.Error())
		return err
	}

	needSub := forceSub || acc.GameAuthSign == "" || acc.CredState != "ok" ||
		acc.VivoOpenTokenAt <= 0 || time.Since(time.Unix(acc.VivoOpenTokenAt, 0)) >= vivoOpenTokenTTL
	if !needSub {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	openToken, uerr := vivoUseSubAccountFn(ctx, vivoDeviceKey(*acc), acc.MasterOpenID, vtoken, acc.PlayerID)
	if uerr != nil && !channel.IsNetwork(uerr) {
		// 可能是主 vivotoken 刚过期导致 useSubAccount 失败：强制走一次主会话续期/重登后再试一次
		if vtoken2, merr := ensureVivoMasterToken(acc, true); merr == nil {
			openToken, uerr = vivoUseSubAccountFn(ctx, vivoDeviceKey(*acc), acc.MasterOpenID, vtoken2, acc.PlayerID)
		} else {
			uerr = merr
		}
	}
	if uerr != nil {
		if channel.IsNetwork(uerr) {
			logf("vivo账号 %s：网络不可达，暂时无法换取 openToken（%v）", displayName(*acc), uerr)
			return nil
		}
		expireChannelCredential(acc, "vivo登录已失效", "vivo_expired", "vivo登录已过期", uerr.Error())
		return uerr
	}

	now := time.Now().Unix()
	acc.GameAuthSign = openToken
	acc.CredState = "ok"
	acc.LastError = ""
	acc.VivoOpenTokenAt = now
	acc.LastCheck = now
	acc.UpdatedAt = now
	if serr := saveAccountKeepCurrent(*acc); serr != nil {
		logf("vivo账号 %s：保存新 openToken 失败: %v", displayName(*acc), serr)
	}
	logf("vivo账号 %s：已通过纯协议换取最新 openToken", displayName(*acc))
	return nil
}

// hasVivoCookies 判断该 vivo 账号是否保存了持久化网页 Cookie（例如 idv2sky 迁移账号）。
func hasVivoCookies(acc Account) bool {
	return acc.Channel == channel.KeyVivo && acc.VivoCookies != ""
}

func isVivoCookieTransient(err error) bool {
	return channel.IsNetwork(err) || errors.Is(err, channel.ErrVivoCookieTemporary)
}

// ensureVivoAccountCredential 统一处理 vivo 账号启动前/手动刷新凭证：
// 优先走纯协议主会话；若纯协议失败（非网络错误）且同账号还保有持久化 Cookie，
// 则自动回退到持久化 Cookie 纯 HTTP 换票。
func ensureVivoAccountCredential(acc *Account, forceSub bool) error {
	if isVivoProtocolAccount(*acc) {
		err := ensureVivoProtocolCredential(acc, forceSub)
		if err != nil && !channel.IsNetwork(err) && hasVivoCookies(*acc) {
			logf("vivo账号 %s：协议主会话失败（%v），尝试持久化 Cookie 兜底换票", displayName(*acc), err)
			return ensureVivoCookieCredential(acc, true)
		}
		return err
	}
	if hasVivoCookies(*acc) {
		return ensureVivoCookieCredential(acc, forceSub)
	}
	return nil
}

// ensureVivoCookieCredential 使用持久化网页 Cookie 纯 HTTP 静默换取最新 openToken，
// 并自动回写服务端通过 Set-Cookie 更新的会话 Cookie。
func ensureVivoCookieCredential(acc *Account, forceSub bool) error {
	if !hasVivoCookies(*acc) {
		return nil
	}
	needSub := forceSub || acc.GameAuthSign == "" || acc.CredState != "ok" ||
		acc.VivoOpenTokenAt <= 0 || time.Since(time.Unix(acc.VivoOpenTokenAt, 0)) >= vivoOpenTokenTTL
	if !needSub {
		return nil
	}
	store, err := vivoCookieStoreOf(*acc)
	if err != nil {
		expireChannelCredential(acc, "vivo登录已失效", "vivo_expired", "vivo登录已过期", err.Error())
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	openToken, updated, changed, err := vivoCookieRefreshFn(ctx, store, acc.PlayerID)
	if changed && updated != nil {
		if raw, merr := channel.MarshalVivoCookieStore(updated); merr == nil {
			if enc, perr := protectSecret(raw); perr == nil {
				acc.VivoCookies = enc
				_ = saveVivoCookies(accountKey(*acc), raw)
			}
		}
	}
	if err != nil {
		if isVivoCookieTransient(err) {
			logf("vivo账号 %s：服务暂时不可用或网络不可达，暂时无法通过 Cookie 换取 openToken（%v）", displayName(*acc), err)
			return nil
		}
		expireChannelCredential(acc, "vivo登录已失效", "vivo_expired", "vivo登录已过期", err.Error())
		return err
	}

	now := time.Now().Unix()
	acc.GameAuthSign = openToken
	acc.CredState = "ok"
	acc.LastError = ""
	acc.VivoOpenTokenAt = now
	acc.LastCheck = now
	acc.UpdatedAt = now
	if serr := saveAccountKeepCurrent(*acc); serr != nil {
		logf("vivo账号 %s：保存 Cookie 换取的新 openToken 失败: %v", displayName(*acc), serr)
	}
	logf("vivo账号 %s：已通过持久化 Cookie 纯 HTTP 换取最新 openToken", displayName(*acc))
	return nil
}

// checkVivoCookieAccount 纯 HTTP 验证持久化 vivo Cookie 活性，并在服务端更新 Set-Cookie 时回写。
func checkVivoCookieAccount(acc *Account) error {
	if !hasVivoCookies(*acc) {
		return nil
	}
	store, err := vivoCookieStoreOf(*acc)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	updated, changed, err := vivoCookieCheckFn(ctx, store)
	if changed && updated != nil {
		if raw, merr := channel.MarshalVivoCookieStore(updated); merr == nil {
			if enc, perr := protectSecret(raw); perr == nil {
				acc.VivoCookies = enc
				_ = saveVivoCookies(accountKey(*acc), raw)
			}
		}
	}
	return err
}

// markVivoMasterExpired 主会话失效时把同 MasterOpenID 的所有 vivo 小号一并标为 expired。
func markVivoMasterExpired(masterOpenID, fallbackPlayerID, reason string) {
	if masterOpenID == "" {
		setAccountCredState(fallbackPlayerID, "expired", reason)
		return
	}
	list, err := loadAccounts()
	if err != nil {
		setAccountCredState(fallbackPlayerID, "expired", reason)
		return
	}
	for _, a := range list {
		if a.Channel == channel.KeyVivo && a.MasterOpenID == masterOpenID {
			setAccountCredState(a.PlayerID, "expired", reason)
		}
	}
}
