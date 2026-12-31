package channel

import (
	"strings"
	"testing"
)

func TestLoginScriptsHaveDomainWhitelistGuard(t *testing.T) {
	cases := []struct {
		name      string
		script    string
		guardPart string
		hookVar   string
	}{
		{
			name:      "B站",
			script:    BiliLoginScript(),
			guardPart: `bilibili\.com|biligame\.com|163\.com|netease\.com`,
			hookVar:   `window.__skyBiliHooked`,
		},
		{
			name:      "4399",
			script:    M4399LoginScript(),
			guardPart: `4399\.com|4399api\.com|4399pk\.com|163\.com|netease\.com`,
			hookVar:   `window.__skyM4399Hooked`,
		},
		{
			name:      "vivo",
			script:    VivoLoginScript("sub-1"),
			guardPart: `vivo\.com\.cn|vivo\.com|163\.com|netease\.com`,
			hookVar:   `window.__skyVivoHooked`,
		},
	}

	for _, tc := range cases {
		guardIdx := strings.Index(tc.script, tc.guardPart)
		if guardIdx < 0 {
			t.Fatalf("%s 注入脚本缺少域名白名单守卫 %q", tc.name, tc.guardPart)
		}
		hookIdx := strings.Index(tc.script, tc.hookVar)
		if hookIdx < 0 {
			t.Fatalf("%s 注入脚本缺少幂等标记 %q", tc.name, tc.hookVar)
		}
		if guardIdx > hookIdx {
			t.Fatalf("%s 域名守卫必须位于幂等标记与 DOM 操作之前", tc.name)
		}
	}
}
