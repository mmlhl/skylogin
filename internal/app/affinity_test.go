package app

import "testing"

// 混合架构示例：3 个物理 P 核（每个 2 线程）+ 4 个 E 核。
// P 线程 = 掩码 0b111111 的 6 个逻辑线程。
var (
	testGroups   = []uintptr{0b00000011, 0b00001100, 0b00110000}
	testThreads  = []uintptr{0b000001, 0b000010, 0b000100, 0b001000, 0b010000, 0b100000}
	testPerfMask = uintptr(0b0000000000111111)
	testAllMask  = uintptr(0b1111111111111111)
)

func pick(total, order int) uintptr {
	return pickAffinityMask(testGroups, testThreads, testPerfMask, testAllMask, total, order)
}

func TestPickAffinityExclusivePhysicalCores(t *testing.T) {
	// 实例数 ≤ 物理 P 核数 → 一人一个物理核（同核两线程）。
	for order, want := range testGroups {
		if got := pick(3, order); got != want {
			t.Fatalf("order=%d 期望掩码 %b，得到 %b", order, want, got)
		}
	}
}

func TestPickAffinityExclusiveThreads(t *testing.T) {
	// 4~6 个实例：物理核不够分，每个实例独占一个 P 逻辑线程。
	for order := 0; order < 6; order++ {
		if got := pick(6, order); got != testThreads[order] {
			t.Fatalf("total=6 order=%d 期望线程掩码 %b，得到 %b", order, testThreads[order], got)
		}
	}
}

func TestPickAffinityAllPerfWhenTooMany(t *testing.T) {
	// 实例数超过 P 线程数：不再独占，统一绑全部 P 核（不退回 E 核）。
	for _, order := range []int{0, 3, 8} {
		if got := pick(9, order); got != testPerfMask {
			t.Fatalf("total=9 order=%d 期望 %b，得到 %b", order, testPerfMask, got)
		}
	}
}

func TestPickAffinityWrapsWhenOrderExceedsCores(t *testing.T) {
	// 顺序号理论上不越界；真越界也要取模而不是 panic。
	if got := pick(3, 4); got != testGroups[1] {
		t.Fatalf("order=4 期望回绕到第 2 个核 %b，得到 %b", testGroups[1], got)
	}
}

func TestPickAffinitySingleLaunchUsesAllPerf(t *testing.T) {
	if got := pick(1, 0); got != testPerfMask {
		t.Fatalf("单开期望绑全部 P 核 %b，得到 %b", testPerfMask, got)
	}
}

func TestPickAffinityNoHybridMeansNoPinning(t *testing.T) {
	// 非混合架构：性能核掩码等于全部核 → 保持系统默认，不绑。
	if got := pickAffinityMask([]uintptr{0b11, 0b1100}, []uintptr{0b1, 0b10, 0b100, 0b1000}, 0b1111, 0b1111, 2, 0); got != 0 {
		t.Fatalf("非混合架构不应绑核，得到 %b", got)
	}
}

func TestPickAffinityDegradesSafely(t *testing.T) {
	cases := []struct {
		name    string
		groups  []uintptr
		threads []uintptr
		perf    uintptr
		all     uintptr
		total   int
		order   int
	}{
		{"没拓扑", nil, nil, 0, 0, 4, 0},
		{"组为空", nil, testThreads, 0b111111, testAllMask, 4, 0},
		{"序号为负", testGroups, testThreads, testPerfMask, testAllMask, 4, -1},
		{"线程列表为空且超核数", testGroups, nil, testPerfMask, testAllMask, 6, 0},
	}
	for _, c := range cases {
		want := uintptr(0)
		if c.name == "线程列表为空且超核数" {
			want = testPerfMask // 没有线程列表就退回"全部 P 核"，仍然不用 E 核
		}
		if got := pickAffinityMask(c.groups, c.threads, c.perf, c.all, c.total, c.order); got != want {
			t.Fatalf("%s：期望 %b，得到 %b", c.name, want, got)
		}
	}
}

func TestBitsCount(t *testing.T) {
	if got := bitsCount(0b1011); got != 3 {
		t.Fatalf("bitsCount(0b1011)=%d，期望 3", got)
	}
}
