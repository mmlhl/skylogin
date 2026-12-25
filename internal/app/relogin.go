package app

// 界面上的「刷新凭证」。
//
// 以前这个按钮对网易账号一律弹登录框，让用户再输一次账号密码——哪怕这个号
// 早就把密码存下来了。既然存了，就该直接重登；只有没存密码的号（扫码进来的、
// 官方登录窗进来的）才需要用户动手。
//
// 两种情况都走这里，返回值告诉界面这次是"静默重登成功"还是"得请用户输入"。

import (
	"fmt"

	"skylogin/internal/channel"
)

// ReloginAccount 用保存的密码给某个账号自动重登一次。
//
// 返回 errNoSavedPassword 表示这个号没存密码，调用方应该转成"弹输入框"。
func ReloginAccount(accountID string) (map[string]any, error) {
	list, err := loadAccounts()
	if err != nil {
		return nil, fmt.Errorf("读账号失败: %w", err)
	}
	acc, ok := findAccount(list, accountID)
	if !ok {
		return nil, fmt.Errorf("没找到这个账号")
	}
	if acc.Channel == channel.KeyUC {
		if !hasSavedPassword(acc) {
			return nil, errNoSavedPassword
		}
		resetReloginThrottle(accountKey(acc))
		if err := autoReloginUC(&acc); err != nil {
			return nil, err
		}
		freshList, _ := loadAccounts()
		fresh, _ := findAccount(freshList, accountKey(acc))
		if fresh.PlayerID == "" {
			fresh = acc
		}
		setAccountCredState(acc.PlayerID, "ok", "")
		return map[string]any{
			"name": displayName(fresh),
		}, nil
	}
	if acc.Channel == channel.KeyVivo {
		resetVivoMasterCache(acc.MasterOpenID)
		resetReloginThrottle("vivo-master:" + acc.MasterOpenID)
		switch {
		case isVivoProtocolAccount(acc):
			if err := ensureVivoProtocolCredential(&acc, true); err != nil {
				return nil, err
			}
		case hasVivoCookies(acc):
			if err := ensureVivoCookieCredential(&acc, true); err != nil {
				return nil, err
			}
		default:
			return nil, errNoSavedPassword
		}
		freshList, _ := loadAccounts()
		fresh, _ := findAccount(freshList, accountKey(acc))
		if fresh.PlayerID == "" {
			fresh = acc
		}
		setAccountCredState(acc.PlayerID, "ok", "")
		return map[string]any{
			"name": displayName(fresh),
		}, nil
	}
	if acc.Channel == channel.KeyM4399 {
		if hasSavedPassword(acc) {
			resetReloginThrottle(accountKey(acc))
			if err := autoReloginM4399(&acc); err != nil {
				return nil, err
			}
			freshList, _ := loadAccounts()
			fresh, _ := findAccount(freshList, accountKey(acc))
			if fresh.PlayerID == "" {
				fresh = acc
			}
			setAccountCredState(acc.PlayerID, "ok", "")
			return map[string]any{
				"name": displayName(fresh),
			}, nil
		}
		if err := ensureM4399Credential(&acc); err != nil {
			return nil, errNoSavedPassword
		}
		return map[string]any{
			"name": displayName(acc),
		}, nil
	}
	if acc.Channel != "netease" {
		return nil, fmt.Errorf("这个渠道不支持自动重登")
	}
	if !hasSavedPassword(acc) {
		// 被寄宿的号没存密码也能静默续期：槽位票不需要它自己的 token
		// （2026-11-11 实测，见 rolltoken.go 的 rollHostedToken）。
		// 这比让用户重新扫一次省事得多，所以先试寄宿，再谈弹输入框。
		if healHostedCred(acc) {
			fresh, _ := findAccountByUserID(acc.UserID)
			return map[string]any{
				"name":   displayName(fresh),
				"hosted": true,
			}, nil
		}
		return nil, errNoSavedPassword
	}

	// 用户主动点了刷新：把自动重登的冷却清掉，别让"刚试过一次"挡住他。
	resetReloginThrottle(accountKey(acc))
	if _, err := autoRelogin(acc); err != nil {
		return nil, err
	}
	// 平台凭证另补一份：宿主资格只看它，缺了这个号就提供不了寄宿槽，
	// 住在它槽里的扫码号会跟着失效。
	canHost := ensureHostCred(acc)

	fresh, _ := findAccountByUserID(acc.UserID)
	setAccountCredState(acc.UserID, "ok", "")
	return map[string]any{
		"name":    displayName(fresh),
		"canHost": canHost,
	}, nil
}

// ShouldPromptForPassword 判断"刷新这个账号"要不要弹输入框。
//
// 存过密码的号直接重登，不用打扰用户；没存的（扫码 / 官方登录窗）只能让
// 用户自己输一次——这也是这些号以后能被自动续期的唯一办法。
func ShouldPromptForPassword(accountID string) bool {
	list, err := loadAccounts()
	if err != nil {
		return true
	}
	acc, ok := findAccount(list, accountID)
	if !ok {
		return true
	}
	return !hasSavedPassword(acc)
}
