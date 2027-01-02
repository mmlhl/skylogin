package playbtn

import "testing"

func makeBGRA(w, h int, r, g, b uint8) *image {
	pix := make([]byte, w*h*4)
	for i := 0; i < len(pix); i += 4 {
		pix[i] = b
		pix[i+1] = g
		pix[i+2] = r
		pix[i+3] = 255
	}
	return &image{w: w, h: h, pix: pix}
}

func fillRect(im *image, x0, y0, x1, y1 int, r, g, b uint8) {
	for y := y0; y <= y1; y++ {
		if y < 0 || y >= im.h {
			continue
		}
		for x := x0; x <= x1; x++ {
			if x < 0 || x >= im.w {
				continue
			}
			i := (y*im.w + x) * 4
			im.pix[i] = b
			im.pix[i+1] = g
			im.pix[i+2] = r
		}
	}
}

// drawPlayButton 在 (cx, cy) 画一个带半透明暗色圆角底的暖白右指播放三角。
func drawPlayButton(im *image, cx, cy, triW, triH int, bgR, bgG, bgB uint8) {
	fillRect(im, cx-triW, cy-triH, cx+triW, cy+triH, bgR, bgG, bgB)
	x0 := cx - triW/2
	y0 := cy - triH/2
	for dy := 0; dy < triH; dy++ {
		distCenter := dy - triH/2
		if distCenter < 0 {
			distCenter = -distCenter
		}
		span := triW * (triH/2 - distCenter) / (triH / 2)
		for dx := 0; dx <= span; dx++ {
			px, py := x0+dx, y0+dy
			if px >= 0 && px < im.w && py >= 0 && py < im.h {
				i := (py*im.w + px) * 4
				im.pix[i] = 213
				im.pix[i+1] = 241
				im.pix[i+2] = 249
			}
		}
	}
}

func TestLocateWithBrightSunsetSunAndSmallWindows(t *testing.T) {
	// 场景 1：1754x915 大主窗 + 右侧巨大日落暖白太阳干扰 + 暖红按钮底
	hero := makeBGRA(1754, 915, 190, 110, 90)
	// 巨大暖白太阳（比播放三角大得多）
	fillRect(hero, 1400, 320, 1580, 500, 250, 240, 210)
	drawPlayButton(hero, 1183, 457, 26, 26, 130, 95, 80)
	x, y, ok := locate(hero)
	if !ok {
		t.Fatalf("大主窗日落太阳干扰下应识别到播放按钮")
	}
	if x < 1160 || x > 1205 || y < 435 || y > 480 {
		t.Fatalf("大主窗坐标偏差: got=(%d,%d), want≈(1183,457)", x, y)
	}

	// 场景 2：398x252 小副窗（step=1，三角约 13x15px，位于右侧 0.84）
	small := makeBGRA(398, 252, 185, 105, 85)
	drawPlayButton(small, 334, 156, 14, 16, 125, 92, 78)
	x, y, ok = locate(small)
	if !ok {
		t.Fatalf("398x252 小副窗应识别到播放按钮")
	}
	if x < 320 || x > 348 || y < 142 || y > 170 {
		t.Fatalf("小副窗坐标偏差: got=(%d,%d), want≈(334,156)", x, y)
	}

	// 场景 3：592x354 中副窗（step=1，三角约 16x19px）
	mid := makeBGRA(592, 354, 185, 105, 85)
	drawPlayButton(mid, 498, 220, 17, 20, 125, 92, 78)
	x, y, ok = locate(mid)
	if !ok {
		t.Fatalf("592x354 副窗应识别到播放按钮")
	}
	if x < 482 || x > 514 || y < 204 || y > 236 {
		t.Fatalf("中副窗坐标偏差: got=(%d,%d), want≈(498,220)", x, y)
	}

	// 场景 4：纯日落无按钮（不能误点太阳）
	noBtn := makeBGRA(1754, 915, 190, 110, 90)
	fillRect(noBtn, 1400, 320, 1580, 500, 250, 240, 210)
	if bx, by, ok := locate(noBtn); ok {
		t.Fatalf("无按钮画面不应误识别: got=(%d,%d)", bx, by)
	}
}

func TestHasTransitionedRejectsHoverAndCloudAnimation(t *testing.T) {
	// 构造 398x252 小窗登录准备界面：左侧纯黑公告栏 + 顶部白图标，右侧 3D 预览 + 播放按钮
	makeLogin := func(skyR, skyG, skyB uint8, hoverRing bool) *image {
		im := makeBGRA(398, 252, skyR, skyG, skyB)
		fillRect(im, 0, 0, 165, 251, 8, 8, 8)     // 左侧静态黑底公告栏
		fillRect(im, 20, 10, 140, 36, 240, 240, 240) // 顶部白图标与分割线
		drawPlayButton(im, 334, 156, 14, 16, 40, 48, 70)
		if hoverRing {
			// 按钮外圈亮白悬停边框
			fillRect(im, 312, 134, 356, 136, 250, 250, 250)
			fillRect(im, 312, 176, 356, 178, 250, 250, 250)
		}
		return im
	}

	before := makeLogin(35, 50, 115, false)
	// 右侧云层变亮 + 按钮出现亮白悬停框，总变化 > 5% 但仍在准备界面
	stillLogin := makeLogin(75, 95, 160, true)
	if hasTransitioned(before, stillLogin, 334, 156) {
		t.Fatalf("仍在登录准备界面（仅悬停白框 + 右侧云层变化）不应误判为已进入游戏")
	}

	// 真正切进游戏大厅：左侧公告栏与播放按钮全部消失，整屏变为 3D 场景
	lobby := makeBGRA(398, 252, 28, 65, 95)
	fillRect(lobby, 140, 160, 240, 230, 180, 160, 90)
	if !hasTransitioned(before, lobby, 334, 156) {
		t.Fatalf("真正切入游戏大厅后应准确判定已进入")
	}
}
