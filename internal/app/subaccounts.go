package app

// 多身份（大小号）统一管理：支持从已有九游或 vivo 账号一键拉取同主号下的
// 全部游戏子账号，已添加的直接切换为当前，未添加的一键新增为独立账号行并继承
// 主账号凭证/密码与设备画像。

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"skylogin/internal/channel"
	"skylogin/internal/ucsdk"
)

// SubAccountItem 是前端「小号管理」弹窗展示的单条子身份信息。
type SubAccountItem struct {
	ID          string `json:"id"`
	Nickname    string `json:"nickname"`
	Added       bool   `json:"added"`
	ExistingKey string `json:"existingKey,omitempty"`
	IsCurrent   bool   `json:"isCurrent"`
	IsLastLogin bool   `json:"isLastLogin,omitempty"`
	Frozen      bool   `json:"frozen,omitempty"`
}

// ucTicketCache 短期缓存刚拉取的九游 serviceTicket，点选添加小号时不必二次打账密接口。
type ucTicketEntry struct {
	ticket  string
	expires time.Time
	single  *ucsdk.Session
}

var (
	ucTicketMu    sync.Mutex
	ucTicketCache = map[string]ucTicketEntry{}
)

// ListAccountSubAccounts 拉取指定账号所属主号下的全部子身份列表（支持九游与 vivo）。
func ListAccountSubAccounts(accountID string) (map[string]any, error) {
	list, err := loadAccounts()
	if err != nil {
		return nil, fmt.Errorf("读取账号列表失败: %w", err)
	}
	src, ok := findAccount(list, accountID)
	if !ok {
		return nil, fmt.Errorf("未找到该账号")
	}
	curKey := currentAccountKey()

	switch src.Channel {
	case channel.KeyVivo:
		return listVivoSubAccounts(list, src, curKey)
	case channel.KeyUC:
		return listUCSubAccounts(list, src, curKey)
	default:
		return nil, fmt.Errorf("当前渠道不支持小号管理")
	}
}

func listVivoSubAccounts(list []Account, src Account, curKey string) (map[string]any, error) {
	if !isVivoProtocolAccount(src) {
		return nil, fmt.Errorf("该 vivo 账号为旧版网页登录，请先用「账号密码（纯协议）」重新登录一次以启用小号管理")
	}
	vtoken, err := ensureVivoMasterToken(&src, false)
	if err != nil {
		return nil, fmt.Errorf("vivo 主会话校验失败：%w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	subs, err := vivoListSubsFn(ctx, vivoDeviceKey(src), src.MasterOpenID, vtoken)
	if err != nil {
		// 兜底：若刚过期，强制刷新主会话再拉一次
		if vtoken2, merr := ensureVivoMasterToken(&src, true); merr == nil {
			subs, err = vivoListSubsFn(ctx, vivoDeviceKey(src), src.MasterOpenID, vtoken2)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("拉取 vivo 小号列表失败：%w", err)
	}

	items := make([]SubAccountItem, 0, len(subs))
	for _, s := range subs {
		nick := strings.TrimSpace(s.Nickname)
		if nick == "" {
			nick = s.SubOpenID
		}
		item := SubAccountItem{
			ID:          s.SubOpenID,
			Nickname:    nick,
			IsLastLogin: s.IsLastLogin,
			Frozen:      s.FrozenFlag,
		}
		if ex, ok := findChannelSubRow(list, channel.KeyVivo, s.SubOpenID); ok {
			item.Added = true
			item.ExistingKey = accountKey(ex)
			item.IsCurrent = item.ExistingKey == curKey
			if ex.Name != "" {
				item.Nickname = displayName(ex)
			}
		}
		items = append(items, item)
	}
	return map[string]any{
		"channel":     channel.KeyVivo,
		"channelName": "vivo",
		"masterLabel": maskVivoOrPhone(src.SavedUser, src.MasterOpenID),
		"items":       items,
	}, nil
}

func listUCSubAccounts(list []Account, src Account, curKey string) (map[string]any, error) {
	mobile, pass, err := accountPassword(src)
	if err != nil {
		return nil, fmt.Errorf("该九游账号未保存账号密码，请使用「手机号 + 密码」重新登录后再管理小号")
	}
	accounts, ticket, single, err := channel.UCListSubAccounts(mobile, pass)
	if err != nil {
		if looksLikeWrongPassword(err.Error()) {
			clearPasswordIfMatches(mobile, pass)
		}
		return nil, fmt.Errorf("拉取九游子账号失败：%w", err)
	}

	ucTicketMu.Lock()
	ucTicketCache[mobile] = ucTicketEntry{
		ticket:  ticket,
		expires: time.Now().Add(3 * time.Minute),
		single:  single,
	}
	ucTicketMu.Unlock()

	items := make([]SubAccountItem, 0, len(accounts))
	for _, a := range accounts {
		nick := strings.TrimSpace(a.Remark)
		if nick == "" {
			nick = a.AccountID
		}
		item := SubAccountItem{
			ID:       a.AccountID,
			Nickname: nick,
		}
		if ex, ok := findChannelSubRow(list, channel.KeyUC, a.AccountID); ok {
			item.Added = true
			item.ExistingKey = accountKey(ex)
			item.IsCurrent = item.ExistingKey == curKey
			if ex.Name != "" {
				item.Nickname = displayName(ex)
			}
		}
		items = append(items, item)
	}
	return map[string]any{
		"channel":     channel.KeyUC,
		"channelName": "九游",
		"masterLabel": maskVivoOrPhone(mobile, src.PlayerID),
		"items":       items,
	}, nil
}

// AddOrSwitchSubAccount 添加或切换到同主号下的指定子账号。
//
// 若目标子账号已在本地列表中，直接设为当前账号并返回；
// 若尚未添加，则复用源账号的主凭证/密码完成换票与 uni_sauth 校验后存为独立账号行。
func AddOrSwitchSubAccount(sourceAccountID, subID, nickname string) (map[string]any, error) {
	subID = strings.TrimSpace(subID)
	if subID == "" {
		return nil, fmt.Errorf("未指定要添加的小号 ID")
	}
	list, err := loadAccounts()
	if err != nil {
		return nil, fmt.Errorf("读取账号列表失败: %w", err)
	}
	src, ok := findAccount(list, sourceAccountID)
	if !ok {
		return nil, fmt.Errorf("未找到源账号")
	}

	if ex, ok := findChannelSubRow(list, src.Channel, subID); ok {
		key := accountKey(ex)
		_ = setCurrent(key)
		return map[string]any{
			"key":     key,
			"name":    displayName(ex),
			"existed": true,
		}, nil
	}

	switch src.Channel {
	case channel.KeyVivo:
		return addVivoSubAccount(src, subID, nickname)
	case channel.KeyUC:
		return addUCSubAccount(src, subID, nickname)
	default:
		return nil, fmt.Errorf("当前渠道不支持添加小号")
	}
}

func addVivoSubAccount(src Account, subID, nickname string) (map[string]any, error) {
	vtoken, err := ensureVivoMasterToken(&src, false)
	if err != nil {
		return nil, fmt.Errorf("vivo 主会话不可用：%w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	openToken, err := vivoUseSubAccountFn(ctx, vivoDeviceKey(src), src.MasterOpenID, vtoken, subID)
	if err != nil {
		return nil, fmt.Errorf("换取小号凭证失败：%w", err)
	}
	if err := channelSAUTH(channel.KeyVivo, subID, openToken); err != nil && !channel.IsNetwork(err) {
		return nil, err
	}

	subNick := strings.TrimSpace(nickname)
	if subNick == "" {
		subNick = "vivo " + tailOf(subID, 6)
	}
	masterLabel := strings.TrimSpace(src.Username)
	if masterLabel == "" {
		masterLabel = maskVivoOrPhone(src.SavedUser, "")
	}
	name := channel.FormatSubAccountName(masterLabel, subNick)
	if name == "" {
		name = subNick
	}
	a50dev, _ := ensureA50DeviceID()
	now := time.Now().Unix()
	loginMethod := src.LoginMethod
	if loginMethod == "" {
		if hasSavedPassword(src) {
			loginMethod = "password"
		} else {
			loginMethod = "sms"
		}
	}
	acc := Account{
		Name:              name,
		NickName:          name,
		Username:          src.Username,
		Channel:           channel.KeyVivo,
		UserID:            subID,
		PlayerID:          subID,
		GameAuthSign:      openToken,
		MasterOpenID:      src.MasterOpenID,
		VivoToken:         src.VivoToken,
		SavedUser:         src.SavedUser,
		SavedPass:         src.SavedPass,
		DeviceID:          a50dev,
		Source:            "vivoprotocol",
		LoginMethod:       loginMethod,
		CredState:         "ok",
		VivoMasterCheckAt: src.VivoMasterCheckAt,
		VivoOpenTokenAt:   now,
		LastCheck:         now,
		UpdatedAt:         now,
	}
	if err := saveChannelAccount(acc); err != nil {
		return nil, fmt.Errorf("保存小号失败: %w", err)
	}
	logf("vivo 已一键添加同主号小号：%s (subOpenId=%s)", acc.Name, subID)
	return map[string]any{
		"key":     accountKey(acc),
		"name":    displayName(acc),
		"existed": false,
	}, nil
}

func addUCSubAccount(src Account, subID, nickname string) (map[string]any, error) {
	mobile, pass, err := accountPassword(src)
	if err != nil {
		return nil, fmt.Errorf("该九游账号未保存密码，无法一键添加小号")
	}

	var ticket string
	var cached *ucsdk.Session
	ucTicketMu.Lock()
	if ent, ok := ucTicketCache[mobile]; ok && time.Now().Before(ent.expires) {
		ticket = ent.ticket
		if ent.single != nil && ent.single.AccountID == subID {
			cached = ent.single
		}
	}
	ucTicketMu.Unlock()

	var sess *ucsdk.Session
	if cached != nil && cached.SID != "" {
		sess = cached
	} else {
		sess, err = channel.UCLoginSubAccount(mobile, pass, ticket, subID)
		if err != nil {
			return nil, fmt.Errorf("登录所选九游小号失败：%w", err)
		}
	}
	if sess == nil || sess.SID == "" {
		return nil, fmt.Errorf("九游未返回有效 sid")
	}
	if err := channelSAUTH(channel.KeyUC, "0", sess.SID); err != nil && !channel.IsNetwork(err) {
		return nil, err
	}

	subNick := strings.TrimSpace(nickname)
	if subNick == "" {
		subNick = strings.TrimSpace(sess.Account.Remark)
	}
	if subNick == "" {
		subNick = subID
	}
	name := channel.FormatSubAccountName(maskVivoOrPhone(mobile, src.Username), subNick)
	if name == "" {
		name = subNick
	}
	a50dev, _ := ensureA50DeviceID()
	acc := Account{
		Name:         name,
		NickName:     name,
		Username:     maskVivoOrPhone(mobile, name),
		Channel:      channel.KeyUC,
		UserID:       subID,
		PlayerID:     subID,
		GameAuthSign: sess.SID,
		RefreshToken: sess.RefreshToken,
		SavedUser:    src.SavedUser,
		SavedPass:    src.SavedPass,
		DeviceID:     a50dev,
		Source:       "ucpassword",
		LoginMethod:  "password",
		CredState:    "ok",
		LastCheck:    time.Now().Unix(),
		UpdatedAt:    time.Now().Unix(),
	}
	if err := saveChannelAccount(acc); err != nil {
		return nil, fmt.Errorf("保存九游小号失败: %w", err)
	}
	logf("九游已一键添加同主号小号：%s (accountId=%s)", acc.Name, subID)
	return map[string]any{
		"key":     accountKey(acc),
		"name":    displayName(acc),
		"existed": false,
	}, nil
}

func findChannelSubRow(list []Account, ch, subID string) (Account, bool) {
	for _, a := range list {
		if a.Channel == ch && a.CopyKey == "" && a.RowKey == "" && a.PlayerID == subID {
			return a, true
		}
	}
	return Account{}, false
}

func currentAccountKey() string {
	id, _ := currentID()
	return id
}

func maskVivoOrPhone(user, fallback string) string {
	s := strings.TrimSpace(user)
	if s == "" {
		return maskID(fallback)
	}
	if len(s) >= 7 {
		return s[:3] + "****" + s[len(s)-4:]
	}
	return s
}
