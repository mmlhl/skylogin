//go:build windows

package win

import "testing"

func TestScaleSnapshotSize(t *testing.T) {
	cases := []struct {
		w, h, maxW int32
		wantW      int32
		wantH      int32
	}{
		{0, 100, 480, 0, 0},
		{100, 0, 480, 0, 0},
		{320, 180, 480, 320, 180},
		{1920, 1080, 0, 1920, 1080},
		{1920, 1080, 480, 480, 270},
		{2560, 1440, 480, 480, 270},
		{1000, 1, 480, 480, 1},
	}
	for _, tc := range cases {
		gotW, gotH := scaleSnapshotSize(tc.w, tc.h, tc.maxW)
		if gotW != tc.wantW || gotH != tc.wantH {
			t.Fatalf("scaleSnapshotSize(%d,%d,%d) = (%d,%d), want (%d,%d)",
				tc.w, tc.h, tc.maxW, gotW, gotH, tc.wantW, tc.wantH)
		}
	}
}

func TestParkedGamesStateMachine(t *testing.T) {
	const fakeHwnd uintptr = 0xDEADBEEF
	parkedMu.Lock()
	delete(parkedGames, fakeHwnd)
	parkedMu.Unlock()

	if isGameParkedForDrag(fakeHwnd) {
		t.Fatalf("expected unparked initially")
	}

	orig := windowRect{left: 100, top: 120, right: 500, bottom: 420}
	parkGameOffscreen(fakeHwnd, orig)
	if !isGameParkedForDrag(fakeHwnd) {
		t.Fatalf("expected parked after parkGameOffscreen")
	}

	// 二次停放不应覆盖最初的 orig
	parkGameOffscreen(fakeHwnd, windowRect{left: -32000, top: -32000, right: -31600, bottom: -31700})
	parkedMu.Lock()
	gotOrig := parkedGames[fakeHwnd]
	parkedMu.Unlock()
	if gotOrig != orig {
		t.Fatalf("expected original rect %+v preserved, got %+v", orig, gotOrig)
	}

	unparkGameToRect(fakeHwnd, 200, 220, 400, 300)
	if isGameParkedForDrag(fakeHwnd) {
		t.Fatalf("expected unparked after unparkGameToRect")
	}

	// 测试 restoreParkedGameIfAny 清理状态
	parkGameOffscreen(fakeHwnd, orig)
	restoreParkedGameIfAny(fakeHwnd)
	if isGameParkedForDrag(fakeHwnd) {
		t.Fatalf("expected unparked after restoreParkedGameIfAny")
	}
}
