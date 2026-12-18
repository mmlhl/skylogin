// Package release 版本检查 / 更新日志 / 公告 / 下载渠道。
//
// 设计为可独立移除的模块：fork 想去掉更新与公告功能，删掉本目录、
// internal/web/server.go 里两处 "release" 路由注册、
// web 前端 SettingsPanel 的「网盘与关于」区块即可，其余代码零依赖。
//
// 所有对外地址集中在本文件的常量里，fork 后改这几个常量即可接入
// 自己的云端；管理接口（发布公告 / 登记版本）不在客户端，密钥只存在
// 云端项目与 GitHub Secrets 里，本仓库不含任何密钥。
package release

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"skylogin/internal/netdns"
)

// ── fork 后需要改的常量 ──────────────────────────────────────────

const (
	// APIBase 版本检查与公告的云端地址
	APIBase = "https://api-skylogin.mmlhl.party"
	// GitHubURL 仓库发布页
	GitHubURL = "https://github.com/mmlhl/skylogin/releases/latest"
	// PanURL 网盘下载页（123 云盘分享链接）
	PanURL = "https://1822397226.share.123pan.cn/123pan/87OJjv-vhMl?pwd=l5sX"
)

var (
	// apiBase 默认指向 APIBase，测试时可通过包内变量替换。
	apiBase = APIBase

	// allowDownloadURLFn 允许测试替换安装包直链校验逻辑。
	allowDownloadURLFn = defaultAllowDownloadURL
)

// DownloadLinks 关于页 / 更新提示里的下载渠道（顺序即展示顺序）。
func DownloadLinks() []struct{ Name, URL string } {
	return []struct{ Name, URL string }{
		{"GitHub 发布页", GitHubURL},
		{"123 网盘", PanURL},
	}
}

// AllowExternal 判断一个 URL 是否允许由登录器打开（下载渠道与构建溯源白名单）。
func AllowExternal(rawURL string) bool {
	for _, allowed := range []string{GitHubURL, "https://github.com/mmlhl/skylogin/releases", PanURL} {
		if rawURL == allowed || (len(rawURL) > len(allowed) && rawURL[:len(allowed)] == allowed) {
			return true
		}
	}
	if base := strings.TrimRight(strings.TrimSpace(DownloadBase), "/"); base != "" {
		if matchURLPrefix(rawURL, base) {
			return true
		}
	}
	if repoURL := TrustedRepoURL(); repoURL != "" {
		if matchURLPrefix(rawURL, repoURL+"/actions/runs") {
			return true
		}
	}
	return false
}

// AllowDownloadURL 判断一个 URL 是否允许用于应用内安装包下载。
// 仅允许 HTTPS 协议，且前缀匹配 DownloadBase 或官方仓库的 releases 路径。
func AllowDownloadURL(rawURL string) bool {
	return allowDownloadURLFn(rawURL)
}

func defaultAllowDownloadURL(rawURL string) bool {
	trimmed := strings.TrimSpace(rawURL)
	if !strings.HasPrefix(trimmed, "https://") {
		return false
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
		return false
	}
	if base := strings.TrimRight(strings.TrimSpace(DownloadBase), "/"); base != "" {
		if baseParsed, err := url.Parse(base); err == nil && strings.EqualFold(parsed.Host, baseParsed.Host) {
			if matchURLPrefix(trimmed, base) {
				return true
			}
		}
	}
	if repoURL := TrustedRepoURL(); repoURL != "" {
		if strings.EqualFold(parsed.Host, "github.com") && strings.HasPrefix(trimmed, repoURL+"/releases/") {
			return true
		}
	}
	return false
}

func matchURLPrefix(rawURL, prefix string) bool {
	return rawURL == prefix || strings.HasPrefix(rawURL, prefix+"/")
}

// ── 版本检查 ─────────────────────────────────────────────────────

// Latest 是云端登记的最新版本信息。
type Latest struct {
	Version        string `json:"version"`
	Build          int    `json:"build"`
	DownloadURL    string `json:"download_url"`
	DirectURL      string `json:"direct_url,omitempty"`
	SHA256         string `json:"sha256,omitempty"`
	Size           int64  `json:"size,omitempty"`
	AttestationURL string `json:"attestation_url,omitempty"`
	CommitSHA      string `json:"commit_sha,omitempty"`
	RunURL         string `json:"run_url,omitempty"`
	Changelog      string `json:"changelog"`
	Force          bool   `json:"force"`
	PublishedAt    string `json:"published_at"`
}

// VersionChangelog 是云端返回的单版本更新日志条目。
type VersionChangelog struct {
	Version     string `json:"version"`
	Build       int    `json:"build"`
	Changelog   string `json:"changelog"`
	PublishedAt string `json:"published_at"`
}

// CheckResult 是版本检查的完整响应（含多版本增量更新日志）。
type CheckResult struct {
	HasUpdate  bool               `json:"has_update"`
	Latest     *Latest            `json:"latest"`
	Changelogs []VersionChangelog `json:"changelogs,omitempty"`
}

// parseSemver 解析语义化版本号（允许前导 v/V 与 +... / -... 后缀，支持 2 段或 3 段整数）。
func parseSemver(raw string) ([3]int, bool) {
	var out [3]int
	s := strings.TrimSpace(raw)
	if s == "" {
		return out, false
	}
	if s[0] == 'v' || s[0] == 'V' {
		s = s[1:]
	}
	if idx := strings.IndexAny(s, "+-"); idx >= 0 {
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return out, false
	}
	for i, p := range parts {
		if p == "" {
			return out, false
		}
		for j := 0; j < len(p); j++ {
			if p[j] < '0' || p[j] > '9' {
				return out, false
			}
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// CompareSemver 比较两个语义化版本号的大小。
// 会忽略前导 v/V 与 +... / -... 后缀，支持 major.minor[.patch]（patch 默认为 0）。
// a > b 返回 (1, true)，a < b 返回 (-1, true)，相等返回 (0, true)；任一方非法返回 (0, false)。
func CompareSemver(a, b string) (int, bool) {
	pa, okA := parseSemver(a)
	pb, okB := parseSemver(b)
	if !okA || !okB {
		return 0, false
	}
	for i := 0; i < 3; i++ {
		if pa[i] > pb[i] {
			return 1, true
		}
		if pa[i] < pb[i] {
			return -1, true
		}
	}
	return 0, true
}

// CheckUpdateDetailed 用本地构建号与当前版本号查询云端最新版本及多版本更新日志。
func CheckUpdateDetailed(build int, currentVersion string, sinceBuild int) (*CheckResult, error) {
	endpoint := apiBase + "/version/check?build=" + fmtInt(build)
	if v := strings.TrimSpace(currentVersion); v != "" {
		endpoint += "&version=" + url.QueryEscape(v)
	}
	if sinceBuild > 0 {
		endpoint += "&since_build=" + fmtInt(sinceBuild)
	}

	var res CheckResult
	if err := getJSON(endpoint, &res, 0); err != nil {
		return nil, err
	}
	if res.Latest != nil {
		cmp, ok := CompareSemver(res.Latest.Version, currentVersion)
		if build <= 0 {
			if ok {
				res.HasUpdate = cmp > 0
			}
		} else {
			if ok && cmp < 0 {
				res.HasUpdate = false
			} else if ok && cmp > 0 {
				res.HasUpdate = true
			} else {
				res.HasUpdate = res.Latest.Build > build
			}
		}
		if !res.HasUpdate {
			res.Latest.Force = false
		}
		if res.HasUpdate && len(res.Changelogs) == 0 && strings.TrimSpace(res.Latest.Changelog) != "" {
			res.Changelogs = []VersionChangelog{{
				Version:     res.Latest.Version,
				Build:       res.Latest.Build,
				Changelog:   res.Latest.Changelog,
				PublishedAt: res.Latest.PublishedAt,
			}}
		}
	} else {
		res.HasUpdate = false
	}
	return &res, nil
}

// CheckUpdate 用本地构建号查询云端最新版本。
// 返回 (最新版本信息, 是否有更新, 错误)；云端没登记过版本时 latest 为 nil。
func CheckUpdate(build int) (*Latest, bool, error) {
	res, err := CheckUpdateDetailed(build, "", 0)
	if err != nil {
		return nil, false, err
	}
	if res.Latest == nil {
		return nil, false, nil
	}
	return res.Latest, res.HasUpdate, nil
}

// LookupBySHA256 根据二进制文件的 SHA-256 摘要向云端查询对应的官方发布记录。
func LookupBySHA256(sha256Hex string) (*Latest, bool, error) {
	norm := strings.ToLower(strings.TrimSpace(sha256Hex))
	if norm == "" {
		return nil, false, errors.New("sha256 不能为空")
	}
	return lookupVerify(apiBase + "/version/verify?sha256=" + url.QueryEscape(norm))
}

// LookupByBuild 根据构建号向云端查询对应的官方发布记录。
func LookupByBuild(build int) (*Latest, bool, error) {
	return lookupVerify(apiBase + "/version/verify?build=" + fmtInt(build))
}

func lookupVerify(endpoint string) (*Latest, bool, error) {
	var res struct {
		Found  bool    `json:"found"`
		Record *Latest `json:"record"`
	}
	if err := getJSON(endpoint, &res, 0); err != nil {
		return nil, false, err
	}
	if !res.Found || res.Record == nil {
		return nil, false, nil
	}
	return res.Record, true, nil
}

// ── 公告 ─────────────────────────────────────────────────────────

// AnnouncementContent 公告正文（云端 JSON 字符串解析后的结构）。
type AnnouncementContent struct {
	AuthorWords string   `json:"author_words"`
	Fixes       []string `json:"fixes"`
	Updates     []string `json:"updates"`
}

// Announcement 一条公告。Version 是公告序号（客户端记住见过的最大值做增量）。
type Announcement struct {
	ID        int                 `json:"id"`
	Type      string              `json:"type"`
	Title     string              `json:"title"`
	Content   AnnouncementContent `json:"content"`
	Version   int                 `json:"version"`
	BuildCode int                 `json:"build_code"`
	CreatedAt string              `json:"created_at"`
}

// Announcements 增量拉取 since 之后的公告（按序号升序，最多 50 条）。
func Announcements(since int) ([]Announcement, error) {
	var list []Announcement
	if err := getJSON(APIBase+"/announcements?version="+fmtInt(since), &list, 0); err != nil {
		return nil, err
	}
	return list, nil
}

// ── HTTP 基础 ─────────────────────────────────────────────────────

// client 查版本 / 公告用。GitHub 的 API 域名在国内同样会被 DNS 拦，
// 接上兜底后至少不会把"解析失败"当成"没有新版本"。
// 8 秒是为了给兜底链留出时间：系统解析最多 4 秒，之后还要问公共 DNS。
var client = netdns.NewClient(8 * time.Second)

func getJSON(url string, out any, _ int) error {
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("云端返回 %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return errors.New("响应解析失败")
	}
	return nil
}

func fmtInt(n int) string {
	return fmt.Sprintf("%d", n)
}
