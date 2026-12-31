package win

import "testing"

// TestSolvePresetPrimaryPriority 验证多主位偏好列表按 primaryKeys 顺序选主位，且主区面积最大。
func TestSolvePresetPrimaryPriority(t *testing.T) {
	keys := []string{"acc-0", "acc-1", "acc-2", "acc-3"}

	for _, preset := range []string{"auto", "top", "right"} {
		// 传入多个 primaryKeys：acc-3 在最前，而 acc-0 排在 keys 列表首位
		res, err := SolvePreset(preset, keys, 1894, 1080, DockChrome, []string{"acc-3", "acc-0", "acc-1"}, DefaultTarget)
		if err != nil {
			t.Fatalf("SolvePreset(%s) 失败: %v", preset, err)
		}
		var mainItem PresetItem
		var maxAuxArea float64
		for _, it := range res.Items {
			area := it.W * it.H
			if it.Zone == "center" {
				mainItem = it
			} else if area > maxAuxArea {
				maxAuxArea = area
			}
		}
		if mainItem.Key != "acc-3" {
			t.Fatalf("preset=%s 应按 primaryKeys[0] 将 acc-3 放入主区，实际 main=%q", preset, mainItem.Key)
		}
		if mainItem.W*mainItem.H <= maxAuxArea {
			t.Fatalf("preset=%s 主区面积 %.0f 应严格大于副窗最大面积 %.0f", preset, mainItem.W*mainItem.H, maxAuxArea)
		}
	}
}

// TestSolvePresetDualPrimaryOrder 验证 dual 预设优先将 primaryKeys 中的前两个合法账号放入双主位。
func TestSolvePresetDualPrimaryOrder(t *testing.T) {
	keys := []string{"acc-0", "acc-1", "acc-2", "acc-3"}

	// 传入 2 个有效 primaryKeys，且第 2 个（acc-2）不是列表首元素 acc-0
	res, err := SolvePreset("dual", keys, 1894, 1080, DockChrome, []string{"missing", "acc-3", "acc-2", "acc-0"}, DefaultTarget)
	if err != nil {
		t.Fatalf("SolvePreset(dual) 失败: %v", err)
	}
	if res.CenterCols != 2 {
		t.Fatalf("dual 模式 CenterCols 应为 2，实际 %d", res.CenterCols)
	}
	var centerItems []PresetItem
	for _, it := range res.Items {
		if it.Zone == "center" {
			centerItems = append(centerItems, it)
		}
	}
	if len(centerItems) != 2 {
		t.Fatalf("dual 模式应有 2 个主区槽位，实际 %v", centerItems)
	}
	hit := map[string]PresetItem{
		centerItems[0].Key: centerItems[0],
		centerItems[1].Key: centerItems[1],
	}
	p1, ok1 := hit["acc-3"]
	p2, ok2 := hit["acc-2"]
	if !ok1 || !ok2 {
		t.Fatalf("dual 模式应把 acc-3 与 acc-2 放入双主位，实际 %v", centerItems)
	}
	if p1.X >= p2.X {
		t.Fatalf("第一主位 acc-3 应在左侧（X=%.1f < %.1f）", p1.X, p2.X)
	}

	// 只传 1 个有效 primaryKey（且它是列表首元素之外的账号）时，第二主位回退取 keys 首个非 main 账号
	fallbackRes, err := SolvePreset("dual", keys, 1894, 1080, DockChrome, []string{"acc-3"}, DefaultTarget)
	if err != nil {
		t.Fatalf("SolvePreset(dual fallback) 失败: %v", err)
	}
	fallbackCenters := map[string]bool{}
	for _, it := range fallbackRes.Items {
		if it.Zone == "center" {
			fallbackCenters[it.Key] = true
		}
	}
	if len(fallbackCenters) != 2 || !fallbackCenters["acc-3"] || !fallbackCenters["acc-0"] {
		t.Fatalf("仅 1 个有效 primaryKey 时应回退取 keys 首个非 main 账号 acc-0，实际 %v", fallbackCenters)
	}
}
