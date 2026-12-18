package release

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"skylogin/internal/netdns"
)

// DownloadState 表示应用内更新包的下载、校验与暂存状态。
type DownloadState struct {
	Status           string            `json:"status"` // idle | downloading | verifying | ready | applying | error | cancelled
	Version          string            `json:"version,omitempty"`
	Build            int               `json:"build,omitempty"`
	Downloaded       int64             `json:"downloaded"`
	Total            int64             `json:"total"`
	Percent          float64           `json:"percent"`
	SpeedBps         int64             `json:"speed_bps"`
	StagedPath       string            `json:"-"`
	StagedBundlePath string            `json:"-"`
	SHA256           string            `json:"sha256,omitempty"`
	Provenance       *ProvenanceResult `json:"provenance,omitempty"`
	RequiresConfirm  bool              `json:"requires_confirm"`
	Warning          string            `json:"warning,omitempty"`
	Error            string            `json:"error,omitempty"`
}

const (
	stagedDownloadName = "skylogin.exe.download"
	stagedBinaryName   = "skylogin.exe.new"
	stagedBundleName   = "skylogin.exe.new.sigstore.json"
)

var downloadHTTPClient = netdns.NewClient(0)

// Downloader 管理应用内更新包的安全下载、完整性校验与 Sigstore 构建证明验证。
// 所有方法均线程安全。
type Downloader struct {
	mu     sync.Mutex
	state  DownloadState
	cancel context.CancelFunc
	done   chan struct{}
	dlPath string
	gen    uint64
}

// NewDownloader 创建一个处于 idle 状态的更新下载器。
func NewDownloader() *Downloader {
	return &Downloader{
		state: DownloadState{Status: "idle"},
	}
}

// Status 返回当前下载状态的快照副本。
func (d *Downloader) Status() DownloadState {
	d.mu.Lock()
	defer d.mu.Unlock()
	return cloneDownloadState(d.state)
}

// Start 启动后台下载与校验任务。
// 若已有任务正在下载或校验中，返回错误。
func (d *Downloader) Start(latest Latest, destDir string, currentIsOfficial bool) error {
	if strings.TrimSpace(latest.DirectURL) == "" {
		return errors.New("该版本未提供应用内直链下载地址")
	}
	if !AllowDownloadURL(latest.DirectURL) {
		return errors.New("下载地址不在受信任域名白名单内，已拒绝下载")
	}
	if strings.TrimSpace(destDir) == "" {
		return errors.New("下载目标目录不能为空")
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return fmt.Errorf("创建下载目录失败：%w", err)
	}

	d.mu.Lock()
	if d.state.Status == "downloading" || d.state.Status == "verifying" || d.state.Status == "applying" {
		d.mu.Unlock()
		return errors.New("已有更新任务正在进行中")
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	dlPath := filepath.Join(destDir, stagedDownloadName)

	d.gen++
	myGen := d.gen
	d.cancel = cancel
	d.done = done
	d.dlPath = dlPath
	d.state = DownloadState{
		Status:  "downloading",
		Version: latest.Version,
		Build:   latest.Build,
		Total:   latest.Size,
	}
	d.mu.Unlock()

	go d.run(ctx, myGen, done, latest, destDir, dlPath, currentIsOfficial)
	return nil
}

// Cancel 取消正在进行的下载任务，并清理临时下载文件。
func (d *Downloader) Cancel() {
	d.mu.Lock()
	d.gen++
	cancel := d.cancel
	done := d.done
	dlPath := d.dlPath
	d.cancel = nil
	d.done = nil
	d.dlPath = ""
	if d.state.Status == "downloading" || d.state.Status == "verifying" || d.state.Status == "ready" {
		if d.state.StagedPath != "" {
			_ = os.Remove(d.state.StagedPath)
		}
		if d.state.StagedBundlePath != "" {
			_ = os.Remove(d.state.StagedBundlePath)
		}
		d.state.Status = "cancelled"
		d.state.SpeedBps = 0
		d.state.StagedPath = ""
		d.state.StagedBundlePath = ""
		d.state.RequiresConfirm = false
		d.state.Warning = ""
	}
	d.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
	if dlPath != "" {
		_ = os.Remove(dlPath)
	}
}

// MarkApplying 在安装包准备就绪后将其状态切换为 applying，防止并发重复安装或重置。
func (d *Downloader) MarkApplying() (DownloadState, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state.Status != "ready" {
		return cloneDownloadState(d.state), fmt.Errorf("当前状态（%s）不可执行更新安装", d.state.Status)
	}
	d.state.Status = "applying"
	return cloneDownloadState(d.state), nil
}

// Reset 在未处于下载或校验中时重置状态为 idle。
func (d *Downloader) Reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state.Status == "downloading" || d.state.Status == "verifying" {
		return
	}
	d.gen++
	d.cancel = nil
	d.done = nil
	d.dlPath = ""
	d.state = DownloadState{Status: "idle"}
}

func (d *Downloader) run(ctx context.Context, myGen uint64, done chan struct{}, latest Latest, destDir, dlPath string, currentIsOfficial bool) {
	defer close(done)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, latest.DirectURL, nil)
	if err != nil {
		d.fail(ctx, myGen, dlPath, "构造下载请求失败："+err.Error())
		return
	}

	resp, err := downloadHTTPClient.Do(req)
	if err != nil {
		d.fail(ctx, myGen, dlPath, "下载失败："+err.Error())
		return
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		d.fail(ctx, myGen, dlPath, fmt.Sprintf("下载服务器返回状态码 %d", resp.StatusCode))
		return
	}

	total := resp.ContentLength
	if total <= 0 && latest.Size > 0 {
		total = latest.Size
	}

	f, err := os.Create(dlPath)
	if err != nil {
		resp.Body.Close()
		d.fail(ctx, myGen, dlPath, "创建临时文件失败："+err.Error())
		return
	}

	downloaded, copyErr := d.copyWithProgress(ctx, myGen, f, resp.Body, total)
	closeFileErr := f.Close()
	resp.Body.Close()

	if copyErr != nil {
		d.fail(ctx, myGen, dlPath, "下载中断："+copyErr.Error())
		return
	}
	if closeFileErr != nil {
		d.fail(ctx, myGen, dlPath, "写入临时文件失败："+closeFileErr.Error())
		return
	}
	if d.isStale(ctx, myGen) {
		_ = os.Remove(dlPath)
		return
	}

	finalTotal := total
	if finalTotal <= 0 || downloaded > finalTotal {
		finalTotal = downloaded
	}

	d.mu.Lock()
	if d.gen != myGen || ctx.Err() != nil {
		d.mu.Unlock()
		_ = os.Remove(dlPath)
		return
	}
	d.state.Status = "verifying"
	d.state.Downloaded = downloaded
	d.state.Total = finalTotal
	d.state.Percent = 100
	d.state.SpeedBps = 0
	d.mu.Unlock()

	sha, _, err := FileSHA256(dlPath)
	if err != nil {
		d.fail(ctx, myGen, dlPath, "计算下载文件 SHA-256 失败："+err.Error())
		return
	}

	if expected := strings.TrimSpace(latest.SHA256); expected != "" && !strings.EqualFold(sha, expected) {
		d.fail(ctx, myGen, dlPath, "下载文件 SHA-256 校验失败，可能传输损坏，请重试")
		return
	}

	var (
		provPtr          *ProvenanceResult
		stagedBundlePath string
		requiresConfirm  bool
		warning          string
	)

	if ProvenanceEnabled() {
		var prov ProvenanceResult
		var bundleBytes []byte

		if strings.TrimSpace(latest.AttestationURL) != "" {
			if !AllowDownloadURL(latest.AttestationURL) {
				prov = ProvenanceResult{
					Status:    ProvenanceMismatch,
					Summary:   "构建证明地址不在受信任域名白名单内",
					SHA256:    sha,
					Version:   latest.Version,
					Build:     latest.Build,
					CommitSHA: latest.CommitSHA,
					RunURL:    latest.RunURL,
				}
			} else if b, fetchErr := FetchBundleBytes(ctx, latest.AttestationURL); fetchErr != nil {
				if d.isStale(ctx, myGen) {
					_ = os.Remove(dlPath)
					return
				}
				prov = ProvenanceResult{
					Status:    ProvenanceUnverified,
					Summary:   "无法下载官方构建证明：" + fetchErr.Error(),
					SHA256:    sha,
					Version:   latest.Version,
					Build:     latest.Build,
					CommitSHA: latest.CommitSHA,
					RunURL:    latest.RunURL,
				}
			} else {
				if d.isStale(ctx, myGen) {
					_ = os.Remove(dlPath)
					return
				}
				prov = VerifyBundleBytes(b, sha)
				if prov.Version == "" {
					prov.Version = latest.Version
				}
				if prov.Build == 0 {
					prov.Build = latest.Build
				}
				if prov.CommitSHA == "" {
					prov.CommitSHA = latest.CommitSHA
				}
				if prov.RunURL == "" {
					prov.RunURL = latest.RunURL
				}
				if prov.Status == ProvenanceVerified {
					bundleBytes = b
				}
			}
		} else {
			prov, bundleBytes = VerifyFileWithCache(ctx, dlPath, "", latest.Build, true)
			if d.isStale(ctx, myGen) {
				_ = os.Remove(dlPath)
				return
			}
			if prov.Version == "" {
				prov.Version = latest.Version
			}
		}

		if prov.Status == ProvenanceVerified && len(bundleBytes) > 0 {
			bundlePath := filepath.Join(destDir, stagedBundleName)
			if writeErr := os.WriteFile(bundlePath, bundleBytes, 0o644); writeErr == nil {
				stagedBundlePath = bundlePath
			}
		}

		if currentIsOfficial && prov.Status != ProvenanceVerified {
			requiresConfirm = true
			if prov.Status == ProvenanceMismatch {
				warning = "新版本未通过官方正版构建校验（签名或构建来源不匹配），可能存在篡改风险；如您确认信任该来源，仍可选择继续安装。"
			} else {
				warning = fmt.Sprintf("新版本暂未通过官方正版构建校验（%s）；如您确认信任该来源，仍可选择继续安装。", prov.Summary)
			}
		}

		provCopy := prov
		provPtr = &provCopy
	}

	if d.isStale(ctx, myGen) {
		_ = os.Remove(dlPath)
		return
	}

	stagedPath := filepath.Join(destDir, stagedBinaryName)
	_ = os.Remove(stagedPath)
	if stagedBundlePath == "" {
		_ = os.Remove(filepath.Join(destDir, stagedBundleName))
	}
	if err := os.Rename(dlPath, stagedPath); err != nil {
		d.fail(ctx, myGen, dlPath, "暂存更新文件失败："+err.Error())
		return
	}

	d.mu.Lock()
	if d.gen != myGen || ctx.Err() != nil {
		d.mu.Unlock()
		_ = os.Remove(stagedPath)
		if stagedBundlePath != "" {
			_ = os.Remove(stagedBundlePath)
		}
		return
	}
	d.cancel = nil
	d.dlPath = ""
	d.state.Status = "ready"
	d.state.StagedPath = stagedPath
	d.state.StagedBundlePath = stagedBundlePath
	d.state.SHA256 = sha
	d.state.Provenance = provPtr
	d.state.RequiresConfirm = requiresConfirm
	d.state.Warning = warning
	d.state.Percent = 100
	d.state.SpeedBps = 0
	d.mu.Unlock()
}

func (d *Downloader) copyWithProgress(ctx context.Context, myGen uint64, dst io.Writer, src io.Reader, total int64) (int64, error) {
	buf := make([]byte, 32*1024)
	var downloaded int64

	windowStart := time.Now()
	var windowBytes int64
	var speedBps int64

	for {
		if ctx.Err() != nil {
			return downloaded, ctx.Err()
		}
		n, readErr := src.Read(buf)
		if n > 0 {
			written, writeErr := dst.Write(buf[:n])
			downloaded += int64(written)
			windowBytes += int64(written)
			if writeErr != nil {
				return downloaded, writeErr
			}
			if written != n {
				return downloaded, io.ErrShortWrite
			}

			now := time.Now()
			elapsed := now.Sub(windowStart)
			if elapsed >= 250*time.Millisecond {
				speedBps = int64(float64(windowBytes) / elapsed.Seconds())
				windowStart = now
				windowBytes = 0
			} else if speedBps == 0 && elapsed > 0 {
				speedBps = int64(float64(windowBytes) / elapsed.Seconds())
			}

			var pct float64
			if total > 0 {
				pct = float64(downloaded) * 100 / float64(total)
				if pct > 100 {
					pct = 100
				}
			}

			d.mu.Lock()
			if d.gen != myGen || ctx.Err() != nil {
				d.mu.Unlock()
				return downloaded, context.Canceled
			}
			d.state.Downloaded = downloaded
			if total > 0 {
				d.state.Total = total
			}
			d.state.Percent = pct
			d.state.SpeedBps = speedBps
			d.mu.Unlock()
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return downloaded, nil
			}
			return downloaded, readErr
		}
	}
}

func (d *Downloader) isStale(ctx context.Context, myGen uint64) bool {
	if ctx.Err() != nil {
		return true
	}
	d.mu.Lock()
	stale := d.gen != myGen
	d.mu.Unlock()
	return stale
}

func (d *Downloader) fail(ctx context.Context, myGen uint64, dlPath, errMsg string) {
	_ = os.Remove(dlPath)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.gen != myGen || ctx.Err() != nil {
		return
	}
	d.cancel = nil
	d.dlPath = ""
	d.state.Status = "error"
	d.state.SpeedBps = 0
	d.state.Error = errMsg
}

func cloneDownloadState(s DownloadState) DownloadState {
	out := s
	if s.Provenance != nil {
		p := *s.Provenance
		out.Provenance = &p
	}
	return out
}
