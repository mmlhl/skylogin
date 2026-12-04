package win

import "sync"

// —— 小窗口模式：突破引擎 1024×720 的窗口下限 ——
//
// 引擎在 WM_WINDOWPOSCHANGING 里把客户区夹回 1024×720，普通 MoveWindow
// 摆比它小的格子会被同步弹回。实测 SetWindowPos 带 SWP_NOSENDCHANGING
// 后这条消息不再发给窗口，引擎失去拦截机会，而 WM_WINDOWPOSCHANGED /
// WM_SIZE 照常到达，交换链照常重建——窗口压到 64×36 仍完整渲染，画面
// 是整体缩放不是裁剪（详见仓库外的研究记录《分析-光遇窗口尺寸限制》）。
//
// 下限默认取 640×360：再小 UI 布局失效、鼠标点不中控件，是"画面完整 +
// 仍可操作"的实用下限。硬下限已经彻底放开到 120×68：容器边框（frame.go）
// 把标题栏与四个缩放抓手全挪到了我们自己的框窗上，游戏窗再小也只是画面
// 整体缩小，框仍然可抓、可拖、可点，不再需要 320×180 这道旧门槛。留
// 120×68 纯粹是防呆——配置写坏成 0 或负数时不至于把窗口缩成一个点。
// 引擎是"不知情"被改小的，切换场景后可能按旧尺寸重排 UI——渐进排列的
// 漂移回夹会把窗口重新压回目标尺寸，监控墙顶栏的一键重排也能手动恢复。

const swpNoSendChanging = 0x0400

// 小窗口模式的默认下限与硬下限（物理像素）。导出给 app 层做配置钳制。
// 硬下限只管"别缩到看不见"，不再是可用性门槛；默认下限才是给用户的推荐值。
const (
	DefaultSmallFloorW = 640
	DefaultSmallFloorH = 360
	HardSmallFloorW    = 120
	HardSmallFloorH    = 68
)

var (
	smallFloorMu sync.Mutex
	smallOn      bool
	smallW       = int32(DefaultSmallFloorW)
	smallH       = int32(DefaultSmallFloorH)
)

// SetSmallWindowFloor 设置小窗口模式：on=false 恢复引擎默认下限
// （1024×720）；on 时 w/h 是排列规划的最小窗口尺寸（会被夹进
// [硬下限, 引擎下限) 区间，越界取默认）。app 层在启动和改设置时调用。
func SetSmallWindowFloor(on bool, w, h int) {
	smallFloorMu.Lock()
	defer smallFloorMu.Unlock()
	smallOn = on
	smallW, smallH = int32(DefaultSmallFloorW), int32(DefaultSmallFloorH)
	if on {
		if w >= HardSmallFloorW && w < EngineMinW {
			smallW = int32(w)
		}
		if h >= HardSmallFloorH && h < EngineMinH {
			smallH = int32(h)
		}
	}
}

// smallWindowEnabled 返回全局小窗口模式是否开启。
func smallWindowEnabled() bool {
	smallFloorMu.Lock()
	defer smallFloorMu.Unlock()
	return smallOn
}

// effectiveSmallFloor 返回小窗口模式下的有效下限（即使全局开关未开，也返回配置或默认 640×360）。
func effectiveSmallFloor() (int32, int32) {
	smallFloorMu.Lock()
	defer smallFloorMu.Unlock()
	if smallW >= HardSmallFloorW && smallW < EngineMinW && smallH >= HardSmallFloorH && smallH < EngineMinH {
		return smallW, smallH
	}
	return DefaultSmallFloorW, DefaultSmallFloorH
}

// effectiveFloor 返回当前生效的规划下限：小窗口模式开 = 配置的下限，
// 关 = 引擎下限。所有尺寸钳制与格位规划都从这里取值。
func effectiveFloor() (int32, int32) {
	smallFloorMu.Lock()
	defer smallFloorMu.Unlock()
	if smallOn {
		return smallW, smallH
	}
	return EngineMinW, EngineMinH
}

// smallWindowBypass 判断这次摆放要不要绕过引擎的尺寸拦截。
// 只在小窗口模式开着、且目标尺寸比引擎下限小时才带 SWP_NOSENDCHANGING
// ——正常尺寸的窗口让引擎照常收到 WM_WINDOWPOSCHANGING，不多绕一步。
func smallWindowBypass(w, hh int32) bool {
	if w >= EngineMinW && hh >= EngineMinH {
		return false
	}
	smallFloorMu.Lock()
	defer smallFloorMu.Unlock()
	return smallOn
}

// moveWindowForce 是排列路径统一的"摆窗口"：目标比引擎下限小时用
// SetWindowPos + SWP_NOSENDCHANGING 绕过拦截，其余情况走普通 MoveWindow。
// 参数是外框坐标（与 MoveWindow 一致，repaint 固定开）。
// 容器边框开启时也一律走特权路径：框要按挖孔的相对位置精确摆游戏，
// 引擎的 WM_WINDOWPOSCHANGING 钳制必须被屏蔽。
func moveWindowForce(h uintptr, x, y, w, hh int32) {
	if smallWindowBypass(w, hh) || framesEnabledNow() {
		_, _, _ = procSetWindowPos.Call(h, 0, uintptr(x), uintptr(y), uintptr(w), uintptr(hh),
			swpNoZOrder|swpNoActivate|swpNoSendChanging)
		return
	}
	_, _, _ = procMoveWindow.Call(h, uintptr(x), uintptr(y), uintptr(w), uintptr(hh), 1)
}
