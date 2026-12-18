package release

import "strings"

var (
	// TrustedRepo 官方构建来源仓库（owner/repo）。
	// 二次分发 / fork 用户只需将此处改为自己的 GitHub 仓库（配合仓库自带的 GitHub Actions
	// 即可自动生成 Sigstore 构建证明，无需保管任何私钥），或直接留空 "" 关闭官方正版校验提示。
	// 也支持在编译期通过 -ldflags "-X skylogin/internal/release.TrustedRepo=owner/repo" 覆盖。
	TrustedRepo = "mmlhl/skylogin"

	// TrustedWorkflowPath 允许签发官方构建证明的 workflow 文件路径（空字符串表示允许该仓库任意 workflow）。
	TrustedWorkflowPath = ".github/workflows/build.yml"

	// EnableProvenanceCheck 正版构建溯源校验总开关（设为 false 即可一键关闭校验提示）。
	EnableProvenanceCheck = true

	// DownloadBase R2 安装包直链域名根地址。
	DownloadBase = "https://dl-skylogin.mmlhl.party"
)

// ProvenanceEnabled 判断当前构建是否启用了官方正版构建溯源校验。
func ProvenanceEnabled() bool {
	return EnableProvenanceCheck && strings.TrimSpace(TrustedRepo) != ""
}

// TrustedRepoURL 返回官方信任仓库的 GitHub HTTPS 地址；未配置时返回空字符串。
func TrustedRepoURL() string {
	repo := strings.Trim(strings.TrimSpace(TrustedRepo), "/")
	if repo == "" {
		return ""
	}
	return "https://github.com/" + repo
}
