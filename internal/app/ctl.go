// 指令接口：外部进程控制运行中的登录器。
//
// 主进程的 HTTP 服务监听随机端口，外部进程发现不了；所以主进程把地址写进
// 数据目录的 ctl.json，子命令 skylogin.exe --ctl <动词> [参数…] 读这个文件、
// 发 HTTP、打印结果、退出。--ctl 不提权、不碰单实例锁（见 cmd/skylogin/main.go
// 的分流位置：在 win.RequireElevation 之前）。
package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ctlFileName 主进程与 --ctl 子进程之间的握手文件名（放在数据目录）。
const ctlFileName = "ctl.json"

// ctlEndpoint ctl.json 的内容：明文即可，里面只有本机回环地址与进程号，没有敏感信息。
type ctlEndpoint struct {
	URL string `json:"url"`
	PID int    `json:"pid"`
}

func ctlFilePath() string { return filepath.Join(dataDir(), ctlFileName) }

// writeCtlFile 把本地 HTTP 服务根地址写进数据目录的 ctl.json。
func writeCtlFile(url string) error {
	b, err := json.Marshal(ctlEndpoint{URL: url, PID: os.Getpid()})
	if err != nil {
		return err
	}
	return os.WriteFile(ctlFilePath(), b, 0o600)
}

// removeCtlFile 退出时删掉握手文件；失败不用管（下次启动会覆盖写）。
func removeCtlFile() {
	_ = os.Remove(ctlFilePath())
}

// readCtlEndpoint 读 ctl.json 并连一次 /api/ctl/ping 校验登录器真的活着：
// 2 秒超时；连不上、或返回的 pid 与文件里不一致 → 报「登录器没在运行」。
// （文件是上次运行留下的、端口已被别的进程占用，都算这个错。）
func readCtlEndpoint() (string, int, error) {
	return readCtlEndpointWithTimeout(2 * time.Second)
}

func readCtlEndpointWithTimeout(timeout time.Duration) (string, int, error) {
	b, err := os.ReadFile(ctlFilePath())
	if err != nil {
		if os.IsNotExist(err) {
			return "", 0, fmt.Errorf("登录器没在运行（%s 不存在）", ctlFileName)
		}
		return "", 0, fmt.Errorf("读取 %s 失败: %w", ctlFileName, err)
	}
	var ep ctlEndpoint
	if err := json.Unmarshal(b, &ep); err != nil || ep.URL == "" {
		return "", 0, fmt.Errorf("%s 内容无效，登录器没在运行", ctlFileName)
	}
	pid, err := probeCtlPing(ep.URL, ep.PID, timeout)
	if err != nil {
		return "", 0, err
	}
	return ep.URL, pid, nil
}

// probeCtlPing 探一次 /api/ctl/ping：校验 ok 与 pid 一致。
func probeCtlPing(url string, wantPID int, timeout time.Duration) (int, error) {
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Get(ctlURL(url, "/api/ctl/ping"))
	if err != nil {
		return 0, fmt.Errorf("登录器没在运行（连不上 %s）", url)
	}
	defer resp.Body.Close()
	var out struct {
		OK      bool   `json:"ok"`
		PID     int    `json:"pid"`
		Version string `json:"version"`
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err := json.Unmarshal(body, &out); err != nil {
		return 0, fmt.Errorf("登录器没在运行（ping 应答不是 JSON）")
	}
	if !out.OK {
		return 0, fmt.Errorf("登录器没在运行（ping 应答 ok=false）")
	}
	if out.PID != wantPID {
		return 0, fmt.Errorf("登录器没在运行（%s 里的进程号对不上：文件记 %d，应答 %d）", ctlFileName, wantPID, out.PID)
	}
	return out.PID, nil
}

// ctlURL 拼请求地址：url 是服务根地址（以 / 结尾），path 以 / 开头。
func ctlURL(url, path string) string {
	return strings.TrimSuffix(url, "/") + path
}

// CtlEndpoint 给外部调用方的入口：读 ctl.json 并校验登录器活着，返回服务根地址。
func CtlEndpoint() (string, error) {
	url, _, err := readCtlEndpoint()
	return url, err
}

// ctlRequest 一条待发的 HTTP 请求：动词 + 参数解析（parseCtl）的产物。
type ctlRequest struct {
	Method string
	Path   string
	Body   any // nil = 不带请求体
	// RawJSON true = 原样打印接口返回的 JSON（groups / docks 的 json 参数）。
	RawJSON bool
	// AllDocks 目标容器写的是 "*"：Body 里的 dockId 是占位，由 RunCtl 先查
	// /api/ctl/docks 拿全部容器 id，再逐个展开下发。
	AllDocks bool
}

// dockCmdRequests 组装一条 /api/ctl/dock-cmd 请求；目标为 "*" 时标记 AllDocks。
func dockCmdRequests(dockID string, cmd map[string]any) []ctlRequest {
	return []ctlRequest{{
		Method:   http.MethodPost,
		Path:     "/api/ctl/dock-cmd",
		Body:     map[string]any{"dockId": dockID, "cmd": cmd},
		AllDocks: dockID == "*",
	}}
}

// parseCtl 把「动词 + 位置参数」解析成 HTTP 请求；参数不对返回错误（打印用法，退出码 2）。
func parseCtl(verb string, args []string) ([]ctlRequest, error) {
	switch verb {
	case "ping":
		if len(args) != 0 {
			return nil, fmt.Errorf("ping 不需要参数")
		}
		return []ctlRequest{{Method: http.MethodGet, Path: "/api/ctl/ping"}}, nil

	case "groups":
		if err := checkJSONArg(args); err != nil {
			return nil, err
		}
		return []ctlRequest{{Method: http.MethodGet, Path: "/api/ctl/groups", RawJSON: len(args) == 1}}, nil

	case "docks":
		if err := checkJSONArg(args); err != nil {
			return nil, err
		}
		return []ctlRequest{{Method: http.MethodGet, Path: "/api/ctl/docks", RawJSON: len(args) == 1}}, nil

	case "launch":
		if len(args) != 1 {
			return nil, fmt.Errorf("launch 需要 1 个参数：组id")
		}
		return []ctlRequest{{
			Method: http.MethodPost,
			Path:   "/api/groups/launch",
			Body:   map[string]any{"id": args[0]},
		}}, nil

	case "dock-rect":
		if len(args) != 5 {
			return nil, fmt.Errorf("dock-rect 需要 5 个参数：<容器id 或 *> <x> <y> <w> <h>")
		}
		x, err := strconv.Atoi(args[1])
		if err != nil {
			return nil, fmt.Errorf("x 不是整数：%q", args[1])
		}
		y, err := strconv.Atoi(args[2])
		if err != nil {
			return nil, fmt.Errorf("y 不是整数：%q", args[2])
		}
		w, err := strconv.Atoi(args[3])
		if err != nil {
			return nil, fmt.Errorf("w 不是整数：%q", args[3])
		}
		h, err := strconv.Atoi(args[4])
		if err != nil {
			return nil, fmt.Errorf("h 不是整数：%q", args[4])
		}
		return dockCmdRequests(args[0], map[string]any{"op": "setRect", "x": x, "y": y, "w": w, "h": h}), nil

	case "preset":
		if len(args) != 2 {
			return nil, fmt.Errorf("preset 需要 2 个参数：<容器id> <auto|top|right|dual|grid>")
		}
		switch args[1] {
		case "auto", "top", "right", "dual", "grid":
		default:
			return nil, fmt.Errorf("预设只认 auto/top/right/dual/grid：%q", args[1])
		}
		// 走容器预设接口（后端清掉记住的排列、属于启动组的同步写回），
		// 不再借道 dock-cmd 让容器页自己处理 op:"preset"。
		return []ctlRequest{{
			Method:   http.MethodPost,
			Path:     "/api/dock/preset",
			Body:     map[string]any{"dockId": args[0], "preset": args[1]},
			AllDocks: args[0] == "*",
		}}, nil

	case "slot":
		if len(args) != 3 {
			return nil, fmt.Errorf("slot 需要 3 个参数：<容器id> <pid> <center|top|right|left|bottom>")
		}
		pid, err := strconv.Atoi(args[1])
		if err != nil || pid <= 0 {
			return nil, fmt.Errorf("pid 不是正整数：%q", args[1])
		}
		switch args[2] {
		case "center", "top", "right", "left", "bottom":
		default:
			return nil, fmt.Errorf("区域只认 center/top/right/left/bottom：%q", args[2])
		}
		return dockCmdRequests(args[0], map[string]any{"op": "moveSlot", "pid": pid, "zone": args[2]}), nil

	case "side":
		if len(args) != 3 {
			return nil, fmt.Errorf("side 需要 3 个参数：<容器id> <top|right|left|bottom> <sizePx>")
		}
		size, err := strconv.Atoi(args[2])
		if err != nil {
			return nil, fmt.Errorf("sizePx 不是整数：%q", args[2])
		}
		switch args[1] {
		case "top", "right", "left", "bottom":
		default:
			return nil, fmt.Errorf("边只认 top/right/left/bottom：%q", args[1])
		}
		return dockCmdRequests(args[0], map[string]any{"op": "resizeSidebar", "side": args[1], "sizePx": size}), nil

	case "weights":
		if len(args) != 3 {
			return nil, fmt.Errorf("weights 需要 3 个参数：<容器id> <side> <w1,w2,…>")
		}
		switch args[1] {
		case "top", "right", "left", "bottom":
		default:
			return nil, fmt.Errorf("边只认 top/right/left/bottom：%q", args[1])
		}
		parts := strings.Split(args[2], ",")
		ws := make([]float64, 0, len(parts))
		for _, p := range parts {
			v, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
			if err != nil {
				return nil, fmt.Errorf("比例不是数字：%q", p)
			}
			ws = append(ws, v)
		}
		return dockCmdRequests(args[0], map[string]any{"op": "setWeights", "side": args[1], "weights": ws}), nil

	case "save", "reset":
		// 走指令通道让容器页自己执行：save = 把当前排列写回启动组（同容器页「保存」），
		// reset = 放弃手动调整，回到启动时 / 上次保存的排列（同「重置」）
		if len(args) != 1 {
			return nil, fmt.Errorf("%s 需要 1 个参数：<容器id 或 *>", verb)
		}
		return dockCmdRequests(args[0], map[string]any{"op": verb}), nil

	case "workspace":
		// 整份排列一起下发：文件内容就是 docks json 里 layoutJson 那种结构（槽位按账号键
		// 对上当前窗口，pid 不必一致），效果同逐个 slot / side / weights，适合备份后还原
		if len(args) != 2 {
			return nil, fmt.Errorf("workspace 需要 2 个参数：<容器id> <排列JSON文件>")
		}
		raw, err := os.ReadFile(args[1])
		if err != nil {
			return nil, fmt.Errorf("读不到排列文件: %w", err)
		}
		var probe struct {
			CenterSlots []json.RawMessage `json:"centerSlots"`
		}
		if err := json.Unmarshal(raw, &probe); err != nil || probe.CenterSlots == nil {
			return nil, fmt.Errorf("排列文件不是合法的排列 JSON（应为带 centerSlots 数组的对象）")
		}
		return dockCmdRequests(args[0], map[string]any{"op": "workspace", "ws": json.RawMessage(raw)}), nil

	case "merge":
		// 把脱离出去的容器合回来（顶栏「合并」菜单被游戏画面挡住时的备用入口）
		if len(args) < 2 || len(args) > 3 {
			return nil, fmt.Errorf("merge 需要 2~3 个参数：<源容器id> <目标容器id> [top|right|left|bottom]")
		}
		side := ""
		if len(args) == 3 {
			switch args[2] {
			case "top", "right", "left", "bottom":
			default:
				return nil, fmt.Errorf("边只认 top/right/left/bottom：%q", args[2])
			}
			side = args[2]
		}
		return []ctlRequest{{
			Method: http.MethodPost,
			Path:   "/api/dock/merge",
			Body:   map[string]any{"sourceDockId": args[0], "targetDockId": args[1], "targetSide": side},
		}}, nil

	case "close":
		if len(args) < 1 || len(args) > 2 {
			return nil, fmt.Errorf("close 需要 1~2 个参数：<容器id 或 *> [stop=0|1]")
		}
		stopGames := true // 默认连游戏一起停
		if len(args) == 2 {
			switch args[1] {
			case "stop=0":
				stopGames = false
			case "stop=1":
			default:
				return nil, fmt.Errorf("第二个参数只认 stop=0 或 stop=1：%q", args[1])
			}
		}
		return []ctlRequest{{
			Method:   http.MethodPost,
			Path:     "/api/dock/close-container",
			Body:     map[string]any{"dockId": args[0], "stopGames": stopGames},
			AllDocks: args[0] == "*",
		}}, nil

	case "stop":
		if len(args) != 0 {
			return nil, fmt.Errorf("stop 不需要参数")
		}
		return []ctlRequest{{Method: http.MethodPost, Path: "/api/ctl/stop"}}, nil
	}
	return nil, fmt.Errorf("未知指令 %q", verb)
}

// checkJSONArg 校验 groups / docks 的可选参数：最多带一个 "json"。
func checkJSONArg(args []string) error {
	if len(args) > 1 || (len(args) == 1 && args[0] != "json") {
		return fmt.Errorf("最多带一个可选参数 json")
	}
	return nil
}

// ctlUsage --ctl 的用法说明（参数不对时打印，退出码 2）。
func ctlUsage() string {
	return `用法: skylogin.exe --ctl <动词> [参数…]
动词:
  ping                                      打印登录器地址、进程号、版本
  groups [json]                             列出全部启动组（json = 原样打印接口 JSON）
  launch <组id>                             按启动组拉起客户端
  docks [json]                              列出容器与槽位实测状态（窗口不在自己格子里时标「偏移Npx」）
  dock-rect <容器id 或 *> <x> <y> <w> <h>    改容器窗口矩形（物理像素）
  preset <容器id> <auto|top|right|dual|grid>  切换容器预设
  slot <容器id> <pid> <center|top|right|left|bottom>  把窗口挪到指定区域
  side <容器id> <top|right|left|bottom> <sizePx>      改侧边栏宽度（CSS 像素）
  weights <容器id> <side> <w1,w2,…>          改侧边栏槽位比例
  save <容器id 或 *>                        把当前排列写回启动组（同容器页「保存」）
  reset <容器id 或 *>                       放弃手动调整，回到启动时 / 上次保存的排列
  workspace <容器id> <json文件>             整份排列一起下发（同 docks json 的 layoutJson 格式）
  merge <源容器id> <目标容器id> [top|right|left|bottom]  把脱离出去的容器合回来
  close <容器id 或 *> [stop=0|1]             关容器（默认连游戏一起停）
  stop                                       停掉全部客户端`
}

// RunCtl --ctl 子命令入口：读 ctl.json、发请求、打印结果。返回进程退出码：
// 成功 0；运行错误（登录器没在运行 / HTTP 失败）1；参数不对（打印用法）2。
func RunCtl(verb string, args []string) int {
	reqs, err := parseCtl(verb, args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n%s\n", err, ctlUsage())
		return 2
	}
	url, _, err := readCtlEndpoint()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	client := &http.Client{Timeout: 15 * time.Second}
	if verb == "launch" {
		// 启动要等预检和镜像，放宽到 2 分钟
		client.Timeout = 120 * time.Second
	}
	for _, req := range reqs {
		if req.AllDocks {
			ids, err := fetchCtlDockIDs(client, url)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			if len(ids) == 0 {
				fmt.Println("没有正在运行的容器")
				continue
			}
			for _, id := range ids {
				if err := runOneCtlRequest(client, url, id, expandCtlRequest(req, id)); err != nil {
					fmt.Fprintln(os.Stderr, err)
					return 1
				}
			}
			continue
		}
		if err := runOneCtlRequest(client, url, "", req); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	return 0
}

// expandCtlRequest 把 "*" 占位的请求展开成针对具体容器的一条。
func expandCtlRequest(req ctlRequest, dockID string) ctlRequest {
	out := req
	out.AllDocks = false
	if m, ok := req.Body.(map[string]any); ok {
		cp := make(map[string]any, len(m)+1)
		for k, v := range m {
			cp[k] = v
		}
		cp["dockId"] = dockID
		out.Body = cp
	}
	return out
}

// fetchCtlDockIDs 查 /api/ctl/docks 拿全部容器 id（"*" 展开用）。
func fetchCtlDockIDs(client *http.Client, url string) ([]string, error) {
	resp, err := client.Get(ctlURL(url, "/api/ctl/docks"))
	if err != nil {
		return nil, fmt.Errorf("请求失败: %w", err)
	}
	defer resp.Body.Close()
	var out struct {
		OK    bool `json:"ok"`
		Docks []struct {
			ID string `json:"id"`
		} `json:"docks"`
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err := json.Unmarshal(body, &out); err != nil || !out.OK {
		return nil, fmt.Errorf("取容器清单失败")
	}
	ids := make([]string, 0, len(out.Docks))
	for _, d := range out.Docks {
		ids = append(ids, d.ID)
	}
	return ids, nil
}

// runOneCtlRequest 发一条请求并打印结果；target 非空时打印行带容器前缀。
func runOneCtlRequest(client *http.Client, url, target string, req ctlRequest) error {
	var body io.Reader
	if req.Body != nil {
		b, err := json.Marshal(req.Body)
		if err != nil {
			return fmt.Errorf("请求体序列化失败: %w", err)
		}
		body = bytes.NewReader(b)
	}
	httpReq, err := http.NewRequest(req.Method, ctlURL(url, req.Path), body)
	if err != nil {
		return fmt.Errorf("构造请求失败: %w", err)
	}
	if req.Body != nil {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("请求失败: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	// json 模式：groups / docks 原样打印接口返回的 JSON
	if req.RawJSON {
		fmt.Println(string(raw))
		return nil
	}

	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return fmt.Errorf("应答不是 JSON")
	}
	if ok, _ := out["ok"].(bool); !ok {
		msg, _ := out["message"].(string)
		if msg == "" {
			msg = "指令执行失败"
		}
		return fmt.Errorf("%s", maskDisplay(msg))
	}
	line := printCtlResult(req.Path, url, out)
	if target != "" {
		line = target + " " + line
	}
	fmt.Println(line)
	return nil
}

// printCtlResult 把应答转成人话（输出一律中文）。
func printCtlResult(path, url string, out map[string]any) string {
	switch path {
	case "/api/ctl/ping":
		pid, _ := out["pid"].(float64)
		version, _ := out["version"].(string)
		return fmt.Sprintf("%s pid=%d 版本=%s", url, int64(pid), version)
	case "/api/ctl/groups":
		groups, _ := out["groups"].([]any)
		return formatCtlGroups(groups)
	case "/api/ctl/docks":
		docks, _ := out["docks"].([]any)
		return formatCtlDocks(docks)
	case "/api/groups/launch":
		msg, _ := out["message"].(string)
		if msg == "" {
			msg = "启动指令已受理"
		}
		return maskDisplay(msg)
	}
	if msg, _ := out["message"].(string); msg != "" {
		return maskDisplay(msg)
	}
	return "完成"
}

// formatCtlGroups 启动组清单：每套组一行 `id 名称 窗口形态 容器形态 预设 自动进入总开关`，
// 缩进列成员，再列容器。
func formatCtlGroups(groups []any) string {
	if len(groups) == 0 {
		return "没有启动组"
	}
	var b strings.Builder
	for i, gi := range groups {
		g, _ := gi.(map[string]any)
		if g == nil {
			continue
		}
		if i > 0 {
			b.WriteString("\n")
		}
		id, _ := g["id"].(string)
		name, _ := g["name"].(string)
		windowMode, _ := g["windowMode"].(string)
		containerMode, _ := g["containerMode"].(string)
		preset, _ := g["preset"].(string)
		autoEnter := anyBool(g["autoEnter"])
		fmt.Fprintf(&b, "%s %s %s %s %s %s", id, maskDisplay(name), orDash(windowMode), orDash(containerMode), orDash(preset), onOff(autoEnter))
		slots, _ := g["slots"].([]any)
		for j, si := range slots {
			s, _ := si.(map[string]any)
			if s == nil {
				continue
			}
			key, _ := s["accountKey"].(string)
			sname, _ := s["name"].(string)
			fmt.Fprintf(&b, "\n  #%d %s %s", j+1, maskKey(key), maskDisplay(sname))
			if anyBool(s["missing"]) {
				b.WriteString(" 已删除")
			} else if anyBool(s["disabled"]) {
				b.WriteString(" 禁用")
			} else {
				b.WriteString(" 启用")
			}
			if ae, ok := s["autoEnter"].(bool); ok {
				fmt.Fprintf(&b, " %s", onOff(ae))
			} else {
				b.WriteString(" 跟随")
			}
		}
		docks, _ := g["docks"].([]any)
		for _, di := range docks {
			d, _ := di.(map[string]any)
			if d == nil {
				continue
			}
			did, _ := d["id"].(string)
			dname, _ := d["name"].(string)
			dpreset, _ := d["preset"].(string)
			x, y, w, h := anyInt(d["x"]), anyInt(d["y"]), anyInt(d["w"]), anyInt(d["h"])
			keys, _ := d["accountKeys"].([]any)
			fmt.Fprintf(&b, "\n  容器 %s %s %s %d,%d %dx%d %d", did, maskDisplay(dname), orDash(dpreset), x, y, w, h, len(keys))
		}
	}
	return b.String()
}

// formatCtlDocks 容器清单：每个容器一行 `id 名称 组 预设 实测窗口矩形`，缩进列槽位。
func formatCtlDocks(docks []any) string {
	if len(docks) == 0 {
		return "没有正在运行的容器"
	}
	var b strings.Builder
	for i, di := range docks {
		d, _ := di.(map[string]any)
		if d == nil {
			continue
		}
		if i > 0 {
			b.WriteString("\n")
		}
		id, _ := d["id"].(string)
		name, _ := d["name"].(string)
		groupID, _ := d["groupId"].(string)
		preset, _ := d["preset"].(string)
		fmt.Fprintf(&b, "%s %s %s %s 实测 %s", id, maskDisplay(name), orDash(groupID), orDash(preset), ctlRectText(d["winRect"]))
		slots, _ := d["slots"].([]any)
		for j, si := range slots {
			s, _ := si.(map[string]any)
			if s == nil {
				continue
			}
			pid := anyInt(s["pid"])
			zone, _ := s["zone"].(string)
			label, _ := s["label"].(string)
			fmt.Fprintf(&b, "\n  #%d %d %s", j+1, pid, orDash(zone))
			if anyBool(s["isPrimary"]) {
				b.WriteString(" 主位")
			}
			fmt.Fprintf(&b, " %s", ctlRectText(s["rect"]))
			// 页面报了期望位置、实测却对不上（超过 4px）：窗口没待在自己的格子里
			if drift := anyInt(s["drift"]); drift > 4 {
				fmt.Fprintf(&b, " 偏移%dpx", drift)
			}
			fmt.Fprintf(&b, " %s", maskDisplay(label))
		}
	}
	return b.String()
}

// ctlRectText 矩形（JSON 里的 {x,y,w,h}）转人话；拿不到给"无实测"。
func ctlRectText(v any) string {
	m, _ := v.(map[string]any)
	if m == nil {
		return "无实测"
	}
	x, y, w, h := anyInt(m["x"]), anyInt(m["y"]), anyInt(m["w"]), anyInt(m["h"])
	return fmt.Sprintf("%d,%d %dx%d", x, y, w, h)
}

// anyInt 数字转 int：JSON 解码后是 float64，进程内直接塞进 map 的 int 也认。
func anyInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	}
	return 0
}

// anyBool JSON 布尔转 bool（缺省 false）。
func anyBool(v any) bool {
	b, _ := v.(bool)
	return b
}

// onOff 布尔值转 开 / 关。
func onOff(b bool) string {
	if b {
		return "开"
	}
	return "关"
}

// orDash 空串给占位符。
func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// maskKey 账号键打码：长度 ≤ 4 露首字符，否则露头尾各 2 字符。
func maskKey(key string) string {
	r := []rune(key)
	if len(r) == 0 {
		return "***"
	}
	if len(r) <= 4 {
		return string(r[:1]) + "***"
	}
	return string(r[:2]) + "***" + string(r[len(r)-2:])
}

var (
	// ctlEmailRe / ctlPhoneRe 名字里可能夹带的邮箱、手机号（账号常直接拿邮箱当名字）
	ctlEmailRe = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	ctlPhoneRe = regexp.MustCompile(`(1[3-9][0-9])[0-9]{4}([0-9]{4})`)
)

// maskDisplay 给人看的名字打码：里面的邮箱只留前两位、手机号遮中间四位。
// --ctl 的输出常被整段贴进日志 / 聊天，账号名不该原样带出去。
func maskDisplay(s string) string {
	s = ctlEmailRe.ReplaceAllStringFunc(s, func(m string) string {
		at := strings.IndexByte(m, '@')
		local := []rune(m[:at])
		if len(local) <= 2 {
			return "**" + m[at:]
		}
		return string(local[:2]) + "***" + m[at:]
	})
	return ctlPhoneRe.ReplaceAllString(s, "$1****$2")
}
