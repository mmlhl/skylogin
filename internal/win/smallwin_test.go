package win

import "testing"

// TestSmallWindowFloorDefaults 下限的钳制规则：越界/缺省回默认，
// 合法区间 [硬下限, 引擎下限) 内原样生效。
func TestSmallWindowFloorDefaults(t *testing.T) {
	defer SetSmallWindowFloor(false, 0, 0)

	SetSmallWindowFloor(true, 0, 0)
	if w, h := effectiveFloor(); w != DefaultSmallFloorW || h != DefaultSmallFloorH {
		t.Fatalf("缺省应回 %d×%d，得到 %d×%d", DefaultSmallFloorW, DefaultSmallFloorH, w, h)
	}
	SetSmallWindowFloor(true, 100, 100) // 比硬下限还小
	if w, _ := effectiveFloor(); w != DefaultSmallFloorW {
		t.Fatalf("低于硬下限应回默认，得到 %d", w)
	}
	SetSmallWindowFloor(true, 2000, 720) // 不小于引擎下限，没有"小"的意义
	if _, h := effectiveFloor(); h != DefaultSmallFloorH {
		t.Fatalf("不低于引擎下限应回默认，得到 %d", h)
	}
	SetSmallWindowFloor(true, 480, 270)
	if w, h := effectiveFloor(); w != 480 || h != 270 {
		t.Fatalf("合法下限应原样生效，得到 %d×%d", w, h)
	}
	SetSmallWindowFloor(false, 480, 270)
	if w, h := effectiveFloor(); w != EngineMinW || h != EngineMinH {
		t.Fatalf("关掉后应回引擎下限，得到 %d×%d", w, h)
	}
}

// TestSmallWindowBypassGuard 绕过条件：只在模式开着且目标比引擎下限小时
// 才绕过；正常尺寸或模式关着都走普通 MoveWindow。
func TestSmallWindowBypassGuard(t *testing.T) {
	defer SetSmallWindowFloor(false, 0, 0)

	if smallWindowBypass(800, 450) {
		t.Fatal("模式关着不应绕过")
	}
	SetSmallWindowFloor(true, 640, 360)
	if smallWindowBypass(EngineMinW, 720) {
		t.Fatal("不小于引擎下限不应绕过")
	}
	if !smallWindowBypass(1280, 600) {
		t.Fatal("任一维小于引擎下限都会被引擎夹回，应当绕过")
	}
	if !smallWindowBypass(640, 360) {
		t.Fatal("小窗口模式开着、目标小于引擎下限应绕过")
	}
}

// TestPlanLayoutSmallFloor 小窗口模式下平铺容量按配置下限算：
// 2560 宽的工作区按 640×360 能铺 4 列（引擎下限只有 2 列）。
func TestPlanLayoutSmallFloor(t *testing.T) {
	defer SetSmallWindowFloor(false, 0, 0)

	// 模式没开：下限应仍是引擎值
	p := CurrentLayoutPlan(LayoutRequest{Count: 4, Mode: "tile"})
	if p.MinW != EngineMinW || p.MinH != EngineMinH {
		t.Fatalf("模式没开应是引擎下限，得到 %d×%d", p.MinW, p.MinH)
	}

	SetSmallWindowFloor(true, 640, 360)
	p = CurrentLayoutPlan(LayoutRequest{Count: 12, Mode: "tile"})
	if p.MinW != 640 || p.MinH != 360 {
		t.Fatalf("规划下限应为 640×360，得到 %d×%d", p.MinW, p.MinH)
	}
	// 用固定 2560×1390 工作区验证 12 开平铺容量，避免 CI 1024×768 虚拟屏导致误判。
	p = PlanLayout(LayoutRequest{Count: 12, Mode: "tile"}, TargetRect{W: 2560, H: 1390}, p.MinW, p.MinH)
	if p.Mode != "tile" || !p.Feasible {
		t.Fatalf("12 开应可真平铺：mode=%s feasible=%v reason=%s", p.Mode, p.Feasible, p.Reason)
	}
	if len(p.Rects) != 12 {
		t.Fatalf("矩形数=%d", len(p.Rects))
	}
	for i, r := range p.Rects {
		if r.W < 640 || r.H < 360 {
			t.Fatalf("窗口%d小于配置下限：%+v", i, r)
		}
	}
}
