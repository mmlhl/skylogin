package mpayhost

// 无头（UILess*）流程的事件解析。
//
// 背景：UILessUrsLogin 失败时（实测手机号账号在 devices/{udid}/users 收到
// 403），DLL 不会走槽位 1 的登录完成回调，只往槽位 25 发几条 JSON 事件，
// 然后就没了下文：
//
//	server_api          {"status":403,"url":"…/devices/{udid}/users",…}
//	login_finish        {"account_num":1,"result":"fail",…}
//	channel_login_flow  {"event_name":"login_done","status":10,
//	                     "event_data":{"code":1,"login_type":"netease","result":1},…}
//
// 以前槽位 25 只被 buildCallbacksLogged 拿来记日志，没人读这些事件：
// ProbeUILess 只能等满 WaitSec（45 秒）再主动 GetUserTicket，而
// onTicketResult 在取票失败时又报 OK:true，最终界面显示「登录成功，但 MPay
// 没有返回票据」——提示和真实原因完全相反。
//
// 这里把槽位 25 换成会解析事件的回调：认到登录失败就立刻 emit 真正的失败，
// 并带上第一个出错的接口状态码。

import (
	"encoding/json"
	"fmt"
	"strings"
	"syscall"
)

// uilessEventSlot 是 UILess* 系列接口发 JSON 事件用的回调槽位（实测；
// a2 = 事件名，a3 = JSON）。buildCallbacksLogged 会先给每个槽位装上记日志
// 的回调，ProbeUILess 再调 installUILessEventHook 把这个槽位换成本文件的解析版。
const uilessEventSlot = 25

// UILess 调用期间由 DLL 线程的回调写、ProbeUILess 读（和 host.go 的 slots
// 共用同一把 mu）。
var (
	lastAPIError string // 本次调用里第一条 server_api 的 4xx/5xx 描述
	ursLoginUID  string // 本次 UILessUrsLogin 的账号名：失败时用来判断是不是手机号
)

// installUILessEventHook 把事件槽换成会解析事件的回调。
// 必须在 buildCallbacksLogged() 之后调用。
func installUILessEventHook() {
	vtable[uilessEventSlot] = syscall.NewCallback(onUILessEvent)
}

// resetUILessEventState 清掉上一次调用留下的状态（ProbeUILess 开始时调）。
func resetUILessEventState() {
	mu.Lock()
	lastAPIError = ""
	ursLoginUID = ""
	mu.Unlock()
}

// onUILessEvent 是事件槽（25）的回调：照旧记一行日志，再解析事件。
// 回调跑在 DLL 的原生线程上，只做解析、记状态和一次非阻塞 emit。
func onUILessEvent(a1, a2, a3 uintptr) uintptr {
	logf("回调槽位 %d 被触发  a1=%s  a2=%s  a3=%s",
		uilessEventSlot, argText(a1), argText(a2), argText(a3))
	ev, _ := readStringAt(a2)
	payload, ok := readJSONAt(a3)
	if ev == "" && !ok {
		return 0
	}
	e := classifyUILessEvent(ev, payload)
	switch {
	case e.APIError != "":
		mu.Lock()
		if lastAPIError == "" {
			lastAPIError = e.APIError
		}
		mu.Unlock()
		logf("[urs] 接口报错: %s", e.APIError)
	case e.LoginFail:
		failUILessLogin()
	}
	return 0
}

// uilessEvent 是从一条 DLL 事件里读出的结论（纯解析，方便单测）。
type uilessEvent struct {
	APIError  string // server_api 返回 4xx/5xx 时的描述，如 `HTTP 403（devices/…/users）`
	LoginFail bool   // login_finish result=fail，或 channel_login_flow 的 login_done 失败
}

// classifyUILessEvent 解析事件槽（uilessEventSlot）的事件名和 JSON 内容。
//
// 实测事件形态（a2 = 事件名，a3 = JSON）：
//
//	server_api          {"status":403,"url":"https://…/devices/{udid}/users",…}
//	login_finish        {"account_num":1,"result":"fail",…}
//	channel_login_flow  {"event_name":"login_done","status":10,
//	                     "event_data":{"code":1,"login_type":"netease","result":1},…}
//
// 注意 server_api 的 status 不全是 HTTP 状态：DNS/网络层失败会是负数
// （实测 -4），只有 400–599 才是服务端返回的错误码。
func classifyUILessEvent(ev, payload string) uilessEvent {
	var out uilessEvent
	var m map[string]any
	if payload != "" {
		_ = json.Unmarshal([]byte(payload), &m)
	}
	switch ev {
	case "server_api":
		status, _ := m["status"].(float64)
		if int(status) < 400 || int(status) > 599 {
			return out
		}
		out.APIError = fmt.Sprintf("HTTP %d", int(status))
		if raw, _ := m["url"].(string); raw != "" {
			if p := shortAPIPath(raw); p != "" {
				out.APIError += "（" + p + "）"
			}
		}
	case "login_finish":
		if res, _ := m["result"].(string); strings.EqualFold(res, "fail") {
			out.LoginFail = true
		}
	case "channel_login_flow":
		if name, _ := m["event_name"].(string); name == "login_done" {
			if status, ok := m["status"].(float64); ok && status != 0 {
				out.LoginFail = true
			}
			if ed, ok := m["event_data"].(map[string]any); ok {
				if r, ok := ed["result"].(float64); ok && r != 0 {
					out.LoginFail = true
				}
			}
		}
	}
	return out
}

// shortAPIPath 把 server_api 的完整 URL 缩成「倒数第三段/…/最后一段」
// （…/games/{gid}/devices/{udid}/users → devices/…/users）：错误文案里够
// 定位接口，又不把设备号这类长串带到界面上。
func shortAPIPath(raw string) string {
	raw = strings.SplitN(raw, "?", 2)[0]
	if i := strings.Index(raw, "://"); i >= 0 {
		rest := raw[i+3:]
		j := strings.Index(rest, "/")
		if j < 0 {
			return ""
		}
		raw = rest[j+1:]
	}
	segs := strings.Split(strings.Trim(raw, "/"), "/")
	switch {
	case len(segs) >= 3 && segs[len(segs)-1] != "" && segs[len(segs)-3] != "":
		return segs[len(segs)-3] + "/…/" + segs[len(segs)-1]
	case len(segs) > 0 && segs[len(segs)-1] != "":
		return segs[len(segs)-1]
	default:
		return ""
	}
}

// isPhoneLogin 判断账号是不是 11 位手机号（1 开头的纯数字）。
func isPhoneLogin(user string) bool {
	if len(user) != 11 || user[0] != '1' {
		return false
	}
	for i := 1; i < len(user); i++ {
		if user[i] < '0' || user[i] > '9' {
			return false
		}
	}
	return true
}

// failUILessLogin 把事件里的失败变成一次真正的失败结果。
func failUILessLogin() {
	mu.Lock()
	apiErr := lastAPIError
	uid := ursLoginUID
	got := append([]string(nil), slots...)
	mu.Unlock()

	msg := "登录失败：服务端拒绝了这次登录"
	if apiErr != "" {
		msg = "登录失败：服务端返回 " + apiErr
	}
	if isPhoneLogin(uid) {
		msg += "。手机号账号可能无法走无头登录：可改用该账号绑定的邮箱作为登录名重试，或改用「手机验证码登录」/「扫码登录」"
	}
	logf("[urs] %s", msg)
	emit(Result{OK: false, Error: msg, Slots: got})
}

// fixTicketlessResult 纠正「无头流程里取票失败却报 OK:true」的假成功。
//
// onTicketResult 在 code!=0 或票为空时总是发 OK:true +「登录成功，但 MPay
// 没有返回票据」。官方窗流程（loginOK=true）这样报没问题：登录回调确实成功过，
// 上层还能用回调里的 token 兜底。但无头流程没有登录回调（loginOK=false），
// GetUserTicket 就是唯一的路——票没拿到、也不是渠道包，就说明登录确实没成，
// OK 要翻回 false。
func fixTicketlessResult(res Result) Result {
	if !res.OK || res.Ticket != "" || res.Channel != "" || loginReady() {
		return res
	}
	logf("[urs] 取票失败且没有登录回调，按登录失败处理（原提示: %s）", res.Error)
	res.OK = false
	res.Error = "没有从 MPay 拿到票据（登录没有完成）"
	return res
}
