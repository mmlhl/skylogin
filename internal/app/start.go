package app

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"skylogin/internal/channel"
	"skylogin/internal/device"
	"skylogin/internal/fever"
	"skylogin/internal/mpay"
	"skylogin/internal/profile"
	"skylogin/internal/web"
	"skylogin/internal/win"
)

var (
	hostMu sync.Mutex
	host   *fever.Host
	// launchInFlight 非阻塞单飞锁：防止网络预检/取票期间用户连点触发并发启动。
	launchInFlight atomic.Bool
)

// tryBeginLaunch 尝试占用启动单飞锁；已有启动流程进行中时立即返回 false。
func tryBeginLaunch() (func(), bool) {
	if !launchInFlight.CompareAndSwap(false, true) {
		return nil, false
	}
	return func() { launchInFlight.Store(false) }, true
}

// 下面这些变量可以被测试替换，方便在没有网络、没有真游戏的环境里做端到端验证。
var (
	launcherPIDFn   = fever.LauncherPID
	killLauncherFn  = fever.KillLauncher
	findSkyFn       = fever.FindSky
	startSkyFn      = fever.StartSkyAuto
	startSkyPidFn   = func(exe string) (*os.Process, error) { return fever.StartSky(exe) }
	refreshFn       = refreshAccount
	newTicketSource = func() ticketSource { return hostedTicket{} }
	buildPayloadFn  = buildPayload
	hostClassFn     = func() string { return fever.DefaultClassName }
	// mintOnceFn 是"单轮签票"的入口，多开预检用它判断能不能出票。
	// 单独抽成变量是为了让测试能在不联网的情况下验证"被寄宿的号不该被踢掉"。
	mintOnceFn = mintTicketOnce
	// precheckMintOtherFn 为渠道服与华为账号在多开/组预检阶段真签一张票，测试可注入替身。
	precheckMintOtherFn = mintNonNetEaseTicket
)

// ticketSource 抽象"取一次性票据"，便于测试注入。
type ticketSource interface {
	Login(payload map[string]string) (string, map[string]any, error)
}

// launchGame 是界面上「启动光遇」按钮的完整流程：
// 刷新凭证 → 取一次性票据 → 关闭发烧平台 → 冒充它 → 启动游戏。
func launchGame() (string, error) {
	acc, err := pickAccount()
	if err != nil {
		logf("单开启动失败（选账号）: %v", err)
		return "", err
	}
	return launchAccount(acc)
}

// launchAccount 用指定账号走一遍单开流程。
//
// 从 launchGame 里拆出来的原因：启动组里可能只有一个账号（典型是"全屏挂机"），
// 它也必须能启动，但不能靠"把当前账号临时切过去"来实现——那会改用户的选中项。
func launchAccount(acc Account) (msg string, err error) {
	defer func() {
		if err != nil {
			logf("单开启动失败（%s）: %v", displayName(acc), err)
		}
	}()

	releaseLaunch, ok := tryBeginLaunch()
	if !ok {
		return "", fmt.Errorf("正在启动游戏中，请稍候（上一次启动请求尚未完成）")
	}
	defer releaseLaunch()

	// 同一账号已在运行时直接拦截，避免顶掉自己；不同账号允许在已有客户端运行时直接追加启动。
	reapDeadClients()
	if accountRunning(accountKey(acc)) {
		return "", fmt.Errorf("账号 %s 已经在运行了，不能重复启动", displayName(acc))
	}
	dev, derr := device.LoadOrCreateClient(filepath.Join(dataDir(), "sdk_device.json"))
	if derr != nil {
		return "", derr
	}
	exe := resolveSkyPath()
	if exe == "" {
		return "", fmt.Errorf("没有找到光遇主程序，请在设置里手动选择 sky.exe")
	}
	if _, serr := os.Stat(exe); serr != nil {
		return "", fmt.Errorf("找不到光遇主程序: %s（可在 %s 里填写 sky_exe）",
			exe, filepath.Join(dataDir(), "config.json"))
	}

	logf("账号: %s (玩家ID %s)", acc.NickName, acc.PlayerID)

	// 渠道账号：启动前做凭证保活（能静默续期就续期，全失败才拦下）
	//
	// 应用宝（myapp）也走这条路：它没有华为的 ST，硬走 refreshFn 只会报
	// "账号没有保存 ST"，然后拿空凭证去组登录包，启动必然失败。
	if acc.Channel == channel.KeyBili || acc.Channel == channel.KeyM4399 ||
		acc.Channel == channel.KeyVivo || acc.Channel == channel.KeyUC || acc.Channel == channel.KeyMyapp {
		if cerr := ensureChannelCredential(&acc); cerr != nil {
			return "", cerr
		}
		logf("%s账号 %s：凭证就绪", channel.LabelOf(acc.Channel), acc.Username)
	} else if acc.Channel != "netease" {
		// 华为账号才需要刷新 ST / 生成登录包；网易账号走 token 现签票
		if acc.UnisdkData != "" {
			// 渠道服扫码（vivo 这类）存的是整包凭证，没有独立的刷新接口：
			// 直接拿它组登录包，真失效了 buildPayload 会报错，界面提示重扫。
			logf("渠道服扫码账号：使用保存的整包凭证")
		} else if refreshed, rerr := refreshFn(acc); rerr == nil {
			acc = refreshed
			logf("凭证已刷新")
		} else if acc.Source == "channelscan" {
			// 渠道服扫码的号只有 accessToken 一把钥匙，它过期了就只能重扫，
			// 不能像 ST 那样"先拿旧的凑合"——旧的 ts 只有 10 分钟，必失败。
			// 但网络不通时我们对凭证一无所知，不能据此判它过期。
			if channel.IsNetwork(rerr) {
				logf("%s：网络不可达，无法验证渠道凭证，保持原状态（%v）", displayName(acc), rerr)
			} else {
				logf("%s：渠道凭证已失效（%v），需要重新扫码", displayName(acc), rerr)
				expireChannelCredential(&acc, "渠道凭证已失效", "huawei_expired", "需要重新扫码", "请重新扫码添加")
				return "", rerr
			}
		} else {
			logf("凭证刷新失败，继续使用本地缓存: %v", rerr)
		}
	}

	// 网易账号不需要华为那套登录包（没有 ST 也没关系），直接跳到发票
	var payload struct{ Body map[string]string }
	if acc.Channel != "netease" {
		p, _, perr := buildPayloadFn(acc, dev)
		// vivo 的 openToken 很短命（实测一小时内就失效），uni_sauth 会拒绝：
		// 这不是"凭证过期"，是设计如此——参考客户端每次启动前都换新票。
		// 用 Cookie 会话静默换一张新票再试一次；Cookie 也失效了才会弹登录页。
		if perr != nil && acc.Channel == channel.KeyVivo {
			// 连不上不是"openToken 过期"，别去开登录窗、也别标过期
			if channel.IsNetwork(perr) {
				logf("vivo账号 %s：网络不可达，暂时无法验证凭证（%v）", displayName(acc), perr)
				return "", perr
			}
			if rerr := refreshVivoAnyCredential(&acc); rerr != nil {
				if channel.IsNetwork(rerr) {
					logf("vivo账号 %s：续期时网络不可达，凭证状态保持不变（%v）", displayName(acc), rerr)
					return "", rerr
				}
				expireChannelCredential(&acc, "vivo登录已失效", "vivo_expired", "vivo登录已过期", "请重新登录该账号")
				return "", rerr
			}
			p, _, perr = buildPayloadFn(acc, dev)
		}
		if perr != nil {
			// 连不上不等于凭证失效：能走到这里说明 netdns 的系统解析、公共 DNS
			// 和 DoH 都没答上来（或者线路整体不通）。这时提示玩家去"重新扫码 /
			// 刷新凭证"只会白白丢掉一份好凭证，所以文案要把方向指对。
			if channel.IsNetwork(perr) {
				return "", fmt.Errorf("生成登录包失败（网络或 DNS 异常，不是凭证失效；检查网络后重试即可）: %w", perr)
			}
			return "", fmt.Errorf("生成登录包失败: %w", perr)
		}
		payload.Body = p.Body
	}

	// 先看有没有"手机扫码"留下的票或 20 秒内已签发的缓存票据（一次性，用完即弃）
	var ticket, chName string
	var ticketErr error
	if code, ch, ok := takePending(); ok {
		ticket, chName = code, ch
		logf("使用手机扫码的票据（channel=%s），本次启动不再向华为取票", ch)
	} else if cached, ok := takeFreshPrecheck(acc, time.Now()); ok && cached.ticket != "" {
		ticket, chName = cached.ticket, cached.channel
		logf("单开：复用 20 秒内已签发的新鲜票据（%s）", displayName(acc))
	} else if canUseNetEase(acc) {
		// 网易账号：用存下来的 token 现签一张票，不用再登录。
		// 统一走 mintTicket：里面带重试（2 次）、按 token 的应用选上下文、
		// 连续失败会把这个账号标记成 expired，界面就能提示刷新凭证。
		logf("网易账号 %s：正在现签票据…", acc.Username)
		t, ch, terr := mintTicket(acc, dev)
		if terr != nil {
			logf("现签票据失败（已重试）: %v", terr)
			if credUnverified(terr) || channel.IsNetwork(terr) {
				return "", fmt.Errorf("网易账号「%s」当前无法连接登录服务器（%v），凭证未失效，请检查网络后重试", displayName(acc), terr)
			}
			setAuthHint("netease_expired", "网易账号凭证已过期",
				fmt.Sprintf("「%s」的登录凭证已过期，请在账号菜单里刷新凭证", displayName(acc)),
				displayName(acc), acc.UserID)
			// 没有票就别启动游戏了，否则玩家只会看到一次失败
			return "", fmt.Errorf("网易账号「%s」凭证已过期，请在账号菜单里点「刷新凭证」", displayName(acc))
		}
		ticket, chName = t, ch
		logf("已拿到票据（channel=%s，网易账号 %s）", ch, acc.Username)
		// mintTicket 内部可能触发了 autoRelogin 写回新 token/deviceID：按 accountKey 精确重读
		// 同一行（保留副本的 CopyKey 与 Region），避免旧快照覆盖新凭证。
		if latest, lok := reloadSameAccount(acc); lok {
			acc = latest
		}
		refreshNetEaseTicketTime(acc)
		// 拿票成功说明凭证有效，把之前可能的 expired 标记清掉
		setAccountCredState(acc.UserID, "ok", "")
		clearAuthHintForAccount(acc)
		// 会话级凭证顺手滚一次：把 lt 推到现在，长期不用重扫（见 rolltoken.go）
		go rollAccountToken(acc.UserID)
	} else {
		logf("正在取一次性票据…")
		ticket, _, ticketErr = newTicketSource().Login(payload.Body)
		if ticketErr != nil {
			logf("取票失败: %v（仍会启动游戏，但可能需要手动登录）", ticketErr)
		} else {
			chName = opChannel(acc)
			logf("已拿到票据（channel=%s）", chName)
		}
	}
	if chName == "" {
		chName = opChannel(acc)
	}

	// 主动回收已退出路由并确保场上所有运行中窗口的默认标题均已改名（不占 hostMu）
	reapDeadClients()
	ensureExistingSkyTitlesSafe()

	// 网络预检与取票全部完成后再加 hostMu，避免阻塞 routeJanitor 与并发操作
	hostMu.Lock()
	defer hostMu.Unlock()

	if accountRunning(accountKey(acc)) {
		return "", fmt.Errorf("账号 %s 已经在运行了，不能重复启动", displayName(acc))
	}

	// 已经有一个有效宿主窗口在跑时，不要关闭发烧平台或破坏它的 IPC
	firstClient := host == nil || host.HWND() == 0
	if _, ok := launcherPIDFn(); ok && firstClient {
		if !loadConfig().CloseLauncherEnabled() {
			logf("发烧平台正在运行，但设置里关掉了「启动前关闭」，可能抢不到 IPC 窗口")
		} else {
			logf("检测到发烧平台占用 IPC 窗口，正在关闭…")
			if kerr := killLauncherFn(); kerr != nil {
				return "", kerr
			}
			logf("发烧平台已关闭")
		}
	}

	// 宿主窗口常驻：已经有客户端在跑时不能重建，否则会抢掉它的取票窗口。
	if herr := ensureHostLocked(); herr != nil {
		return "", herr
	}

	msg, err = startClient(acc, dev, ticket, chName)
	if err != nil {
		return "", err
	}
	// 票据发出去 = 这个号真的登了一次，记下时间（详情页要显示"最后登录"）
	markAccountLaunched(accountKey(acc), "")
	if liveClients() >= 2 {
		ArmMouseArbiter()
	}
	if ticketErr != nil {
		return "已启动光遇，但票据获取失败，可能需要手动登录", nil
	}
	return msg, nil
}

// resolveSkyPath 返回可用的 sky.exe 路径：配置优先，失效则自动检测。
func resolveSkyPath() string {
	if p := loadConfig().SkyExe; fileExists(p) {
		return p
	}
	if p, err := findSkyFn(); err == nil {
		return p
	}
	return ""
}

// canUseNetEase 判断当前账号能不能直接现签票据。
func canUseNetEase(a Account) bool {
	return a.Channel == "netease" && a.MpayToken != "" && a.UserID != ""
}

// refreshVivoAnyCredential 统一刷新 vivo 凭证：纯协议账号走协议续期（失败可回退持久化 Cookie），持久化 Cookie 账号走纯 HTTP 换票，旧版网页账号走隐藏 Cookie 窗。
func refreshVivoAnyCredential(acc *Account) error {
	if isVivoProtocolAccount(*acc) || hasVivoCookies(*acc) {
		return ensureVivoAccountCredential(acc, true)
	}
	return refreshVivoCredential(acc)
}

// refreshVivoCredential 用 vivo 的 Cookie 会话静默换一张新 openToken。
//
// 做法：重开该小号的登录窗。Cookie 会话还活着时，页面脚本会自动完成
// 取号 + 换票（几秒钟，窗口自己关闭）；Cookie 也失效了才需要用户在
// 窗口里重新登录。拿到新凭证后刷进 acc，启动流程接着走。
func refreshVivoCredential(acc *Account) error {
	logf("vivo账号 %s：openToken 已失效，用 Cookie 会话静默续期（窗口不可见）…", displayName(*acc))
	if err := StartChannelWebLoginHidden(channel.KeyVivo, acc.PlayerID); err != nil {
		return fmt.Errorf("vivo 静默续期没能启动（%s）", err.Error())
	}
	defer StopChannelWebLogin(channel.KeyVivo)

	// 隐藏窗口用户无法交互：Cookie 活着 2-5 秒内就会自动完成，15 秒未完成即判定 Cookie 已过期
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(500 * time.Millisecond)
		st := ChannelLoginStatus(channel.KeyVivo)
		if st["phase"] == "done" {
			// 新凭证已由落库流程写进账号文件，刷回来接着用
			list, err := loadAccounts()
			if err != nil {
				return fmt.Errorf("vivo 续期完成但读账号失败")
			}
			for _, a := range list {
				if a.Channel == channel.KeyVivo && a.PlayerID == acc.PlayerID {
					*acc = a
					logf("vivo账号 %s：已续期", displayName(*acc))
					return nil
				}
			}
			return fmt.Errorf("vivo 续期完成但没找到账号数据")
		}
		if st["phase"] == "failed" {
			msg, _ := st["message"].(string)
			if msg == "" {
				msg = "未知原因"
			}
			return fmt.Errorf("vivo 静默续期失败（%s），请在窗口里重新登录", msg)
		}
	}
	return fmt.Errorf("vivo 静默续期超时，请重新登录该账号")
}

// refreshNetEaseTicketTime 仅更新本行的上次发票时间（失败不影响启动）。
// 只改 LastTicket 一个字段，不整行回写，彻底避免把并发重登产生的新 token/deviceID 覆盖回旧值。
func refreshNetEaseTicketTime(a Account) {
	key := accountKey(a)
	if key == "" {
		return
	}
	accountsMu.Lock()
	defer accountsMu.Unlock()
	list, err := loadAccounts()
	if err != nil {
		return
	}
	for i := range list {
		if accountKey(list[i]) != key {
			continue
		}
		list[i].LastTicket = time.Now().Unix()
		if err := saveList(list); err != nil {
			logf("更新账号时间失败: %v", err)
		}
		return
	}
}

// ── 多开与运行中追加 ────────────────────────────────────────────────
//
// 实测确认光遇 PC 的单实例检测是 FindWindowW("TgcMainWindow", "光·遇")。
// 通过实时标题守卫（internal/win/titleguard.go）在每个窗口创建瞬间改掉默认标题，
// 既无需 0ms 硬拼竞态，也解除「已有客户端在跑时禁止再启动」的旧限制：
//   1. 为每个新客户端建独立硬链接镜像并按顺序温和错峰拉起（默认 800ms），摊平资源峰值
//   2. 每个客户端向平台窗口发 op13 取票，携带各自的 ProcessID
//   3. 按 ProcessID 精确路由，把对应账号的票回给对应客户端

// multiSlot 一个待启动的客户端：账号 + 预先取好的票据
type multiSlot struct {
	acc        *Account
	dev        *device.ClientProfile
	ticket     string
	channel    string
	pid        uint32
	seq        int64 // 启动顺序（窗口排列按这个顺序铺格子；-1 = 由 registerClient 按注册顺序分配）
	multi      bool  // 这一轮是不是多开（决定自动进入读哪个默认开关）
	createdAt  time.Time
	firstReply time.Time // 本轮应答窗口起点（超过 replyWindow 重新计数）
	ticketSent time.Time // 首张票成功发出的时间（排列时机的业务信号：发票=凭证链路通）
	lastTicket time.Time
	ready      chan struct{} // 预签完成（无论成败都会 close；nil 表示没有预签）
	ticketErr  error         // 预签结果
	retried       bool           // 已经补启过一次（每批每号最多一次）
	stopped       bool           // 用户手动停的（启动看护协程不许再补启）
	installDir    string         // 本次实际启动的游戏目录（本体目录或多开镜像目录）
	isMirror      bool           // true 表示运行在多开镜像目录中
	baseSnapshot  *mediaSnapshot // 单开本体目录启动前的截图/录屏快照（退出时仅增量归档新增文件）
	mediaArchived atomic.Bool    // 确保单个客户端退出归档只执行一次
}

// launchMany 同时启动多个客户端，每个账号一个。
//
// ids 为空时默认取前两个可用账号。返回给界面的文案说明实际起了几个。
// PartialPrecheckError 表示多开/启动组全量签票时有部分账号失败，需要前端确认是否跳过并继续启动其余账号。
type PartialPrecheckError struct {
	Failed     []string
	ValidCount int
	TotalCount int
	Unverified int
	Message    string
}

func (e *PartialPrecheckError) Error() string { return e.Message }

// PartialLaunchInfo 供 web 层识别并向前端返回 needConfirm。
func (e *PartialPrecheckError) PartialLaunchInfo() ([]string, int, int) {
	return e.Failed, e.ValidCount, e.TotalCount
}

func launchMany(ids []string, ovMode string, ovFps int) (string, error) {
	return launchManyWithSkip(ids, ovMode, ovFps, false)
}

func launchManyWithSkip(ids []string, ovMode string, ovFps int, skipFailed bool) (string, error) {
	releaseLaunch, ok := tryBeginLaunch()
	if !ok {
		return "", fmt.Errorf("正在启动游戏中，请稍候（上一次启动请求尚未完成）")
	}
	defer releaseLaunch()

	reapDeadClients()
	all, aerr := loadAccounts()
	if aerr != nil || len(all) == 0 {
		return "", fmt.Errorf("还没有已保存的账号")
	}
	if len(ids) == 0 {
		for i := range all {
			if accountRunning(accountKey(all[i])) {
				continue
			}
			ids = append(ids, accountKey(all[i]))
			if len(ids) >= 2 {
				break
			}
		}
	}
	if len(ids) < 1 {
		return "", fmt.Errorf("没有可启动的空闲账号")
	}
	if len(ids) < 2 && liveClients() == 0 {
		return "", fmt.Errorf("至少选两个账号才能多开")
	}

	var picked []Account
	var skippedRunning []string
	for _, id := range ids {
		for i := range all {
			if accountKey(all[i]) == id {
				if accountRunning(id) {
					skippedRunning = append(skippedRunning, displayName(all[i]))
				} else {
					picked = append(picked, all[i])
				}
				break
			}
		}
	}
	if len(picked) < 1 {
		if len(skippedRunning) > 0 {
			return "", fmt.Errorf("所选账号都已经在运行中（%s）", strings.Join(skippedRunning, "、"))
		}
		return "", fmt.Errorf("没有选中可用账号")
	}
	if len(skippedRunning) > 0 {
		logf("多开：跳过已在运行中的账号：%s", strings.Join(skippedRunning, "、"))
	}

	exe := resolveSkyPath()
	if exe == "" {
		return "", fmt.Errorf("没有找到光遇主程序，请在设置里手动选择 sky.exe")
	}
	if _, serr := os.Stat(exe); serr != nil {
		return "", fmt.Errorf("找不到光遇主程序: %s", exe)
	}

	dev, derr := device.LoadOrCreateClient(filepath.Join(dataDir(), "sdk_device.json"))
	if derr != nil {
		return "", derr
	}
	totalPicked := len(picked)
	// 逐个全量签票（20 秒内有已签票据直接复用）：任何账号异常且未确认跳过时，不拉起任何游戏进程。
	alive, tickets, channels, unverified := precheckLaunchable(picked, dev)
	if len(alive) < 1 {
		if unverified > 0 {
			return "", fmt.Errorf("有 %d 个账号这次没能验证凭证（网络或 DNS 异常），暂时无法多开，请检查网络后重试", unverified)
		}
		return "", fmt.Errorf("没有凭证有效的账号，无法多开（失效的请先刷新凭证）")
	}
	if len(alive) < totalPicked && !skipFailed {
		kept := make(map[string]bool, len(alive))
		for i, a := range alive {
			kept[accountKey(a)] = true
			storeFreshPrecheck(a, precheckOutcome{acc: a, ticket: tickets[i], channel: channels[i], keep: true, credState: "ok"}, time.Now())
		}
		var failed []string
		for _, a := range picked {
			if !kept[accountKey(a)] {
				failed = append(failed, displayName(a))
			}
		}
		return "", &PartialPrecheckError{
			Failed:     failed,
			ValidCount: len(alive),
			TotalCount: totalPicked,
			Unverified: unverified,
			Message:    fmt.Sprintf("以下账号凭证已过期或签票失败：%s。是否跳过它们，继续启动其余 %d 个账号？", strings.Join(failed, "、"), len(alive)),
		}
	}
	picked = alive

	// 预检全部通过后再加 hostMu，避免网络签票阶段阻塞 routeJanitor
	hostMu.Lock()
	defer hostMu.Unlock()

	// 预检期间若其中某个账号已被单独启动，跳过它避免重复拉起
	if len(picked) > 0 {
		var filteredAcc []Account
		var filteredTk, filteredCh []string
		for i, a := range picked {
			if accountRunning(accountKey(a)) {
				continue
			}
			filteredAcc = append(filteredAcc, a)
			filteredTk = append(filteredTk, tickets[i])
			filteredCh = append(filteredCh, channels[i])
		}
		picked, tickets, channels = filteredAcc, filteredTk, filteredCh
		if len(picked) == 0 {
			return "", fmt.Errorf("所选账号都已经在运行中")
		}
	}

	// 发烧平台会抢 IPC 窗口；只在还没有有效宿主窗口时去关（否则会误杀自己的窗口）
	if _, ok := launcherPIDFn(); ok && (host == nil || host.HWND() == 0) && loadConfig().CloseLauncherEnabled() {
		logf("检测到发烧平台占用 IPC 窗口，正在关闭…")
		if err := killLauncherFn(); err != nil {
			return "", err
		}
	}

	if err := ensureHostLocked(); err != nil {
		return "", err
	}

	// 保护整批建镜像与错峰拉起过程不被 watchMirrors 误清理。
	preparingMirrors.Add(1)
	defer preparingMirrors.Add(-1)

	// 先把所有安装目录准备好（每个客户端各一套独立镜像，以便预写各自窗口模式 / 画质 / 帧率与独立浏览器壳）。
	for i := range picked {
		picked[i].DisplayMode = "windowed"
		if nextFullscreen.Load() {
			picked[i].DisplayMode = "fullscreen"
		}
	}
	installs := make([]string, len(picked))
	inMultiBatch.Store(true)
	for i := range picked {
		m, err := prepareMirror(exe, picked[i], ovMode, ovFps)
		if err != nil {
			inMultiBatch.Store(false)
			logf("多开：准备镜像失败: %v", err)
			return "", fmt.Errorf("准备镜像目录失败: %w", err)
		}
		installs[i] = m
	}
	inMultiBatch.Store(false)

	// 启动期按需标题守卫 + 平滑错峰顺序拉起，避免 CPU / 硬盘 / Vulkan 瞬时洪峰。
	orderBase := allocLaunchOrders(len(picked))
	stagger := launchStaggerFn()
	if len(picked) > 1 {
		logf("多开：按 %v 错峰顺序拉起 %d 个客户端", stagger, len(picked))
	}

	names := make([]string, 0, len(picked))
	var breakerErr error
	for i, acc := range picked {
		if i > 0 && stagger > 0 {
			time.Sleep(stagger)
		}
		_, err := launchAt(acc, dev, tickets[i], channels[i], installs[i], ovMode, ovFps, orderBase+int64(i), true)
		if err != nil {
			logf("多开：启动 %s 失败: %v", displayName(acc), err)
			if errors.Is(err, ErrLaunchCircuitOpen) {
				breakerErr = err
				setLaunchAlert("已触发多开失败熔断保护", err.Error())
				break
			}
			continue
		}
		markAccountLaunched(accountKey(acc), "")
		names = append(names, displayName(acc))
	}
	if len(names) < 1 {
		if breakerErr != nil {
			return "", breakerErr
		}
		return "", fmt.Errorf("没有账号启动成功（启动失败）")
	}
	// 启动成功后顺手滚一次会话凭证（和单开一致）。被寄宿的号如果自己那份
	// 已经失效，这里会走寄宿续期把它养回来，下次就不用再靠槽位票。
	rollAfterMultiLaunch(picked)
	ArmMouseArbiter()
	if breakerErr != nil {
		return fmt.Sprintf("已启动 %d/%d 个客户端：%s（其余已因连续失败熔断暂停）", len(names), len(picked), strings.Join(names, "、")), nil
	}
	return fmt.Sprintf("已启动 %d 个客户端：%s", len(names), strings.Join(names, "、")), nil
}

// rollAfterMultiLaunch 给刚启动的网易账号逐个滚一次会话凭证（后台串行）。
//
// 串行而不是每个号一个协程：滚动的写账号文件没有加锁，并发写会互相覆盖。
func rollAfterMultiLaunch(list []Account) {
	ids := make([]string, 0, len(list))
	for _, a := range list {
		if a.Channel == "netease" && a.UserID != "" {
			ids = append(ids, a.UserID)
		}
	}
	if len(ids) == 0 {
		return
	}
	go func() {
		// 先等 45 秒：客户端启动与换票高峰还没过去时抢着滚 token，
		// 会和 Sky.exe 启动争抢同 IP 的并发，放在高峰之后串行更稳。
		time.Sleep(45 * time.Second)
		for _, uid := range ids {
			rollAccountToken(uid)
			// 账号之间也隔一下，别把串行滚成密集连击
			time.Sleep(500 * time.Millisecond)
		}
	}()
}

// multiLaunchPlan 一次多开的内部计划：多开弹窗的全部参数都收在这里，
// 执行路径（传统网格 / 自由小窗）只读它，函数签名就不会越加越长。
type multiLaunchPlan struct {
	ids                      []string
	cols, rows, w, h         int
	display, ovMode          string
	ovFps                    int
	free                     bool
	containerMode            string
	templateID, composeDSL   string
	primaryAspect, auxAspect string
	autoSwapFocus            bool
	primaryKeys              []string
	preset                   string // 容器预设：auto/top/right/dual/grid 走预设引擎；custom / 空=旧 Compose 求解
	skipFailed               bool
}

// launchManyLayout 多开（旧签名入口，行为与历史版本一致）。
// display = "fullscreen" 预写全屏、不做窗口排列，窗口出来后自动开监控墙；
// "cascade" 窗口级联堆叠（文件窗式错开）；其余（"tile"/空）窗口模式 + 渐进式
// 网格平铺，cols/rows 生效；w/h > 0 为自定义窗口尺寸（0 = 铺满格子 / 引擎最小尺寸）。
func launchManyLayout(ids []string, cols, rows, w, h int, display string, ovMode string, ovFps int) (string, error) {
	return launchManyPlan(multiLaunchPlan{
		ids: ids, cols: cols, rows: rows, w: w, h: h,
		display: display, ovMode: ovMode, ovFps: ovFps,
	})
}

// launchManyOptions 是 /api/launch-multi 的正式入口：windowMode = "free" 走
// 自由小窗（Compose 求解 + 主位轮换），其余沿用传统网格，行为不变。
func launchManyOptions(o web.MultiLaunchOptions) (string, error) {
	free := strings.EqualFold(strings.TrimSpace(o.WindowMode), "free")
	p := multiLaunchPlan{
		ids: o.IDs, cols: o.Cols, rows: o.Rows, w: o.W, h: o.H,
		display: o.Display, ovMode: o.QualityMode, ovFps: o.QualityFps,
		free:          free,
		containerMode: strings.ToLower(strings.TrimSpace(o.ContainerMode)),
		templateID:    o.TemplateID,
		composeDSL:    o.ComposeDSL,
		primaryAspect: o.PrimaryAspect,
		auxAspect:     o.AuxAspect,
		autoSwapFocus: o.AutoSwapFocus,
		primaryKeys:   o.PrimaryKeys,
		preset:        o.Preset,
		skipFailed:    o.SkipFailed,
	}
	if free {
		// 自由小窗没有"排列方式"可言：显示的矩形由模板决定，
		// 让 display 为空可以避免下游再套一层网格规划。
		p.display = ""
	}
	return launchManyPlan(p)
}

// launchManyPlan 多开的统一执行：停/建镜像/拉起都由 launchMany 负责，
// 这里只管"拉起前的显示方式"与"拉起后的摆放方式"。
func launchManyPlan(p multiLaunchPlan) (string, error) {
	fullscreen := p.display == "fullscreen" && !p.free
	nextFullscreen.Store(fullscreen)
	defer nextFullscreen.Store(false)
	dockQuick := p.free && p.containerMode == "dock"
	// 容器模式（小窗容器 / 自由小窗）：显示方式仍是"窗口"，容器框接管样式，
	// 尺寸由摆放阶段用 SWP_NOSENDCHANGING 压到目标值。
	containerFS := !fullscreen && (p.free || loadConfig().ContainerFrameEnabled())
	nextContainerFullscreen.Store(containerFS)
	defer nextContainerFullscreen.Store(false)
	if dockQuick {
		win.SetSmallWindowFloor(true, win.HardSmallFloorW, win.HardSmallFloorH)
		win.SetContainerFrames(false)
		win.DropAllFrames()
	} else if p.free {
		// 窗口模式启动（不再预写全屏再缩小）：下限放到硬下限，容器框打开，
		// 让模板切出来的小格子真的能落位。
		win.SetSmallWindowFloor(true, win.HardSmallFloorW, win.HardSmallFloorH)
		win.SetContainerFrames(true)
	} else {
		// 非自由小窗：把 win 层的下限 / 容器开关拉回配置的生效值。
		// 每批都要同步一次——上一批自由小窗把下限压到过硬下限，不同步回来
		// 这一批的网格规划会按 120×68 算格子，窗口全变小。
		syncSmallWindowFloor()
		syncContainerFrames()
	}
	// 多开初始化本批自动进入状态，并与渐进排列、早期监控墙并发协同
	if dockQuick {
		// 账号列表自由小窗单容器：默认不拉起监控墙，并等容器首帧同步后再放行自动进入
		armAutoEnterBatchEx(len(p.ids), false, true)
	} else {
		armAutoEnterBatch(len(p.ids))
	}
	msg, err := launchManyWithSkip(p.ids, p.ovMode, p.ovFps, p.skipFailed)
	if err != nil {
		// 没启动起来就没有"窗口稳定"可言，直接放行，别让等待方干等
		releaseAutoEnterBatch()
		return msg, err
	}
	generation := groupLaunchGeneration.Add(1)
	if fullscreen {
		arrangeWhenReady(0, 0, 0, 0, "fullscreen")
		return msg + "（专注全屏：通过监控墙或 Alt+Tab 切换）", nil
	}
	if p.free {
		return msg + "（" + arrangeManyFreeWhenReady(p, generation) + "）", nil
	}
	info := win.CurrentLayoutPlan(win.LayoutRequest{Count: len(runningPids()), Mode: p.display, Cols: p.cols, Rows: p.rows, W: p.w, H: p.h})
	arrangeWhenReady(p.cols, p.rows, p.w, p.h, info.Mode)
	return msg + "（" + info.Message + "）", nil
}

// batchWindowKeys 取本批客户端的窗口（按启动顺序）与对应账号键。
//
// 自由小窗要按账号键对矩形：求解结果带的是 accountKey，不能只按进程顺序硬套。
func batchWindowKeys() ([]win.ClientCell, []string) {
	clientsMu.Lock()
	type entry struct {
		pid uint32
		key string
		seq int64
	}
	list := make([]entry, 0, len(runningByAccount))
	for key, pid := range runningByAccount {
		if pid == 0 || !fever.ProcessAlive(pid) {
			continue
		}
		var seq int64
		if s := clients[pid]; s != nil {
			seq = s.seq
		}
		list = append(list, entry{pid: pid, key: key, seq: seq})
	}
	clientsMu.Unlock()
	sort.Slice(list, func(i, j int) bool { return list[i].seq < list[j].seq })
	labels := clientLabels()
	cells := make([]win.ClientCell, 0, len(list))
	keys := make([]string, 0, len(list))
	for _, e := range list {
		cells = append(cells, win.ClientCell{PID: e.pid, Label: labels[e.pid]})
		keys = append(keys, e.key)
	}
	return cells, keys
}

// presetForFreeLaunch 多开自由小窗这次用的预设：
// 显式填了合法预设（含 custom）就用它；没填 preset 时，模板 / DSL 都为空 → auto
// （智能排列，与容器页预设引擎同一套几何）；只填了模板 / DSL → custom，保持旧的 Compose 求解行为。
func presetForFreeLaunch(preset, templateID, dsl string) string {
	switch strings.TrimSpace(preset) {
	case "auto", "top", "right", "dual", "grid", "custom":
		return strings.TrimSpace(preset)
	}
	if strings.TrimSpace(templateID) != "" || strings.TrimSpace(dsl) != "" {
		return "custom"
	}
	return "auto"
}

// solveFreeLaunchTargets 多开自由小窗的矩形求解：内置预设走 win.SolvePresetTargets
// （失败退回 Compose 求解并把原因带回来），custom 走旧的 solveFreeTargets。
func solveFreeLaunchTargets(p multiLaunchPlan, keys []string, names map[string]string, primary []string, area win.ComposeRect) (map[string]win.SolvedWindowRect, string) {
	preset := presetForFreeLaunch(p.preset, p.templateID, p.composeDSL)
	var solved map[string]win.SolvedWindowRect
	solveMsg := ""
	if preset != "custom" {
		if targets, err := win.SolvePresetTargets(preset, composeAccountsOf(keys, names), primary, area, *freeFrameInsets()); err != nil {
			solveMsg = fmt.Sprintf("预设 %s 求解失败，已退回模板求解：%v", preset, err)
			logf("自由小窗：%s", solveMsg)
		} else {
			solved = make(map[string]win.SolvedWindowRect, len(targets))
			for _, t := range targets {
				solved[t.AccountKey] = t
			}
			return solved, solveMsg
		}
	}
	var msg string
	solved, msg = solveFreeTargets(composeAccountsOf(keys, names), p.templateID, p.composeDSL,
		p.primaryAspect, p.auxAspect, primary, p.cols, p.rows, area)
	if msg != "" {
		solveMsg = msg
	}
	return solved, solveMsg
}

// arrangeManyFreeWhenReady 多开弹窗选"自由小窗"时的摆放：模板/DSL 求解矩形，
// 逐窗落位、套框、标主位，并建立主位轮换控制器。
//
// 与启动组路径共用同一套执行件（arrangeFreeWindows / solveFreeTargets），
// 差别只在参数来源：这里全部来自本次多开弹窗，不落盘。
func arrangeManyFreeWhenReady(p multiLaunchPlan, generation uint64) string {
	cells, keys := batchWindowKeys()
	if len(cells) == 0 {
		releaseAutoEnterBatch()
		return "没有窗口可排列"
	}
	primary := p.primaryKeys
	if len(primary) == 0 {
		// 多开弹窗没有"主位槽"的概念，默认把第一个账号当主位
		primary = defaultPrimaryKeys(keys)
	}
	area := freeWorkArea(win.CurrentLayoutPlan(win.LayoutRequest{Count: len(cells)}), LaunchGroup{})
	names := make(map[string]string, len(cells))
	labels := clientLabels()
	for i, k := range keys {
		names[k] = labels[cells[i].PID]
	}

	if p.containerMode == "dock" {
		preset := presetForFreeLaunch(p.preset, p.templateID, p.composeDSL)
		if preset == "" || preset == "auto" {
			preset = "grid"
		}
		dockW := max(960, area.W-40)
		dockH := max(600, area.H-40)
		dockCfg := win.DockContainerConfig{
			ID:            "dock-quick-1",
			Name:          "容器 1",
			Monitor:       "primary",
			X:             area.X + 20,
			Y:             area.Y + 20,
			W:             dockW,
			H:             dockH,
			Preset:        preset,
			AutoSwapFocus: p.autoSwapFocus,
			PrimaryKeys:   primary,
			AccountKeys:   keys,
		}
		solvedDocks := win.SolveDocksLayout([]win.DockContainerConfig{dockCfg}, composeAccountsOf(keys, names), composeMonitors())
		if len(solvedDocks) == 0 {
			solvedDocks = []win.SolvedDock{{
				Dock:      dockCfg,
				OuterRect: win.ComposeRect{X: dockCfg.X, Y: dockCfg.Y, W: dockCfg.W, H: dockCfg.H},
			}}
		}
		cellsByKey := make(map[string]win.ClientCell, len(cells))
		for i, k := range keys {
			cellsByKey[k] = cells[i]
		}
		rects := make([]win.TargetRect, len(cells))
		for i := range cells {
			rects[i] = win.TargetRect{X: dockCfg.X, Y: dockCfg.Y, W: dockCfg.W, H: dockCfg.H, ZOrder: i + 1}
		}
		go func() {
			defer releaseAutoEnterBatch()
			go watchLaunchCrashes(cells, generation)
			moved := arrangeFreeWindows(freeArrangeInput{
				cells:      cells,
				rects:      rects,
				autoSwap:   p.autoSwapFocus,
				current:    func() bool { return groupLaunchGeneration.Load() == generation },
				docks:      solvedDocks,
				cellsByKey: cellsByKey,
			})
			if moved == 0 {
				logf("自由小窗（单容器）：窗口没排动（全屏切不回窗口模式或权限不足）")
				return
			}
			waitWebDocksFirstSync(4 * time.Second)
			time.Sleep(250 * time.Millisecond)
			logf("自由小窗（单容器）：%d/%d 个窗口已放入容器均分排列", moved, len(cells))
		}()
		return fmt.Sprintf("自由小窗：%d 个窗口放入单容器均分排列", len(cells))
	}

	solved, solveMsg := solveFreeLaunchTargets(p, keys, names, primary, area)
	rectsByKey, primaryKeys := solvedToRects(solved)
	rects := make([]win.TargetRect, 0, len(cells))
	primaryPIDs := make(map[uint32]bool, len(cells))
	for i, k := range keys {
		if r, ok := rectsByKey[k]; ok {
			rects = append(rects, r)
		} else {
			// 求解漏了这个成员：留一份保守的默认格（右上角 1/4 屏），
			// 总比把窗口留在原地和别的窗口重叠好。
			rects = append(rects, win.TargetRect{X: area.X + area.W/2, Y: area.Y, W: area.W / 2, H: area.H / 2})
		}
		if primaryKeys[k] {
			primaryPIDs[cells[i].PID] = true
		}
	}
	go func() {
		defer releaseAutoEnterBatch()
		go watchLaunchCrashes(cells, generation)
		moved := arrangeFreeWindows(freeArrangeInput{
			cells:    cells,
			rects:    rects,
			primary:  primaryPIDs,
			autoSwap: p.autoSwapFocus,
			onFirst: func() {
				// 首个窗口就位就尝试开墙：与启动组一致的"早开墙"语义
				go func() {
					hostMu.Lock()
					defer hostMu.Unlock()
					if groupLaunchGeneration.Load() == generation {
						autoOpenWall()
					}
				}()
			},
			current: func() bool { return groupLaunchGeneration.Load() == generation },
		})
		if moved == 0 {
			logf("自由小窗：窗口没排动（全屏切不回窗口模式或权限不足），详见上面的诊断")
			return
		}
		logf("自由小窗：%d/%d 个窗口已按模板就位", moved, len(cells))
	}()
	kind := "模板"
	if presetForFreeLaunch(p.preset, p.templateID, p.composeDSL) != "custom" {
		kind = "预设"
	}
	msg := fmt.Sprintf("自由小窗：%d 个窗口按%s摆放", len(cells), kind)
	if solveMsg != "" {
		msg += "（" + solveMsg + "）"
	}
	return msg
}

// precheckLaunchable 判断这批账号现在能不能启动，并把能出票的票带回来当预签票。
//
// 判据必须是"现在真能出一张票"，不能只看"自己那份 token 还活着"：
//
//   - 被寄宿的号，票是从宿主的平台槽出的，自己 token 过期也照样能启动
//     （单开一直就是这样）。2026-11-11 的日志里多开只验自己的 token，
//     于是把这种明明能启动的号判成"凭证已失效"踢掉——用户看到的就是
//     "单开正常、多开说凭证过期"。
//   - 反过来，token 查资料没报错也不代表票能用：扫码号有"半死"状态
//     （create_ticket 能签、签出来是废票），只有真签一次票才认。
//
// 顺手把票留着：每张票都要现签，预检签完丢掉、启动后再签一次纯属浪费，
// 而且多开时几个客户端同时要票，预签票能把 op13→op14 的等待压到 0。
// 返回值 tickets/channels 与 alive 一一对应；渠道账号为空（启动后由 preMint 现签）。
const (
	// precheckWorkers 多开预检最大并发工人数：全量签票并发提速同时控制同 IP 瞬时并发。
	precheckWorkers = 6
	// precheckWorkerStagger 工人起步错峰，避免多个工人同一毫秒齐发请求。
	precheckWorkerStagger = 100 * time.Millisecond
	// precheckCacheTTL 近期已签发新鲜票据的复用有效期（20 秒内跳过重复签票）。
	precheckCacheTTL = 20 * time.Second
)

type precheckOutcome struct {
	acc        Account
	ticket     string
	channel    string
	keep       bool
	unverified bool
	credState  string
	credReason string
	logMsg     string
}

// precheckCacheEntry 记录一次近期成功的预检结果，供紧接着的启动直接消费一次。
type precheckCacheEntry struct {
	acc       Account
	ticket    string
	channel   string
	credState string
	tokenSnap string
	checkedAt time.Time
}

var precheckCache = struct {
	mu      sync.Mutex
	entries map[string]precheckCacheEntry
}{
	entries: map[string]precheckCacheEntry{},
}

// tokenSnapshot 生成账号凭证字段快照，用于识别缓存期间凭证是否已变更。
func tokenSnapshot(acc Account) string {
	return strings.Join([]string{
		acc.MpayToken,
		acc.DeviceID,
		acc.A50Token,
		acc.Channel,
		acc.GameAuthSign,
		acc.AccessToken,
		acc.ServiceToken,
		acc.RefreshToken,
		acc.UnisdkData,
		acc.MyappCred,
		acc.Region,
	}, "|")
}

// takeFreshPrecheck 取出并立即删除一条未过期的预检缓存，保证一次性票据绝不重复使用。
func takeFreshPrecheck(acc Account, now time.Time) (precheckOutcome, bool) {
	key := accountKey(acc)
	if key == "" {
		return precheckOutcome{}, false
	}
	precheckCache.mu.Lock()
	defer precheckCache.mu.Unlock()
	e, ok := precheckCache.entries[key]
	if !ok {
		return precheckOutcome{}, false
	}
	if now.Sub(e.checkedAt) > precheckCacheTTL || e.tokenSnap != tokenSnapshot(acc) {
		delete(precheckCache.entries, key)
		return precheckOutcome{}, false
	}
	delete(precheckCache.entries, key)
	return precheckOutcome{
		acc:       e.acc,
		ticket:    e.ticket,
		channel:   e.channel,
		keep:      true,
		credState: e.credState,
	}, true
}

// storeFreshPrecheck 只在 out.keep 为真时写入近期预检缓存，供多开启动直接复用一次。
func storeFreshPrecheck(acc Account, out precheckOutcome, now time.Time) {
	if !out.keep {
		return
	}
	key := accountKey(acc)
	if key == "" {
		return
	}
	storedAcc := out.acc
	if accountKey(storedAcc) == "" {
		storedAcc = acc
	}
	precheckCache.mu.Lock()
	defer precheckCache.mu.Unlock()
	precheckCache.entries[key] = precheckCacheEntry{
		acc:       storedAcc,
		ticket:    out.ticket,
		channel:   out.channel,
		credState: out.credState,
		tokenSnap: tokenSnapshot(acc),
		checkedAt: now,
	}
}

// mintNonNetEaseTicket 在预检阶段为渠道服与华为账号提前签好一次性票据，确保全部成功后再拉起游戏。
func mintNonNetEaseTicket(acc Account, dev *device.ClientProfile) (string, string, error) {
	if dev == nil {
		return "", "", fmt.Errorf("缺少设备标识")
	}
	p, _, perr := buildPayloadFn(acc, dev)
	if perr != nil && acc.Channel == channel.KeyVivo && !channel.IsNetwork(perr) {
		if rerr := refreshVivoAnyCredential(&acc); rerr != nil {
			return "", "", rerr
		}
		p, _, perr = buildPayloadFn(acc, dev)
	}
	if perr != nil {
		return "", "", perr
	}
	t, _, terr := newTicketSource().Login(p.Body)
	if terr != nil {
		return "", "", terr
	}
	return t, opChannel(acc), nil
}

func precheckOne(a Account, dev *device.ClientProfile) precheckOutcome {
	switch {
	case a.Channel == channel.KeyBili || a.Channel == channel.KeyM4399 ||
		a.Channel == channel.KeyVivo || a.Channel == channel.KeyUC || a.Channel == channel.KeyMyapp:
		if err := ensureChannelCredential(&a); err != nil {
			return precheckOutcome{
				unverified: channel.IsNetwork(err),
				credState:  ifElseStr(channel.IsNetwork(err), "", "expired"),
				credReason: ifElseStr(channel.IsNetwork(err), "", err.Error()),
				logMsg:     fmt.Sprintf("多开：%s 的凭证校验未通过，跳过（%v）", displayName(a), err),
			}
		}
		t, ch, terr := precheckMintOtherFn(a, dev)
		if terr != nil {
			unv := channel.IsNetwork(terr) || credUnverified(terr)
			return precheckOutcome{
				unverified: unv,
				credState:  ifElseStr(unv, "", "expired"),
				credReason: ifElseStr(unv, "", terr.Error()),
				logMsg:     fmt.Sprintf("多开：%s 签票未通过，跳过（%v）", displayName(a), terr),
			}
		}
		if a.Channel == channel.KeyVivo {
			if list, lerr := loadAccounts(); lerr == nil {
				if fresh, ok := findAccount(list, accountKey(a)); ok {
					a = fresh
				}
			}
		}
		return precheckOutcome{acc: a, ticket: t, channel: ch, keep: true, credState: "ok"}
	case canUseNetEase(a):
		t, c, terr := mintOnceFn(a, dev)
		if terr != nil && !credUnverified(terr) && hasSavedPassword(a) && allowRelogin(reloginKey(a)) {
			if _, rerr := autoRelogin(a); rerr == nil {
				ensureHostCred(a)
				if fresh, ok := reloadSameAccount(a); ok {
					// 保留本次启动组覆盖的画面与自动进入设置，仅刷新凭证字段
					fresh.DisplayMode = a.DisplayMode
					fresh.QualityMode = a.QualityMode
					fresh.QualityFps = a.QualityFps
					fresh.AutoEnter = a.AutoEnter
					a = fresh
					t, c, terr = mintOnceFn(a, dev)
				}
			}
		}
		if terr != nil {
			if credUnverified(terr) {
				return precheckOutcome{
					unverified: true,
					logMsg:     fmt.Sprintf("多开：%s 凭证状态暂未确认，跳过（%v）", displayName(a), terr),
				}
			}
			return precheckOutcome{
				credState:  "expired",
				credReason: terr.Error(),
				logMsg:     fmt.Sprintf("多开：%s 出不了票，跳过（%v）", displayName(a), terr),
			}
		}
		return precheckOutcome{
			acc:       a,
			ticket:    t,
			channel:   c,
			keep:      true,
			credState: "ok",
		}
	default:
		var logMsg string
		if a.UnisdkData == "" {
			if refreshed, rerr := refreshFn(a); rerr == nil {
				a = refreshed
			} else if !channel.IsNetwork(rerr) && a.Source == "channelscan" {
				return precheckOutcome{
					credState:  "expired",
					credReason: rerr.Error(),
					logMsg:     fmt.Sprintf("多开：华为账号 %s 渠道凭证已失效，跳过（%v）", displayName(a), rerr),
				}
			} else {
				logMsg = fmt.Sprintf("多开：华为账号 %s 刷新凭证失败，用缓存: %v", a.NickName, rerr)
			}
		}
		t, ch, terr := precheckMintOtherFn(a, dev)
		if terr != nil {
			unv := channel.IsNetwork(terr) || credUnverified(terr)
			return precheckOutcome{
				unverified: unv,
				credState:  ifElseStr(unv, "", "expired"),
				credReason: ifElseStr(unv, "", terr.Error()),
				logMsg:     fmt.Sprintf("多开：华为账号 %s 签票未通过，跳过（%v）", displayName(a), terr),
			}
		}
		return precheckOutcome{acc: a, ticket: t, channel: ch, keep: true, credState: "ok", logMsg: logMsg}
	}
}

func ifElseStr(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}

func precheckLaunchable(picked []Account, dev *device.ClientProfile) (alive []Account, tickets, channels []string, unverified int) {
	alive = make([]Account, 0, len(picked))
	tickets = make([]string, 0, len(picked))
	channels = make([]string, 0, len(picked))
	if len(picked) == 0 {
		return alive, tickets, channels, 0
	}

	results := make([]precheckOutcome, len(picked))
	missed := make([]int, 0, len(picked))
	now := time.Now()
	reused := 0
	for i := range picked {
		if cached, ok := takeFreshPrecheck(picked[i], now); ok {
			results[i] = cached
			reused++
			continue
		}
		missed = append(missed, i)
	}

	if len(missed) > 0 {
		workers := precheckWorkers
		if len(missed) < workers {
			workers = len(missed)
		}
		jobs := make(chan int, len(missed))
		for _, idx := range missed {
			jobs <- idx
		}
		close(jobs)

		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(slot int) {
				defer wg.Done()
				if slot > 0 {
					time.Sleep(time.Duration(slot) * precheckWorkerStagger)
				}
				for idx := range jobs {
					results[idx] = precheckOne(picked[idx], dev)
				}
			}(w)
		}
		wg.Wait()
	}

	if reused > 0 {
		logf("多开预检：复用 %d 个近期已验证账号（跳过重复联网）", reused)
	}

	// 按 picked 原顺序统一落状态、打日志并组装结果，避免并发写状态或乱序。
	for i, r := range results {
		if r.unverified {
			unverified++
		}
		if r.credState != "" {
			setAccountCredState(picked[i].UserID, r.credState, r.credReason)
		}
		if r.logMsg != "" {
			logf("%s", r.logMsg)
		}
		if !r.keep {
			continue
		}
		alive = append(alive, r.acc)
		tickets = append(tickets, r.ticket)
		channels = append(channels, r.channel)
	}
	return alive, tickets, channels, unverified
}

// validateNetEaseToken 用 MPay 的用户资料接口验证 token 是否还活着。
//
// 为什么要这一步：失效的 token 有时也能"成功签出票"（create_ticket 对
// 会话校验很松），游戏拿到才发现是废票——玩家看到的就是游戏里一直
// "网络错误"，工具侧毫无感知（某个网易账号"签出废票"那个问题）。用户资料接口是
// 真实验证：token 死了必然报错。两个上下文都试，任一成功即认为活着。
//
// 返回值必须用 credErrFrom 分类，**不要**自己拼"token 已失效"：
// 2026-11-10 的日志里 110 次"token 已失效"全是 DNS 解析失败，
// 凭证是好的，误判直接引发了一轮重登风暴。
func validateNetEaseToken(acc Account) error {
	c := mpay.New()
	ownLong, ownShort := ticketContextForToken(acc.MpayToken)
	var lastErr error
	for _, ctx := range []struct{ long, short string }{{ownLong, ownShort}, {a50Long, a50Short}} {
		_, err := c.GetUserInfo(acc.MpayToken, acc.UserID, acc.DeviceID, ctx.long, ctx.short)
		if err == nil {
			return nil
		}
		lastErr = err
		// 服务端已经明确说这个 token 不认，换上下文问也是一样的答案，
		// 没必要再打一次接口（网络类失败则继续试第二个上下文，可能是上下文不对）。
		if mpay.IsAuth(err) {
			break
		}
	}
	if lastErr == nil {
		return nil
	}
	return credErrFrom(lastErr)
}

// mintTicket 给指定账号现签一张一次性票据。
//
// 单客户端和多开共用：每次游戏来取票都调这里，
// 保证不会把已经消费掉的票重复发出去。
//
// 签票上下文：PC 版光遇以发烧平台（a50）的票入场。实测用游戏上下文
// （ma75，扫码 / 短信登录拿到的 token 所属应用）签出的票 MPay 不报错，
// 但游戏服务端不认——进游戏一直"网络错误"，就是 某个网易账号"签出废票"那个问题。
// 所以固定优先 a50 上下文，失败再退回 token 自带的上下文，
// 两条路都断才标记凭证过期（界面上会出现刷新入口）。
// mintTicket 给指定账号现签一张一次性票据，带**加级重试**。
//
// 加级顺序（从便宜到贵）：
//
//	L0 渠道签发 / 槽出票 / A50 签票 / create_ticket —— mintTicketOnce 里的既有顺序
//	L1 以上全失败时，如果有保存过密码，无头重登一次刷新两份凭证，再重试一遍
//
// 为什么重登放最后：同设备重新登录会顶掉该账号的其它会话（正在跑的客户端也会被顶）。
// 所以只在"完全签不出票"时才做，成功即停。
func mintTicket(acc Account, dev *device.ClientProfile) (string, string, error) {
	t, ch, err := mintTicketOnce(acc, dev)
	if err == nil {
		return t, ch, nil
	}
	// 没问到服务端（DNS / 超时）：重登同样过不去，只会白顶掉正在跑的客户端。
	if credUnverified(err) || channel.IsNetwork(err) {
		return "", "", err
	}
	// autoRelogin 是官服无头登录；渠道服（vivo/九游/4399 等）保存的密码不是网易官服密码。
	if !canUseNetEase(acc) || !hasSavedPassword(acc) {
		return "", "", err
	}
	// 同一个号在冷却窗口内只重登一次：网络故障被误判成过期时，
	// 这里曾经是"每轮都重登"，单账号 52 秒重登 5 次（见 reloginthrottle.go）。
	if !allowRelogin(reloginKey(acc)) {
		logf("%s：刚自动重登过，这次不再重试（%v）", displayName(acc), err)
		return "", "", err
	}
	logf("%s：签票失败（%v），尝试无头重登后重试", displayName(acc), err)
	if _, rerr := autoRelogin(acc); rerr != nil {
		logf("%s：自动重登失败（%v）", displayName(acc), rerr)
		return "", "", err
	}
	// 重登只保证 ma75；平台凭证另外补一份，否则这个号当不了宿主、槽位会枯竭
	ensureHostCred(acc)
	fresh, ok := reloadSameAccount(acc)
	if !ok {
		return "", "", err
	}
	logf("%s：已重登，重新尝试签票", displayName(fresh))
	return mintTicketOnce(fresh, dev)
}

// mintTicketOnce 是单轮签票：按现有顺序尝试各种来源，失败就返回错误。
func mintTicketOnce(acc Account, dev *device.ClientProfile) (string, string, error) {
	if canUseNetEase(acc) {
		// ⓞ 用户给这个账号选了渠道（iOS / 安卓）：按渠道声明平台签发。
		// 这是唯一能让游戏不再弹选区的路径（2026-11-08 ad/ios 均真机验证）。
		// 未选渠道的账号不进这条分支，行为完全不变。
		if t, ch, ok := channelMint(acc); ok {
			return t, ch, nil
		}
		// ① a50 凭证直接签票（平台常规路径）：A50Token 是 DLL 无头密码登录
		// 后服务端签发的 a50 身份永久凭证（g_i=a50, t=1, sa=-9），在本上下文
		// 签票合法（无 1306 墙）。2026-11-08 实测通过。
		if acc.A50Token != "" {
			a50Dev := acc.A50DeviceID
			if a50Dev == "" {
				a50Dev = acc.DeviceID
			}
			t, _, terr := mpay.New().CreateTicketFor(acc.A50Token, acc.UserID, a50Dev, a50Long, a50Short)
			if terr == nil {
				logf("%s：用 a50 凭证签票成功（平台常规路径，免渠道启动）", displayName(acc))
				setAccountCredState(acc.UserID, "ok", "")
				return t, "netease", nil
			}
			logf("%s：a50 凭证签票失败（%v），走后续兜底", displayName(acc), terr)
		}
		// ② 平台记住槽（和平台扫码登录同源）：别的号（如大神码）写进槽时的兜底。
		if t, rerr := rememberedTicket(acc); rerr == nil {
			logf("%s：用记住槽出票（与平台扫码登录同源，游戏不应再弹渠道选择）", displayName(acc))
			setAccountCredState(acc.UserID, "ok", "")
			return t, "netease", nil
		} else {
			// 失败必须留痕：这是实验链路，不写日志就没法知道为什么回退
			logf("%s：记住槽出票未命中（%v），改走 create_ticket", displayName(acc), rerr)
		}
		// 再验证 token 活性：失效的 token 也能签出废票，等游戏里报
		// "网络错误"才知道就太晚了。验证失败当场拦下并推刷新提示。
		if verr := validateNetEaseToken(acc); verr != nil {
			logf("%s：免扫续期也没成功（%v）", displayName(acc), verr)
			if credUnverified(verr) {
				// 没问到 ≠ 失效：保持原状态，不弹横幅，也不触发重登
				return "", "", verr
			}
			setAccountCredState(acc.UserID, "expired", verr.Error())
			setAuthHint("netease_expired", "网易账号凭证已过期",
				fmt.Sprintf("%s 的凭证已失效，请刷新凭证", displayName(acc)),
				acc.Username, acc.UserID)
			return "", "", fmt.Errorf("网易账号 %s 凭证已失效，请刷新凭证", displayName(acc))
		}
		ownLong, ownShort := ticketContextForToken(acc.MpayToken)
		// a50 上下文要用 a50 登记过的设备号：token 不是 a50 原生时
		// （扫码 / 短信），acc.DeviceID 属于 ma75，a50 不认识
		a50Dev := acc.DeviceID
		if ownLong != a50Long {
			if d, derr := ensureA50DeviceID(); derr == nil {
				a50Dev = d
			} else {
				logf("a50 设备登记失败，退回本账号设备号: %v", derr)
			}
		}
		contexts := []struct {
			long, short, name, device string
		}{
			{a50Long, a50Short, "a50", a50Dev},
			{ownLong, ownShort, "token 自带", acc.DeviceID},
		}
		if ownLong != a50Long {
			// token 是别的应用签的（扫码：g_i=光遇 ma75），拿 a50 上下文去签必然
			// 1306 用户登录失效——2026-11-05 实测每次都要先白撞两次（还带 700ms
			// 退避）才回退。直接把顺序反过来，a50 只当最后兜底。
			contexts[0], contexts[1] = contexts[1], contexts[0]
		}
		var lastErr error
		tried := 0
		for _, ctx := range contexts {
			for attempt := 0; attempt < 2; attempt++ {
				t, _, err := mpay.New().CreateTicketFor(acc.MpayToken, acc.UserID, ctx.device, ctx.long, ctx.short)
				if err == nil {
					if tried > 0 {
						logf("网易账号 %s：改用 %s 上下文签票成功", acc.Username, ctx.name)
					}
					return t, "netease", nil
				}
				tried++
				lastErr = err
				logf("签票失败（%s 上下文，第 %d 次）: %v", ctx.name, attempt+1, err)
				// 网络不可达：换上下文、再重试都是同一个结果，白等 700ms × 3。
				// 日志里每个号在这上面白耗约 3 秒，9 个号就是半分钟。
				if mpay.IsNetwork(err) {
					break
				}
				time.Sleep(700 * time.Millisecond)
			}
			if mpay.IsNetwork(lastErr) {
				break
			}
		}
		if credExpired(credErrFrom(lastErr)) {
			setAccountCredState(acc.UserID, "expired", lastErr.Error())
		} else {
			// 网络类失败：不判过期，也不覆盖上一次的 ok 状态
			logf("%s：签票失败但没能连上服务器，凭证状态保持不变", displayName(acc))
		}
		return "", "", credErrFrom(lastErr)
	}
	p, _, err := buildPayloadFn(acc, dev)
	if err != nil {
		return "", "", err
	}
	t, _, err := newTicketSource().Login(p.Body)
	if err != nil {
		return "", "", err
	}
	return t, opChannel(acc), nil
}

// opChannel 是回给游戏的 login_channel。
//
// 渠道服扫码的账号（vivo 这类）必须回**服务端认的渠道名**（nearme_vivo），
// 不是账号文件里的 key（vivo）：票就是按前者签出来的，回错了游戏对不上。
func opChannel(acc Account) string {
	if v := opChannelOverride(); v != "" {
		return v
	}
	if acc.UnisdkData != "" {
		if pkg, err := parseChannelPackage(acc.UnisdkData); err == nil && pkg.Channel != "" {
			return pkg.Channel
		}
	}
	return profile.HuaweiChannel
}

// opChannelOverride 读 op14 渠道名的强制覆盖值（诊断用）。
//
// 放一个 op_channel.txt 到数据目录，里面写渠道名（huawei / netease / nearme_vivo…），
// 下次启动就会用这个名回给游戏。用来验证"游戏不认票，到底是不是渠道名的问题"：
// 应用宝（myapp）在 PC 客户端里没有对应实现，改成 huawei 看它认不认。
func opChannelOverride() string {
	b, err := os.ReadFile(filepath.Join(dataDir(), "op_channel.txt"))
	if err != nil {
		return ""
	}
	v := strings.TrimSpace(string(b))
	if v == "" || strings.HasPrefix(v, "#") {
		return ""
	}
	return v
}

// maxReplyPerClient 每个客户端最多应答几次。
//
// 票是一次性的，正常情况下第一次就该成功；多余的重试基本注定失败，
// 继续回票只会让游戏空转（登录界面明显变卡），所以到次数就停手。
const maxReplyPerClient = 3

// pidCounter 按进程统计应答次数。
type pidCounter struct {
	mu sync.Mutex
	m  map[uint32]int
}

func (c *pidCounter) Add(pid uint32, d int) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[pid] += d
	return c.m[pid]
}

// Reset 清零某个 pid 的应答计数（应答窗口过期时调用）。
func (c *pidCounter) Reset(pid uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.m, pid)
}

// 签票上下文（MPay 的 long/short game id）。
//
// a50 = 发烧平台应用。PC 版光遇按"平台发的票"校验，所以优先用它；
// ma75 = 光遇游戏应用，扫码 / 短信登录拿到的 token 属于它。
const (
	a50Long   = "aecglf6ee4aaaarz-g-a50"
	a50Short  = "a50"
	gameLong  = "aecfs5n2y4aaaakd-g-ma75"
	gameShort = "ma75"
)

// ticketContextForToken 根据 token 里绑定的应用，返回它所属的签票上下文。
//
// MPay token 是 base64 的 JSON（前缀 1-），其中 g_i 是签发它的应用 id。
// 认不出来时按光遇处理（扫码登录的老路径）。注意 mintTicket 会优先尝试
// a50，这里返回的只是回退项。
func ticketContextForToken(token string) (longID, shortID string) {
	if strings.HasPrefix(token, "1-") {
		raw := strings.TrimPrefix(token, "1-")
		if pad := len(raw) % 4; pad != 0 {
			raw += strings.Repeat("=", 4-pad)
		}
		if b, err := base64.StdEncoding.DecodeString(raw); err == nil {
			var payload struct {
				Game string `json:"g_i"`
			}
			if json.Unmarshal(b, &payload) == nil {
				switch payload.Game {
				case "aecglf6ee4aaaarz":
					return a50Long, a50Short
				case "aecfs5n2y4aaaakd":
					return gameLong, gameShort
				}
			}
		}
	}
	// 认不出来时按光遇处理（扫码登录的老路径）
	return gameLong, gameShort
}
