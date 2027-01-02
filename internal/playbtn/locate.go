package playbtn

// 定位播放按钮：不做模板匹配、不接 OCR/模型，只做"颜色阈值 + 最大连通块。
//
// 依据（实测 2026-11-16，游戏 0.16.8.421730）：
//   - 登录界面右侧预览区里，播放三角是唯一的"暖白"实心块，RGB ≈ (249,241,213)
//   - 它四周是按钮的深色底，再外边是深蓝预览画面
//   - 三角必然完整落在按钮内部，所以点它的质心就等价于点按钮
//
// 所以顺序是：按比例圈定预览区 → 暖白阈值 → 最大连通块 → 形状 + 四周是否深色。
// 任何一条不满足就返回 false（宁可不动，也不要在游戏里乱点）。

import "sort"

const (
	// 预览区在整窗中的比例范围：留足余量，窗口尺寸/DPI 变了也还在框里
	regionX0Ratio, regionX1Ratio = 52, 94
	regionY0Ratio, regionY1Ratio = 32, 75
	// 暖白阈值
	whiteR, whiteG, whiteB = 200, 185, 140
	warmLow, warmHigh      = 15, 60 // r-b 的区间
	// 四周必须是按钮半透明深色底（60 分位感知亮度上限；日落/霞光场景下按钮底约 95~125，太阳/亮云 >= 205）
	surroundP60Max = 145
)

type warmComponent struct {
	area       int
	cx, cy     float64
	minX, minY int
	maxX, maxY int
}

// locate 在整窗画面里找播放三角，返回它的中心（窗口坐标）。
// 遍历全部暖白连通块（而非只看最大块），避免日落太阳/亮云比播放三角更大时误丢候选；
// 尺寸判据换算为真实像素区间，避免小窗口（如 398×252、592×354）下 step=1 导致格数超上限漏检。
func locate(img *image) (int, int, bool) {
	if img == nil || img.w < 160 || img.h < 90 {
		return 0, 0, false
	}
	// 自适应采样步长：按窗口较短边（或等效 4:3 高度）缩放，
	// 360p 以下为 1，720p~900p 为 4，1080p 为 6，1440p 为 8。
	refH := img.h
	if rw := img.w * 3 / 4; rw < refH {
		refH = rw
	}
	step := refH / 180
	if refH <= 900 && step > 4 {
		step = 4
	}
	if step < 1 {
		step = 1
	}

	x0 := img.w * regionX0Ratio / 100
	x1 := img.w * regionX1Ratio / 100
	y0 := img.h * regionY0Ratio / 100
	y1 := img.h * regionY1Ratio / 100

	sw := (x1 - x0 + step - 1) / step
	sh := (y1 - y0 + step - 1) / step
	if sw <= 0 || sh <= 0 {
		return 0, 0, false
	}

	mask := make([]bool, sw*sh)
	total := 0
	for sy := 0; sy < sh; sy++ {
		py := y0 + sy*step
		for sx := 0; sx < sw; sx++ {
			px := x0 + sx*step
			i := (py*img.w + px) * 4
			b, g, r := int(img.pix[i]), int(img.pix[i+1]), int(img.pix[i+2])
			warm := r - b
			if r > whiteR && g > whiteG && b > whiteB && warm > warmLow && warm < warmHigh {
				mask[sy*sw+sx] = true
				total++
			}
		}
	}
	if total < 4 {
		return 0, 0, false
	}

	comps := collectComponents(mask, sw, sh)
	if len(comps) == 0 {
		return 0, 0, false
	}

	// 真实像素尺寸阈值：兼容极小副窗（游戏 UI 不再继续缩小，约 12~22px）与大主窗（约 refH 的 2.2%~6.5%）
	minPx := refH * 18 / 1000
	if minPx < 8 {
		minPx = 8
	}
	maxPxW := refH * 75 / 1000
	if maxPxW < 28 {
		maxPxW = 28
	}
	maxPxH := refH * 85 / 1000
	if maxPxH < 32 {
		maxPxH = 32
	}

	pad := step * 3 / 2
	if pad < 5 {
		pad = 5
	}

	// 按面积从大到小筛第一个同时满足尺寸、长宽比、填充率与深色按钮底的连通块
	sort.Slice(comps, func(i, j int) bool { return comps[i].area > comps[j].area })
	for _, c := range comps {
		bw := c.maxX - c.minX + 1
		bh := c.maxY - c.minY + 1
		if bw < 3 || bh < 3 {
			continue
		}
		pw := bw * step
		ph := bh * step
		if pw < minPx || ph < minPx || pw > maxPxW || ph > maxPxH {
			continue
		}
		if pw*2 < ph || ph*2 < pw {
			continue
		}
		fill := float64(c.area) / float64(bw*bh)
		if fill < 0.38 || fill > 0.85 {
			continue
		}
		if !darkSurround(img, x0+c.minX*step, y0+c.minY*step,
			x0+c.maxX*step, y0+c.maxY*step, pad) {
			continue
		}
		return x0 + int(c.cx*float64(step)), y0 + int(c.cy*float64(step)), true
	}
	return 0, 0, false
}

// collectComponents 在二值掩膜上收集全部面积 >= 4 的 4 连通块（用栈避免递归爆栈）。
func collectComponents(mask []bool, w, h int) []warmComponent {
	seen := make([]bool, len(mask))
	stack := make([]int, 0, 64)
	var out []warmComponent
	for start := 0; start < len(mask); start++ {
		if !mask[start] || seen[start] {
			continue
		}
		seen[start] = true
		stack = append(stack[:0], start)
		a := 0
		sumX, sumY := 0, 0
		lx, ly, hx, hy := w, h, -1, -1
		for len(stack) > 0 {
			cur := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			y, x := cur/w, cur%w
			a++
			sumX += x
			sumY += y
			if x < lx {
				lx = x
			}
			if y < ly {
				ly = y
			}
			if x > hx {
				hx = x
			}
			if y > hy {
				hy = y
			}
			if x > 0 && mask[cur-1] && !seen[cur-1] {
				seen[cur-1] = true
				stack = append(stack, cur-1)
			}
			if x < w-1 && mask[cur+1] && !seen[cur+1] {
				seen[cur+1] = true
				stack = append(stack, cur+1)
			}
			if y > 0 && mask[cur-w] && !seen[cur-w] {
				seen[cur-w] = true
				stack = append(stack, cur-w)
			}
			if y < h-1 && mask[cur+w] && !seen[cur+w] {
				seen[cur+w] = true
				stack = append(stack, cur+w)
			}
		}
		if a >= 4 {
			out = append(out, warmComponent{
				area: a,
				cx:   float64(sumX) / float64(a),
				cy:   float64(sumY) / float64(a),
				minX: lx, minY: ly, maxX: hx, maxY: hy,
			})
		}
	}
	return out
}

// darkSurround 检查外接框外扩一圈（不含三角内部亮像素）的感知亮度是不是深色按钮底，
// 用来排除太阳、亮云、角色浅色块；用感知亮度替代 max(R,G,B) 以兼容暖红日落背景。
func darkSurround(img *image, x0, y0, x1, y1, pad int) bool {
	vx0, vy0 := clampInt(x0-pad, 0, img.w-1), clampInt(y0-pad, 0, img.h-1)
	vx1, vy1 := clampInt(x1+pad, 0, img.w-1), clampInt(y1+pad, 0, img.h-1)
	vals := make([]uint8, 0, (vx1-vx0+1)*(vy1-vy0+1))
	for py := vy0; py <= vy1; py++ {
		for px := vx0; px <= vx1; px++ {
			// 跳过内框中心，重点衡量外圈按钮半透明暗底
			if px >= x0 && px <= x1 && py >= y0 && py <= y1 {
				continue
			}
			i := (py*img.w + px) * 4
			b, g, r := int(img.pix[i]), int(img.pix[i+1]), int(img.pix[i+2])
			lum := (299*r + 587*g + 114*b) / 1000
			vals = append(vals, uint8(lum))
		}
	}
	if len(vals) == 0 {
		return false
	}
	sort.Slice(vals, func(i, j int) bool { return vals[i] < vals[j] })
	return int(vals[len(vals)*60/100]) <= surroundP60Max
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
