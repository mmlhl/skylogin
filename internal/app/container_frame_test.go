package app

// 小窗容器模式的两处关键行为回归：
//   1. 小窗容器要靠"全屏启动 + 排列缩到窗格"：预写镜像设置时必须写全屏，
//      否则引擎在启动早期会把窗口钳回 1024×720，窗格放不下。
//   2. 容器标题条的关闭按钮（×）与监控墙格子的 × 都走 stopClientByPID：
//      命中路由要标记"用户手动停"并清表，否则看护协程会把刚关掉的客户端
//      又补启回来。

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"skylogin/internal/fever"
	"skylogin/internal/prefs"
)

// minimalPref 造一份结构自洽的最小 PREF 文件（0 条目）。
//
// 用"键不存在"的样本是有意的：真实样本里这些键也不一定都有，
// ApplyMultiDefaults 缺键会按段补一条，正是容器模式要走的路径。
func minimalPref() []byte {
	b := make([]byte, 28)
	copy(b, "PREF")
	binary.LittleEndian.PutUint32(b[4:], 2)   // version
	binary.LittleEndian.PutUint32(b[24:], 28) // 字符串区起点 = 条目区结尾
	return b
}

// writeMirrorPrefs 在临时镜像目录里摆一份 preferences.sav，返回它的路径。
func writeMirrorPrefs(t *testing.T, mirror string) string {
	t.Helper()
	p := filepath.Join(mirror, "data", "ThatGameCompany", "com.netease.sky", "preferences.sav")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("建镜像设置目录失败: %v", err)
	}
	if err := os.WriteFile(p, minimalPref(), 0o644); err != nil {
		t.Fatalf("写镜像设置失败: %v", err)
	}
	return p
}

// TestMakeIndependentPrefsContainerFullscreen 小窗容器模式必须按"窗口模式"预写。
//
// 历史演变（2026-12 第二阶段）：早期为了绕开引擎的 1024×720 窗口下限，容器模式
// 会写 Fullscreen=1 全屏启动、再由排列把窗口缩进窗格。那条路已经被取消——
// 现在一律写 Fullscreen=0（窗口模式），尺寸由窗口出现后的
// SetWindowPos(SWP_NOSENDCHANGING) 摆放直接决定（internal/win/smallwin.go）。
// 只有业务上真的是全屏（DisplayMode == "fullscreen"）才写 1。
func TestMakeIndependentPrefsContainerFullscreen(t *testing.T) {
	oldDataDir := dataDirFn
	dataDirFn = func() string { return t.TempDir() }
	oldBatch := inMultiBatch.Load()
	inMultiBatch.Store(false) // 单开 / 副本行：显示方式听账号自己的
	oldFullscreen := nextFullscreen.Load()
	nextFullscreen.Store(false)
	t.Cleanup(func() {
		dataDirFn = oldDataDir
		inMultiBatch.Store(oldBatch)
		nextFullscreen.Store(oldFullscreen)
		nextContainerFullscreen.Store(false)
	})

	cases := []struct {
		name      string
		container bool
		display   string
		want      uint32
	}{
		{"小窗容器模式：窗口启动", true, "windowed", 0},
		{"未启用容器：保持窗口", false, "windowed", 0},
		{"真全屏：才写全屏", true, "fullscreen", 1},
	}
	for _, c := range cases {
		mirror := t.TempDir()
		p := writeMirrorPrefs(t, mirror)
		nextContainerFullscreen.Store(c.container)

		acc := Account{PlayerID: "1001", Name: "容器测试", DisplayMode: c.display}
		makeIndependentPrefs(filepath.Join(mirror, "sky.exe"), mirror, acc, "", 0)

		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("%s: 读回设置失败: %v", c.name, err)
		}
		got, err := prefs.ReadValue(b, prefs.KeyFullscreen)
		if err != nil {
			t.Fatalf("%s: 设置里没有 %s: %v", c.name, prefs.KeyFullscreen, err)
		}
		if got != c.want {
			t.Errorf("%s: %s=%d 期望 %d", c.name, prefs.KeyFullscreen, got, c.want)
		}
		if verr := prefs.Validate(b); verr != nil {
			t.Errorf("%s: 写出来的设置文件结构不自洽: %v", c.name, verr)
		}
		nextContainerFullscreen.Store(false)
	}
}

// TestStopClientByPIDCleansRegisteredAccount 关闭按钮命中已登记路由时，
// 必须标记 stopped 并清掉 clients / runningByAccount / 兜底指针。
//
// 用已经退出的虚拟 pid：关闭按钮不应该去杀任何真实进程（pid 可能已被
// 系统复用），走的是"进程已退出、只收表"那条分支。
func TestStopClientByPIDCleansRegisteredAccount(t *testing.T) {
	oldDataDir := dataDirFn
	dataDirFn = func() string { return t.TempDir() }

	clientsMu.Lock()
	oldClients, oldRunning, oldFellback := clients, runningByAccount, fellback
	clients = map[uint32]*multiSlot{}
	runningByAccount = map[string]uint32{}
	fellback = nil
	clientsMu.Unlock()
	t.Cleanup(func() {
		dataDirFn = oldDataDir
		clientsMu.Lock()
		clients, runningByAccount, fellback = oldClients, oldRunning, oldFellback
		clientsMu.Unlock()
	})

	dead := uint32(0xFFFFFFF0)
	if fever.ProcessAlive(dead) {
		t.Skipf("虚拟 pid %d 意外存活，跳过这条用例", dead)
	}

	acc := Account{PlayerID: "990001", Name: "关闭测试"}
	slot := &multiSlot{acc: &acc, pid: dead, seq: 1}
	registerClient(dead, slot)

	stopClientByPID(dead)

	if !slot.stopped {
		t.Fatal("关闭按钮必须把路由标记成用户手动停止，否则看护协程会把它补启回来")
	}
	clientsMu.Lock()
	_, inClients := clients[dead]
	_, inRunning := runningByAccount[accountKey(acc)]
	left := fellback
	clientsMu.Unlock()
	if inClients {
		t.Error("clients 里还留着已关闭的 pid")
	}
	if inRunning {
		t.Error("runningByAccount 里还留着已关闭的账号（界面会一直显示运行中）")
	}
	if left != nil {
		t.Error("兜底路由没有清掉：后续取票会发到这个已经关闭的客户端")
	}
}

// TestStopClientByPIDIgnoresZero 兜底：pid=0（没拿到进程号）时不能误伤别人。
func TestStopClientByPIDIgnoresZero(t *testing.T) {
	clientsMu.Lock()
	oldClients, oldRunning, oldFellback := clients, runningByAccount, fellback
	clients = map[uint32]*multiSlot{}
	runningByAccount = map[string]uint32{"x": 0}
	fellback = nil
	clientsMu.Unlock()
	t.Cleanup(func() {
		clientsMu.Lock()
		clients, runningByAccount, fellback = oldClients, oldRunning, oldFellback
		clientsMu.Unlock()
	})

	stopClientByPID(0)

	clientsMu.Lock()
	_, still := runningByAccount["x"]
	clientsMu.Unlock()
	if !still {
		t.Fatal("pid=0 应当直接返回，不动任何路由")
	}
}
