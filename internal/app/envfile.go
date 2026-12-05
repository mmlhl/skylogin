package app

import (
	"os"
	"path/filepath"
	"strings"
)

// EnvFileName 调试配置文件名：放在 exe 同目录，每行一条 KEY=VALUE，# 开头是注释。
const EnvFileName = "skylogin.env"

// LoadEnvFileNextToExe 把 exe 同目录下的 skylogin.env 读进环境变量（文件里的值优先于已有的）。
//
// 为什么不只用环境变量：登录器启动时会自我提权重启（win.RequireElevation），提权后的进程
// 拿不到原 shell 的环境变量，命令行里给的 SKYLOGIN_DATA_DIR / SKYLOGIN_HTTP_PORT 全会丢；
// exe 旁边的文件在重启前后都在。仅供调试：正式安装目录不要放这个文件。
// 文件不存在是常态（返回 nil）；读失败只返回错误，由调用方决定要不要提示，不影响启动。
func LoadEnvFileNextToExe() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return loadEnvFile(filepath.Join(filepath.Dir(exe), EnvFileName), os.Setenv)
}

// loadEnvFile 读文件并把每一项写进环境；文件不存在当作空文件。
func loadEnvFile(path string, setEnv func(string, string) error) error {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, kv := range parseEnvFile(string(b)) {
		if err := setEnv(kv[0], kv[1]); err != nil {
			return err
		}
	}
	return nil
}

// parseEnvFile 解析 KEY=VALUE 行：去 BOM 与首尾空白、跳过空行和 # 注释、值两侧成对的引号去掉。
// 键只认字母数字下划线（且不以数字开头）——写坏的行直接跳过，不让一行手误挡住整个登录器。
func parseEnvFile(content string) [][2]string {
	content = strings.TrimPrefix(content, "\uFEFF")
	var out [][2]string
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		rawKey, rawValue, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key := strings.TrimSpace(rawKey)
		if !envKeyOK(key) {
			continue
		}
		out = append(out, [2]string{key, unquote(strings.TrimSpace(rawValue))})
	}
	return out
}

// unquote 值两侧是成对的双引号或单引号时去掉它们（路径里的反斜杠原样保留，不做转义）。
func unquote(v string) string {
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}

// envKeyOK 键名合法性：与常见 shell 的要求一致。
func envKeyOK(key string) bool {
	if key == "" {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c == '_':
		case c >= '0' && c <= '9':
			if i == 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}
