package release

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/fulcio/certificate"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/verify"

	"skylogin/internal/netdns"
)

//go:embed trusted_root.json
var embeddedTrustedRoot []byte

// ProvenanceStatus 表示客户端二进制文件的构建溯源校验状态。
type ProvenanceStatus string

const (
	ProvenanceVerified   ProvenanceStatus = "verified"   // 官方 GitHub Actions 构建证明校验通过
	ProvenanceDisabled   ProvenanceStatus = "disabled"   // 已关闭官方校验（社区/自定义构建）
	ProvenanceDev        ProvenanceStatus = "dev"        // 本地开发构建
	ProvenanceUnverified ProvenanceStatus = "unverified" // 暂无构建证明或无法联网校验
	ProvenanceMismatch   ProvenanceStatus = "mismatch"   // 校验未通过（签名无效/仓库不符/哈希不匹配）
)

// ProvenanceResult 为构建溯源校验的详细结果。
type ProvenanceResult struct {
	Status     ProvenanceStatus `json:"status"`
	Summary    string           `json:"summary"`
	Detail     string           `json:"detail,omitempty"`
	SHA256     string           `json:"sha256,omitempty"`
	Repo       string           `json:"repo,omitempty"`
	Workflow   string           `json:"workflow,omitempty"`
	CommitSHA  string           `json:"commit_sha,omitempty"`
	RunURL     string           `json:"run_url,omitempty"`
	Version    string           `json:"version,omitempty"`
	Build      int              `json:"build,omitempty"`
	VerifiedAt string           `json:"verified_at,omitempty"`
	FromCache  bool             `json:"from_cache,omitempty"`
}

const maxBundleBytes = 2 << 20 // 2 MiB

var (
	trustedRootOnce sync.Once
	trustedRootVal  *root.TrustedRoot
	trustedRootErr  error

	bundleHTTPClient = netdns.NewClient(15 * time.Second)
)

func loadTrustedRoot() (*root.TrustedRoot, error) {
	trustedRootOnce.Do(func() {
		trustedRootVal, trustedRootErr = root.NewTrustedRootFromJSON(embeddedTrustedRoot)
	})
	return trustedRootVal, trustedRootErr
}

// FileSHA256 计算指定文件的 SHA-256（小写十六进制）和字节大小。
func FileSHA256(path string) (sha256Hex string, size int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()

	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// VerifyBundleBytes 使用内置 Sigstore Trusted Root 对构建证明 Bundle 与制品 SHA-256 进行离线密码学校验。
func VerifyBundleBytes(bundleJSON []byte, artifactSHA256Hex string) ProvenanceResult {
	normSHA := strings.ToLower(strings.TrimSpace(artifactSHA256Hex))
	if !ProvenanceEnabled() {
		return ProvenanceResult{
			Status:  ProvenanceDisabled,
			Summary: "已关闭官方正版校验（自定义构建）",
			SHA256:  normSHA,
		}
	}

	digestBytes, err := hex.DecodeString(normSHA)
	if err != nil || len(digestBytes) != sha256.Size {
		return ProvenanceResult{
			Status:  ProvenanceMismatch,
			Summary: "未通过官方正版构建校验",
			Detail:  "无效的 SHA-256 摘要格式",
			SHA256:  normSHA,
		}
	}

	tr, err := loadTrustedRoot()
	if err != nil {
		return ProvenanceResult{
			Status:  ProvenanceMismatch,
			Summary: "未通过官方正版构建校验",
			Detail:  "加载内置 Sigstore 根信任失败：" + err.Error(),
			SHA256:  normSHA,
		}
	}

	var b bundle.Bundle
	if err := b.UnmarshalJSON(bundleJSON); err != nil {
		return ProvenanceResult{
			Status:  ProvenanceMismatch,
			Summary: "未通过官方正版构建校验",
			Detail:  "解析构建证明文件失败：" + err.Error(),
			SHA256:  normSHA,
		}
	}

	v, err := verify.NewVerifier(
		tr,
		verify.WithSignedCertificateTimestamps(1),
		verify.WithTransparencyLog(1),
		verify.WithObserverTimestamps(1),
	)
	if err != nil {
		return ProvenanceResult{
			Status:  ProvenanceMismatch,
			Summary: "未通过官方正版构建校验",
			Detail:  "初始化校验器失败：" + err.Error(),
			SHA256:  normSHA,
		}
	}

	repoURL := TrustedRepoURL()
	issuerMatcher, err := verify.NewIssuerMatcher("https://token.actions.githubusercontent.com", "")
	if err != nil {
		return ProvenanceResult{
			Status:  ProvenanceMismatch,
			Summary: "未通过官方正版构建校验",
			Detail:  "构造签发者匹配规则失败：" + err.Error(),
			SHA256:  normSHA,
		}
	}

	wf := strings.TrimPrefix(strings.TrimSpace(TrustedWorkflowPath), "/")
	var sanPattern string
	if wf != "" {
		sanPattern = "^" + regexp.QuoteMeta(repoURL+"/"+wf) + "@.+"
	} else {
		sanPattern = "^" + regexp.QuoteMeta(repoURL+"/") + ".+"
	}
	sanMatcher, err := verify.NewSANMatcher("", sanPattern)
	if err != nil {
		return ProvenanceResult{
			Status:  ProvenanceMismatch,
			Summary: "未通过官方正版构建校验",
			Detail:  "构造工作流身份匹配规则失败：" + err.Error(),
			SHA256:  normSHA,
		}
	}

	certID, err := verify.NewCertificateIdentity(
		sanMatcher,
		issuerMatcher,
		certificate.Extensions{SourceRepositoryURI: repoURL},
	)
	if err != nil {
		return ProvenanceResult{
			Status:  ProvenanceMismatch,
			Summary: "未通过官方正版构建校验",
			Detail:  "构造证书身份策略失败：" + err.Error(),
			SHA256:  normSHA,
		}
	}

	res, err := v.Verify(
		&b,
		verify.NewPolicy(
			verify.WithArtifactDigest("sha256", digestBytes),
			verify.WithCertificateIdentity(certID),
		),
	)
	if err != nil {
		return ProvenanceResult{
			Status:  ProvenanceMismatch,
			Summary: "未通过官方正版构建校验",
			Detail:  err.Error(),
			SHA256:  normSHA,
		}
	}

	out := ProvenanceResult{
		Status:     ProvenanceVerified,
		Summary:    "已通过 GitHub 官方构建正版校验",
		SHA256:     normSHA,
		Repo:       strings.Trim(strings.TrimSpace(TrustedRepo), "/"),
		VerifiedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if res != nil && res.VerifiedIdentity != nil {
		out.CommitSHA = res.VerifiedIdentity.SourceRepositoryDigest
		out.Workflow = res.VerifiedIdentity.BuildSignerURI
		out.RunURL = res.VerifiedIdentity.RunInvocationURI
	}
	return out
}

// FetchBundleBytes 从远程地址下载 Sigstore 构建证明 Bundle（最大限制 2 MiB）。
func FetchBundleBytes(ctx context.Context, attestationURL string) ([]byte, error) {
	if strings.TrimSpace(attestationURL) == "" {
		return nil, errors.New("构建证明地址为空")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, attestationURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := bundleHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载构建证明失败，HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBundleBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBundleBytes {
		return nil, errors.New("构建证明文件过大（超过 2 MiB 限制）")
	}
	return data, nil
}

// VerifyFileWithCache 校验本地可执行文件的官方构建证明。
// 优先尝试本地缓存的 Bundle（完全离线）；若缓存缺失或未通过且允许联网，再向云端查询并拉取证明。
func VerifyFileWithCache(ctx context.Context, exePath string, cachedBundlePath string, expectedBuild int, online bool) (ProvenanceResult, []byte) {
	sha, _, err := FileSHA256(exePath)
	if err != nil {
		return ProvenanceResult{
			Status:  ProvenanceUnverified,
			Summary: "无法读取待校验文件：" + err.Error(),
			Build:   expectedBuild,
		}, nil
	}
	if !ProvenanceEnabled() {
		return ProvenanceResult{
			Status:  ProvenanceDisabled,
			Summary: "已关闭官方正版校验（自定义构建）",
			SHA256:  sha,
			Build:   expectedBuild,
		}, nil
	}
	if expectedBuild <= 0 {
		return ProvenanceResult{
			Status:  ProvenanceDev,
			Summary: "本地开发构建，未启用正式版校验",
			SHA256:  sha,
			Build:   expectedBuild,
		}, nil
	}

	if cachedBundlePath != "" {
		if cachedBytes, readErr := os.ReadFile(cachedBundlePath); readErr == nil && len(cachedBytes) > 0 {
			res := VerifyBundleBytes(cachedBytes, sha)
			if res.Status == ProvenanceVerified {
				res.FromCache = true
				if res.Build == 0 {
					res.Build = expectedBuild
				}
				return res, cachedBytes
			}
		}
	}

	if !online {
		return ProvenanceResult{
			Status:  ProvenanceUnverified,
			Summary: "离线状态，暂未验证官方构建证明",
			SHA256:  sha,
			Build:   expectedBuild,
		}, nil
	}

	record, found, err := LookupBySHA256(sha)
	if err != nil {
		return ProvenanceResult{
			Status:  ProvenanceUnverified,
			Summary: "无法连接校验服务器：" + err.Error(),
			SHA256:  sha,
			Build:   expectedBuild,
		}, nil
	}

	if found && record != nil {
		if record.AttestationURL == "" {
			return ProvenanceResult{
				Status:    ProvenanceUnverified,
				Summary:   "该历史版本发布时尚未接入构建证明",
				SHA256:    sha,
				Repo:      strings.Trim(strings.TrimSpace(TrustedRepo), "/"),
				CommitSHA: record.CommitSHA,
				RunURL:    record.RunURL,
				Version:   record.Version,
				Build:     record.Build,
			}, nil
		}

		bundleBytes, fetchErr := FetchBundleBytes(ctx, record.AttestationURL)
		if fetchErr != nil {
			return ProvenanceResult{
				Status:    ProvenanceUnverified,
				Summary:   "无法下载官方构建证明：" + fetchErr.Error(),
				SHA256:    sha,
				Repo:      strings.Trim(strings.TrimSpace(TrustedRepo), "/"),
				CommitSHA: record.CommitSHA,
				RunURL:    record.RunURL,
				Version:   record.Version,
				Build:     record.Build,
			}, nil
		}

		res := VerifyBundleBytes(bundleBytes, sha)
		if res.Version == "" {
			res.Version = record.Version
		}
		if res.Build == 0 {
			res.Build = record.Build
		}
		if res.CommitSHA == "" {
			res.CommitSHA = record.CommitSHA
		}
		if res.RunURL == "" {
			res.RunURL = record.RunURL
		}
		return res, bundleBytes
	}

	if expectedBuild > 0 {
		if buildRecord, buildFound, buildErr := LookupByBuild(expectedBuild); buildErr == nil && buildFound && buildRecord != nil {
			expectedSHA := strings.ToLower(strings.TrimSpace(buildRecord.SHA256))
			if expectedSHA != "" && !strings.EqualFold(expectedSHA, sha) {
				return ProvenanceResult{
					Status:    ProvenanceMismatch,
					Summary:   "文件哈希与官方构建记录不符，可能已被修改",
					Detail:    fmt.Sprintf("本地 SHA-256: %s，官方记录 SHA-256: %s", sha, expectedSHA),
					SHA256:    sha,
					Repo:      strings.Trim(strings.TrimSpace(TrustedRepo), "/"),
					CommitSHA: buildRecord.CommitSHA,
					RunURL:    buildRecord.RunURL,
					Version:   buildRecord.Version,
					Build:     buildRecord.Build,
				}, nil
			}
		}
	}

	return ProvenanceResult{
		Status:  ProvenanceUnverified,
		Summary: "云端未找到该文件的官方构建记录，可能是第三方修改版或尚未发布",
		SHA256:  sha,
		Build:   expectedBuild,
	}, nil
}
