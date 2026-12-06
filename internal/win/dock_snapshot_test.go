//go:build windows

package win

import (
	"strings"
	"testing"
)

func TestEncodeBGRADownscaleToJPEGDataURL(t *testing.T) {
	w, h := 960, 540
	bgra := make([]byte, w*h*4)
	for i := 0; i < w*h; i++ {
		p := i * 4
		bgra[p] = 40    // B
		bgra[p+1] = 140 // G
		bgra[p+2] = 220 // R
		bgra[p+3] = 255 // A
	}
	url := encodeBGRADownscaleToJPEGDataURL(bgra, w, h, 480)
	if !strings.HasPrefix(url, "data:image/jpeg;base64,") {
		t.Fatalf("应生成 JPEG Data URL，实际前缀: %.32s", url)
	}
	if len(url) < 100 {
		t.Fatalf("JPEG Data URL 过短: %d", len(url))
	}
	if empty := encodeBGRADownscaleToJPEGDataURL(nil, 0, 0, 480); empty != "" {
		t.Fatalf("空输入应返回空串，实际: %q", empty)
	}
}
