package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func saveTrustConfig(t *testing.T) {
	t.Helper()
	origRepo := TrustedRepo
	origWF := TrustedWorkflowPath
	origEnable := EnableProvenanceCheck
	origDL := DownloadBase
	origAPIBase := apiBase
	origAllowDL := allowDownloadURLFn
	t.Cleanup(func() {
		TrustedRepo = origRepo
		TrustedWorkflowPath = origWF
		EnableProvenanceCheck = origEnable
		DownloadBase = origDL
		apiBase = origAPIBase
		allowDownloadURLFn = origAllowDL
	})
}

func TestTrustConfig(t *testing.T) {
	saveTrustConfig(t)

	TrustedRepo = "mmlhl/skylogin"
	EnableProvenanceCheck = true
	if !ProvenanceEnabled() {
		t.Fatal("默认配置下 ProvenanceEnabled 应为 true")
	}
	if got := TrustedRepoURL(); got != "https://github.com/mmlhl/skylogin" {
		t.Fatalf("TrustedRepoURL() = %q, 期望 https://github.com/mmlhl/skylogin", got)
	}

	TrustedRepo = " /custom-owner/custom-repo/ "
	if got := TrustedRepoURL(); got != "https://github.com/custom-owner/custom-repo" {
		t.Fatalf("TrustedRepoURL() = %q", got)
	}

	TrustedRepo = ""
	if ProvenanceEnabled() {
		t.Fatal("TrustedRepo 为空时 ProvenanceEnabled 应为 false")
	}
	if got := TrustedRepoURL(); got != "" {
		t.Fatalf("TrustedRepo 为空时 TrustedRepoURL() 应为空，实际为 %q", got)
	}

	TrustedRepo = "mmlhl/skylogin"
	EnableProvenanceCheck = false
	if ProvenanceEnabled() {
		t.Fatal("EnableProvenanceCheck=false 时 ProvenanceEnabled 应为 false")
	}
}

func TestAllowExternalAndDownloadURL(t *testing.T) {
	saveTrustConfig(t)

	TrustedRepo = "mmlhl/skylogin"
	DownloadBase = "https://dl-skylogin.mmlhl.party"

	allowExternalCases := []struct {
		url  string
		want bool
	}{
		{GitHubURL, true},
		{"https://1822397226.share.123pan.cn/123pan/87OJjv-vhMl?pwd=l5sX", false},
		{"https://dl-skylogin.mmlhl.party/v1.0.0/skylogin.exe", true},
		{"https://dl-skylogin.mmlhl.party", true},
		{"https://dl-skylogin.mmlhl.party.evil.com/skylogin.exe", false},
		{"https://github.com/mmlhl/skylogin/actions/runs/123456", true},
		{"https://github.com/mmlhl/skylogin/actions/runs", true},
		{"https://evil.example.com/skylogin.exe", false},
	}
	for _, tc := range allowExternalCases {
		if got := AllowExternal(tc.url); got != tc.want {
			t.Errorf("AllowExternal(%q) = %v, 期望 %v", tc.url, got, tc.want)
		}
	}

	allowDLCases := []struct {
		url  string
		want bool
	}{
		{"https://dl-skylogin.mmlhl.party/releases/skylogin.exe", true},
		{"https://github.com/mmlhl/skylogin/releases/download/v1.0.0/skylogin.exe", true},
		{"http://dl-skylogin.mmlhl.party/releases/skylogin.exe", false},
		{"https://dl-skylogin.mmlhl.party.evil.com/skylogin.exe", false},
		{"https://user:pass@dl-skylogin.mmlhl.party/skylogin.exe", false},
		{"https://github.com/other/repo/releases/download/v1.0.0/skylogin.exe", false},
		{"", false},
	}
	for _, tc := range allowDLCases {
		if got := AllowDownloadURL(tc.url); got != tc.want {
			t.Errorf("AllowDownloadURL(%q) = %v, 期望 %v", tc.url, got, tc.want)
		}
	}

	TrustedRepo = ""
	if AllowDownloadURL("https://github.com/mmlhl/skylogin/releases/download/v1.0.0/skylogin.exe") {
		t.Fatal("TrustedRepo 为空时不应允许 GitHub releases 直链")
	}
}

func TestFileSHA256(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.bin")
	payload := []byte("skylogin-test-binary-payload")
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	sum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(sum[:])

	gotHex, gotSize, err := FileSHA256(path)
	if err != nil {
		t.Fatalf("FileSHA256 返回错误: %v", err)
	}
	if gotHex != wantHex {
		t.Fatalf("SHA256 = %q, 期望 %q", gotHex, wantHex)
	}
	if gotSize != int64(len(payload)) {
		t.Fatalf("size = %d, 期望 %d", gotSize, len(payload))
	}
}

func TestVerifyBundleBytes(t *testing.T) {
	saveTrustConfig(t)

	// 1. 关闭校验模式
	TrustedRepo = ""
	res := VerifyBundleBytes([]byte("{}"), strings.Repeat("a", 64))
	if res.Status != ProvenanceDisabled {
		t.Fatalf("关闭校验时 Status = %q, 期望 %q", res.Status, ProvenanceDisabled)
	}

	// 2. 开启校验但 SHA-256 非法
	TrustedRepo = "mmlhl/skylogin"
	EnableProvenanceCheck = true
	res = VerifyBundleBytes([]byte("{}"), "not-a-sha256")
	if res.Status != ProvenanceMismatch {
		t.Fatalf("非法 SHA-256 时 Status = %q, 期望 %q", res.Status, ProvenanceMismatch)
	}

	// 3. 开启校验但 Bundle JSON 非法
	res = VerifyBundleBytes([]byte("{invalid-json"), strings.Repeat("ab", 32))
	if res.Status != ProvenanceMismatch {
		t.Fatalf("非法 Bundle JSON 时 Status = %q, 期望 %q", res.Status, ProvenanceMismatch)
	}
}

func TestLookupAndVerifyFileWithCache(t *testing.T) {
	saveTrustConfig(t)

	dir := t.TempDir()
	exePath := filepath.Join(dir, "skylogin.exe")
	payload := []byte("fake-skylogin-binary")
	if err := os.WriteFile(exePath, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	localSHA := hex.EncodeToString(sum[:])

	// Dev 构建直接返回 ProvenanceDev
	res, _ := VerifyFileWithCache(context.Background(), exePath, "", 0, false)
	if res.Status != ProvenanceDev {
		t.Fatalf("build=0 时 Status = %q, 期望 %q", res.Status, ProvenanceDev)
	}

	// 离线模式返回 ProvenanceUnverified
	res, _ = VerifyFileWithCache(context.Background(), exePath, "", 42, false)
	if res.Status != ProvenanceUnverified {
		t.Fatalf("离线模式 Status = %q, 期望 %q", res.Status, ProvenanceUnverified)
	}

	// 在线查询：SHA-256 未找到，但 build 42 对应了不同的官方 SHA-256 -> ProvenanceMismatch
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/version/verify" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("sha256") == localSHA {
			_ = json.NewEncoder(w).Encode(map[string]any{"found": false})
			return
		}
		if r.URL.Query().Get("build") == "42" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"found": true,
				"record": Latest{
					Version: "v1.2.3",
					Build:   42,
					SHA256:  strings.Repeat("ff", 32),
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"found": false})
	}))
	defer srv.Close()
	apiBase = srv.URL

	rec, found, err := LookupByBuild(42)
	if err != nil || !found || rec == nil || rec.Build != 42 {
		t.Fatalf("LookupByBuild(42) 意外结果: rec=%+v found=%v err=%v", rec, found, err)
	}

	res, _ = VerifyFileWithCache(context.Background(), exePath, "", 42, true)
	if res.Status != ProvenanceMismatch {
		t.Fatalf("哈希不匹配时 Status = %q, 期望 %q", res.Status, ProvenanceMismatch)
	}
}

func waitDownloaderDone(t *testing.T, d *Downloader) DownloadState {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st := d.Status()
		if st.Status != "downloading" && st.Status != "verifying" {
			return st
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("Downloader 超时未结束，当前状态: %+v", d.Status())
	return DownloadState{}
}

func TestDownloaderHappyPathAndWarnings(t *testing.T) {
	saveTrustConfig(t)

	payload := []byte(strings.Repeat("skylogin-installer-data-", 1024))
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/skylogin.exe":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(payload)
		case "/version/verify":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"found": false})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	apiBase = srv.URL
	allowDownloadURLFn = func(raw string) bool {
		return strings.HasPrefix(raw, srv.URL+"/")
	}

	latest := Latest{
		Version:   "v2.0.0",
		Build:     100,
		DirectURL: srv.URL + "/skylogin.exe",
		SHA256:    wantSHA,
		Size:      int64(len(payload)),
	}

	// 1. currentIsOfficial=true 时未通过证明校验应设置 RequiresConfirm=true
	dest1 := t.TempDir()
	dl := NewDownloader()
	if err := dl.Start(latest, dest1, true); err != nil {
		t.Fatalf("Start 失败: %v", err)
	}
	st := waitDownloaderDone(t, dl)
	if st.Status != "ready" {
		t.Fatalf("期望 ready，实际 %+v", st)
	}
	if st.Percent != 100 || st.Downloaded != int64(len(payload)) || st.SHA256 != wantSHA {
		t.Fatalf("进度或哈希不符合预期: %+v", st)
	}
	if !st.RequiresConfirm || st.Warning == "" {
		t.Fatalf("currentIsOfficial=true 且无证明时应要求确认并给出 Warning: %+v", st)
	}
	if _, err := os.Stat(st.StagedPath); err != nil {
		t.Fatalf("暂存文件不存在 %q: %v", st.StagedPath, err)
	}
	if _, err := os.Stat(filepath.Join(dest1, stagedDownloadName)); !os.IsNotExist(err) {
		t.Fatalf("临时 .download 文件应已被重命名/清理")
	}

	applied, err := dl.MarkApplying()
	if err != nil || applied.Status != "applying" {
		t.Fatalf("MarkApplying 失败: state=%+v err=%v", applied, err)
	}
	dl.Reset()
	if dl.Status().Status != "idle" {
		t.Fatalf("Reset 后期望 idle，实际 %q", dl.Status().Status)
	}

	// 2. currentIsOfficial=false 时不强制二次确认
	dest2 := t.TempDir()
	if err := dl.Start(latest, dest2, false); err != nil {
		t.Fatalf("第二次 Start 失败: %v", err)
	}
	st2 := waitDownloaderDone(t, dl)
	if st2.Status != "ready" {
		t.Fatalf("期望 ready，实际 %+v", st2)
	}
	if st2.RequiresConfirm {
		t.Fatalf("currentIsOfficial=false 时 RequiresConfirm 应为 false: %+v", st2)
	}
}

func TestDownloaderSHA256Mismatch(t *testing.T) {
	saveTrustConfig(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("corrupted-bytes"))
	}))
	defer srv.Close()

	allowDownloadURLFn = func(raw string) bool {
		return strings.HasPrefix(raw, srv.URL+"/")
	}

	dest := t.TempDir()
	dl := NewDownloader()
	err := dl.Start(Latest{
		Version:   "v2.0.1",
		Build:     101,
		DirectURL: srv.URL + "/skylogin.exe",
		SHA256:    strings.Repeat("00", 32),
	}, dest, true)
	if err != nil {
		t.Fatalf("Start 失败: %v", err)
	}

	st := waitDownloaderDone(t, dl)
	if st.Status != "error" || !strings.Contains(st.Error, "SHA-256") {
		t.Fatalf("期望 SHA-256 校验失败错误状态，实际 %+v", st)
	}
	if _, err := os.Stat(filepath.Join(dest, stagedDownloadName)); !os.IsNotExist(err) {
		t.Fatal("SHA-256 失败后应删除 .download 文件")
	}
}

func TestDownloaderCancel(t *testing.T) {
	saveTrustConfig(t)

	started := make(chan struct{})
	releaseSrv := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1048576")
		_, _ = w.Write([]byte("partial-chunk"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		close(started)
		select {
		case <-r.Context().Done():
		case <-releaseSrv:
		}
	}))
	defer func() {
		close(releaseSrv)
		srv.Close()
	}()

	allowDownloadURLFn = func(raw string) bool {
		return strings.HasPrefix(raw, srv.URL+"/")
	}

	dest := t.TempDir()
	dl := NewDownloader()
	if err := dl.Start(Latest{
		Version:   "v2.0.2",
		Build:     102,
		DirectURL: srv.URL + "/skylogin.exe",
	}, dest, true); err != nil {
		t.Fatalf("Start 失败: %v", err)
	}

	<-started
	dl.Cancel()

	st := dl.Status()
	if st.Status != "cancelled" {
		t.Fatalf("Cancel 后期望 cancelled，实际 %+v", st)
	}
	if _, err := os.Stat(filepath.Join(dest, stagedDownloadName)); !os.IsNotExist(err) {
		t.Fatal("Cancel 后应清理 .download 临时文件")
	}
}

func TestCompareSemver(t *testing.T) {
	cases := []struct {
		a, b   string
		want   int
		wantOK bool
	}{
		{"1.9.0+dev", "1.9.0", 0, true},
		{"v1.9.0+dev.dirty", "V1.9.0", 0, true},
		{"1.9.1", "1.9.0+dev", 1, true},
		{"1.10.0", "1.9.9", 1, true},
		{"1.8.9", "1.9.0", -1, true},
		{"1.9", "1.9.0", 0, true},
		{"1.9.0-rc.1", "1.9.0", 0, true},
		{"dev", "1.9.0", 0, false},
		{"1.9.0", "dev", 0, false},
		{"", "1.9.0", 0, false},
		{"1.9.0.1", "1.9.0", 0, false},
	}

	for _, tc := range cases {
		got, ok := CompareSemver(tc.a, tc.b)
		if ok != tc.wantOK || got != tc.want {
			t.Errorf("CompareSemver(%q, %q) = (%d, %v), 期望 (%d, %v)", tc.a, tc.b, got, ok, tc.want, tc.wantOK)
		}
	}
}

func TestCheckUpdateDetailed(t *testing.T) {
	saveTrustConfig(t)

	multiChangelogs := []VersionChangelog{
		{Version: "1.9.0", Build: 33, Changelog: "新增多版本日志展示", PublishedAt: "2026-12-18T10:00:00Z"},
		{Version: "1.8.0", Build: 30, Changelog: "优化扫码稳定性", PublishedAt: "2026-12-10T10:00:00Z"},
	}
	allChangelogs := []VersionChangelog{
		{Version: "1.9.0", Build: 33, Changelog: "新增多版本日志展示", PublishedAt: "2026-12-18T10:00:00Z"},
		{Version: "1.8.0", Build: 30, Changelog: "优化扫码稳定性", PublishedAt: "2026-12-10T10:00:00Z"},
		{Version: "1.7.1", Build: 28, Changelog: "修复窗口布局保存", PublishedAt: "2026-12-05T10:00:00Z"},
	}

	var gotBuild, gotVersion, gotSince string
	var serverResp CheckResult

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/version/check" {
			http.NotFound(w, r)
			return
		}
		gotBuild = r.URL.Query().Get("build")
		gotVersion = r.URL.Query().Get("version")
		gotSince = r.URL.Query().Get("since_build")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(serverResp)
	}))
	defer srv.Close()
	apiBase = srv.URL

	t.Run("dev构建同版本不误报更新即使旧Worker返回has_update=true", func(t *testing.T) {
		serverResp = CheckResult{
			HasUpdate: true,
			Latest: &Latest{
				Version:     "1.9.0",
				Build:       33,
				Changelog:   "1.9.0 发布",
				Force:       true,
				PublishedAt: "2026-12-18T10:00:00Z",
			},
		}
		res, err := CheckUpdateDetailed(0, "1.9.0+dev", 0)
		if err != nil {
			t.Fatalf("CheckUpdateDetailed 返回错误: %v", err)
		}
		if gotBuild != "0" || gotVersion != "1.9.0+dev" || gotSince != "" {
			t.Fatalf("请求参数不符合预期: build=%q version=%q since=%q", gotBuild, gotVersion, gotSince)
		}
		if res.HasUpdate {
			t.Fatalf("同版本 dev 构建不应误报更新: %+v", res)
		}
		if res.Latest == nil || res.Latest.Force {
			t.Fatalf("无更新时 Force 应被清零: %+v", res.Latest)
		}
	})

	t.Run("dev构建落后版本正常提示更新并保留多版本日志", func(t *testing.T) {
		serverResp = CheckResult{
			HasUpdate: true,
			Latest: &Latest{
				Version:     "1.9.0",
				Build:       33,
				Changelog:   "新增多版本日志展示",
				PublishedAt: "2026-12-18T10:00:00Z",
			},
			Changelogs: multiChangelogs,
		}
		res, err := CheckUpdateDetailed(0, "1.8.0+dev", 0)
		if err != nil {
			t.Fatalf("CheckUpdateDetailed 返回错误: %v", err)
		}
		if !res.HasUpdate {
			t.Fatalf("1.8.0+dev 对比 1.9.0 应有更新")
		}
		if len(res.Changelogs) != 2 || res.Changelogs[0].Version != "1.9.0" || res.Changelogs[1].Version != "1.8.0" {
			t.Fatalf("多版本 Changelogs 不符合预期: %+v", res.Changelogs)
		}
	})

	t.Run("正式构建同build同版本无更新", func(t *testing.T) {
		serverResp = CheckResult{
			HasUpdate: false,
			Latest: &Latest{
				Version:     "1.9.0",
				Build:       33,
				Changelog:   "新增多版本日志展示",
				PublishedAt: "2026-12-18T10:00:00Z",
			},
		}
		res, err := CheckUpdateDetailed(33, "1.9.0", 0)
		if err != nil {
			t.Fatalf("CheckUpdateDetailed 返回错误: %v", err)
		}
		if res.HasUpdate {
			t.Fatalf("build=33, version=1.9.0 对比云端 1.9.0(33) 不应有更新")
		}
	})

	t.Run("正式构建跨多版本升级保留全部中间日志", func(t *testing.T) {
		serverResp = CheckResult{
			HasUpdate: true,
			Latest: &Latest{
				Version:     "1.9.0",
				Build:       33,
				Changelog:   "新增多版本日志展示",
				PublishedAt: "2026-12-18T10:00:00Z",
			},
			Changelogs: allChangelogs,
		}
		res, err := CheckUpdateDetailed(26, "1.7.0", 26)
		if err != nil {
			t.Fatalf("CheckUpdateDetailed 返回错误: %v", err)
		}
		if gotBuild != "26" || gotVersion != "1.7.0" || gotSince != "26" {
			t.Fatalf("请求参数不符合预期: build=%q version=%q since=%q", gotBuild, gotVersion, gotSince)
		}
		if !res.HasUpdate {
			t.Fatalf("build=26, version=1.7.0 对比云端 1.9.0(33) 应有更新")
		}
		if len(res.Changelogs) != 3 {
			t.Fatalf("期望保留 3 条中间更新日志，实际 %d: %+v", len(res.Changelogs), res.Changelogs)
		}
	})

	t.Run("兼容旧Worker未返回changelogs时用latest.changelog兜底", func(t *testing.T) {
		serverResp = CheckResult{
			HasUpdate: true,
			Latest: &Latest{
				Version:     "1.9.0",
				Build:       33,
				Changelog:   "单版本更新说明",
				PublishedAt: "2026-12-18T10:00:00Z",
			},
		}
		res, err := CheckUpdateDetailed(26, "1.7.0", 0)
		if err != nil {
			t.Fatalf("CheckUpdateDetailed 返回错误: %v", err)
		}
		if !res.HasUpdate || len(res.Changelogs) != 1 || res.Changelogs[0].Changelog != "单版本更新说明" {
			t.Fatalf("单版本兜底日志不符合预期: %+v", res.Changelogs)
		}
	})
}
