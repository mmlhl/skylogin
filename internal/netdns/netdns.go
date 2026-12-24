// Package netdns 给 HTTP 请求加一层 DNS 兜底。
//
// 为什么需要它
//
// 2026-11-10 有用户反馈：他那台机器上 service.mkey.163.com 直接解析不出来
// （日志里满屏 "lookup service.mkey.163.com: no such host"），但同一个域名在
// 别的网络里正常；更关键的是**加载湾域名还能通**（返回了真实的 code=6008），
// 说明不是断网，而是单个域名的解析出了问题——路由器 DNS、hosts、运营商
// 拦截、安全软件按域名拦，都会长这样。
//
// 这种故障以前会被上层当成"凭证过期"，让玩家白刷一遍凭证，其实凭证是好的。
// 所以这里做两件事：
//
//  1. 系统解析加 4 秒上限。坏掉的 DNS 有时不是立刻 NXDOMAIN，而是一直不答，
//     不设上限会把整个签票流程拖死。
//  2. 系统解析失败时依次问公共 DNS（阿里 / 腾讯 / 百度），任意一个答上来就用。
//  3. 公共 DNS 也问不到时（安全软件的"DNS 保护"、加速器接管全部 53 端口），
//     最后走一次 DoH：443 端口的 HTTPS，带证书校验，按 IP 直连。
//
// 只在解析失败时才会多花时间，正常网络下行为完全不变。
package netdns

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// systemTimeout 系统解析最多等这么久。超时说明本机 DNS 不可用，直接转兜底。
	systemTimeout = 4 * time.Second
	// publicTimeout 单个公共 DNS 的查询上限。
	publicTimeout = 3 * time.Second
	// okTTL / failTTL 解析结果缓存。成功缓存 90 秒兼顾单次启动/多开预检复用与
	// 网络/代理切换后的快速恢复；失败也缓存一小会儿，避免整套兜底反复重跑。
	okTTL   = 90 * time.Second
	failTTL = 30 * time.Second
	// fallbackTTL 某域名发生响应头超时或拨号失败后，临时优先改用公共 DNS/DoH 的时长。
	// 用于绕过系统 DNS 返回的坏 CDN 节点、污染结果或失效 Fake-IP，到期自动恢复系统优先。
	fallbackTTL = 3 * time.Minute
)

// publicDNS 是兜底用的公共 DNS，按顺序试。
var publicDNS = []string{
	"223.5.5.5:53",    // 阿里
	"119.29.29.29:53", // 腾讯
	"180.76.76.76:53", // 百度
}

// dohServer 是一个 DoH 端点：host 用来做 SNI 与证书校验，ip 用来拨号。
//
// 为什么不直接请求 https://dns.alidns.com：本机 DNS 已经坏了，这个名字自己
// 都解析不出来，必须先有 IP 才能握手。证书仍按 host 校验，不是"信任任意证书"。
type dohServer struct {
	host string
	ip   string
}

// dohServers 是最后一道兜底。只在 UDP 53 整体问不通时才会用到。
var dohServers = []dohServer{
	{host: "dns.alidns.com", ip: "223.5.5.5:443"},
	{host: "doh.pub", ip: "1.12.12.12:443"},
}

// systemLookup 是系统解析入口。抽成变量是为了让测试能模拟"本机解析不了"，
// 真机上永远指向 net.DefaultResolver。
var systemLookup = net.DefaultResolver.LookupHost

type cacheEntry struct {
	addrs  []string
	err    error
	expire time.Time
}

var (
	cacheMu       sync.Mutex
	cache         = map[string]cacheEntry{}
	fallbackHosts = map[string]time.Time{}

	// 日志函数由上层注入。用 setter + 读写锁而不是导出变量：
	// 它会在请求 goroutine 里被读，直接赋值属于数据竞争。
	logfMu  sync.RWMutex
	logfVal = func(format string, args ...any) {}
)

// SetLogf 注入日志函数（传 nil 表示不记录）。
func SetLogf(f func(format string, args ...any)) {
	if f == nil {
		return
	}
	logfMu.Lock()
	logfVal = f
	logfMu.Unlock()
}

// logf 内部用：取当前日志函数再调用，避免持锁执行外部代码。
func logf(format string, args ...any) {
	logfMu.RLock()
	f := logfVal
	logfMu.RUnlock()
	f(format, args...)
}

func normalizeHost(host string) string {
	return strings.ToLower(strings.TrimSpace(host))
}

// PreferFallbackHost 将指定域名临时标记为"优先使用公共 DNS/DoH 解析"，
// 并立即清除该域名的旧解析缓存。返回 true 表示该域名刚进入降级窗口
// （可用于决定是否立即做一次自动重试）；若已在窗口内则刷新有效期并返回 false。
func PreferFallbackHost(host string, ttl time.Duration) bool {
	key := normalizeHost(host)
	if key == "" || net.ParseIP(key) != nil {
		return false
	}
	if ttl <= 0 {
		ttl = fallbackTTL
	}
	now := time.Now()
	cacheMu.Lock()
	exp, ok := fallbackHosts[key]
	alreadyActive := ok && now.Before(exp)
	fallbackHosts[key] = now.Add(ttl)
	delete(cache, key)
	cacheMu.Unlock()
	if !alreadyActive {
		logf("DNS 降级：%s 请求超时或拨号失败，接下来 %v 优先改用公共 DNS/DoH 解析", key, ttl)
	}
	return !alreadyActive
}

func shouldPreferFallback(key string) bool {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	exp, ok := fallbackHosts[key]
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		delete(fallbackHosts, key)
		return false
	}
	return true
}

func lookupPublicOrDoH(ctx context.Context, host string) ([]string, string) {
	for _, server := range publicDNS {
		if ctx.Err() != nil {
			return nil, ""
		}
		if got := lookupVia(ctx, server, host); len(got) > 0 {
			return got, "公共 DNS（" + server + "）"
		}
	}
	for _, s := range dohServers {
		if ctx.Err() != nil {
			return nil, ""
		}
		if got := lookupViaDoH(ctx, s, host); len(got) > 0 {
			return got, "DoH（" + s.host + "）"
		}
	}
	return nil, ""
}

func isLocalHostName(key string) bool {
	return key == "localhost" || strings.HasSuffix(key, ".localhost")
}

// isLoopbackHijack 判断系统解析是否把公网域名全部解析成了回环/未指定地址
// （如 127.0.0.1 / ::1 / 0.0.0.0，常见于其它代理型登录器或 hosts 工具残留劫持）。
func isLoopbackHijack(key string, addrs []string) bool {
	if len(addrs) == 0 || isLocalHostName(key) {
		return false
	}
	for _, a := range addrs {
		ip := net.ParseIP(a)
		if ip == nil {
			return false
		}
		if !ip.IsLoopback() && !ip.IsUnspecified() {
			return false
		}
	}
	return true
}

// LookupHost 解析主机名：默认先系统，失败再公共 DNS/DoH；
// 若该域名近期发生过响应头超时或拨号失败（PreferFallbackHost），
// 则反过来优先公共 DNS/DoH，两者都拿不到时再退回系统解析。
func LookupHost(ctx context.Context, host string) ([]string, error) {
	key := normalizeHost(host)
	if key == "" {
		return nil, fmt.Errorf("主机名为空")
	}
	if ip := net.ParseIP(key); ip != nil {
		return []string{key}, nil
	}
	if addrs, err, ok := fromCache(key); ok {
		return addrs, err
	}

	if shouldPreferFallback(key) {
		if got, source := lookupPublicOrDoH(ctx, key); len(got) > 0 {
			logf("DNS 降级：%s 优先使用 %s 解析成功", key, source)
			putCache(key, got, nil, okTTL)
			return got, nil
		}
		sysCtx, cancel := context.WithTimeout(ctx, systemTimeout)
		addrs, sysErr := systemLookup(sysCtx, key)
		cancel()
		if sysErr == nil && len(addrs) > 0 {
			putCache(key, addrs, nil, okTTL)
			return addrs, nil
		}
		if sysErr == nil {
			sysErr = fmt.Errorf("解析 %s 没有得到任何地址", key)
		}
		logf("DNS 解析 %s 失败：降级公共 DNS/DoH 与系统解析均无结果（%v）", key, sysErr)
		putCache(key, nil, sysErr, failTTL)
		return nil, sysErr
	}

	// ① 系统解析，带 4 秒上限
	sysCtx, cancel := context.WithTimeout(ctx, systemTimeout)
	addrs, sysErr := systemLookup(sysCtx, key)
	cancel()
	hijacked := sysErr == nil && isLoopbackHijack(key, addrs)
	if sysErr == nil && len(addrs) > 0 && !hijacked {
		putCache(key, addrs, nil, okTTL)
		return addrs, nil
	}

	// ② 公共 DNS / DoH 兜底
	if got, source := lookupPublicOrDoH(ctx, key); len(got) > 0 {
		if hijacked {
			logf("DNS 兜底：系统将 %s 解析为本地地址 %v（疑似 hosts 劫持/残留），已改用 %s 解析成功", key, addrs, source)
		} else {
			logf("DNS 兜底：系统解析 %s 失败（%v），改用 %s 解析成功", key, sysErr, source)
		}
		putCache(key, got, nil, okTTL)
		return got, nil
	}

	// 仅在公共 DNS/DoH 均无结果时退回原本地解析结果（兼容纯本地测试或特殊环境）
	if hijacked {
		putCache(key, addrs, nil, okTTL)
		return addrs, nil
	}

	if sysErr == nil {
		// 系统解析"成功"但一条记录都没有：这本身也是解析失败，别把 nil 传出去
		sysErr = fmt.Errorf("解析 %s 没有得到任何地址", key)
	}
	// 全挂时把"问了哪些地方"写进日志：用户看到的是 UI 上的一句 no such host，
	// 支持同学需要知道的是"系统 + 三个公共 DNS + DoH 都没答"，这是本地拦截，
	// 不是凭证问题，也不是服务端故障。
	logf("DNS 解析 %s 失败：系统与公共 DNS/DoH 均无结果（%v）；若浏览器能开网页，多半是 hosts、路由器 DNS 或安全软件拦了这个域名", key, sysErr)
	putCache(key, nil, sysErr, failTTL)
	return nil, sysErr
}

// lookupVia 用指定的 DNS 服务器解析一次。
func lookupVia(ctx context.Context, server, host string) []string {
	r := &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: publicTimeout}
			return d.DialContext(ctx, "udp", server)
		},
	}
	cctx, cancel := context.WithTimeout(ctx, publicTimeout)
	defer cancel()
	addrs, err := r.LookupHost(cctx, host)
	if err != nil {
		return nil
	}
	return addrs
}

// lookupViaDoH 用 DoH 解析一次，返回 A 记录（失败返回 nil）。
func lookupViaDoH(ctx context.Context, s dohServer, host string) []string {
	tr := &http.Transport{
		// 兜底路径一次就完，不值得留空闲连接（也可能把进程退出拖慢）。
		DisableKeepAlives: true,
		// 拨的是 IP，URL 里的主机名仍要用来校验证书；显式写 SNI 免得依赖实现细节。
		TLSClientConfig: &tls.Config{ServerName: s.host},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: publicTimeout}
			return d.DialContext(ctx, "tcp", s.ip)
		},
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{Timeout: publicTimeout, Transport: tr}

	u := "https://" + s.host + "/resolve?name=" + url.QueryEscape(host) + "&type=A"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil
	}
	// dns-json：阿里 / 腾讯 / Google 都认这个格式。
	req.Header.Set("Accept", "application/dns-json")
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return nil
	}
	return parseDoHAnswer(body)
}

// parseDoHAnswer 从 dns-json 应答里取 A 记录。
//
// 只接受 Status=0；CNAME(5) / AAAA(28) 一律跳过——这里要的是能直接拨的 v4 地址。
func parseDoHAnswer(body []byte) []string {
	var v struct {
		Status int `json:"Status"`
		Answer []struct {
			Type int    `json:"type"`
			Data string `json:"data"`
		} `json:"Answer"`
	}
	if json.Unmarshal(body, &v) != nil || v.Status != 0 {
		return nil
	}
	var out []string
	for _, a := range v.Answer {
		if a.Type != 1 {
			continue
		}
		if ip := net.ParseIP(a.Data); ip != nil && ip.To4() != nil {
			out = append(out, a.Data)
		}
	}
	return out
}

func fromCache(host string) ([]string, error, bool) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	e, ok := cache[host]
	if !ok || time.Now().After(e.expire) {
		return nil, nil, false
	}
	return e.addrs, e.err, true
}

func putCache(host string, addrs []string, err error, ttl time.Duration) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	cache[host] = cacheEntry{addrs: addrs, err: err, expire: time.Now().Add(ttl)}
}

// InvalidateHost 使指定主机的 DNS 缓存立即失效。
func InvalidateHost(host string) {
	key := normalizeHost(host)
	if key == "" {
		return
	}
	cacheMu.Lock()
	delete(cache, key)
	cacheMu.Unlock()
}

// ResetConnections 关闭全局连接池中的空闲连接并清空 DNS 缓存。
func ResetConnections() {
	sharedMu.RLock()
	t := sharedTransport
	sharedMu.RUnlock()
	if t != nil {
		t.CloseIdleConnections()
	}
	cacheMu.Lock()
	cache = map[string]cacheEntry{}
	cacheMu.Unlock()
}

// RecoverOnError 在发生超时、取消或连接断开等可恢复网络错误时重置连接池与 DNS 缓存，
// 避免后续重试继续命中已失效的空闲连接或脏 IP 缓存。
//
// 若错误属于超时或拨号失败且能识别出目标域名，还会自动将该域名临时切换为
// 优先使用公共 DNS/DoH 解析；返回值表示是否刚完成切换（调用方可据此立即重试一次）。
func RecoverOnError(err error) bool {
	if !isRecoverableNetError(err) {
		return false
	}
	switched := false
	if isFallbackTriggerError(err) {
		if host := extractErrorHost(err); host != "" {
			switched = PreferFallbackHost(host, fallbackTTL)
		}
	}
	ResetConnections()
	return switched
}

func isFallbackTriggerError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return true
	}
	lower := strings.ToLower(err.Error())
	for _, sub := range []string{
		"awaiting headers",
		"awaiting response headers",
		"client.timeout",
		"tls handshake timeout",
	} {
		if strings.Contains(lower, sub) {
			return true
		}
	}
	return false
}

func extractErrorHost(err error) string {
	var uerr *url.Error
	if !errors.As(err, &uerr) || uerr.URL == "" {
		return ""
	}
	u, perr := url.Parse(uerr.URL)
	if perr != nil {
		return ""
	}
	host := normalizeHost(u.Hostname())
	if host == "" || net.ParseIP(host) != nil {
		return ""
	}
	return host
}

func isRecoverableNetError(err error) bool {
	if err == nil {
		return false
	}
	if isFallbackTriggerError(err) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	msg := err.Error()
	lower := strings.ToLower(msg)
	for _, sub := range []string{
		"connection reset",
		"broken pipe",
		"forcibly closed",
	} {
		if strings.Contains(lower, sub) {
			return true
		}
	}
	return strings.Contains(msg, "EOF")
}

// dialContext 是带兜底的拨号：自己解析域名，再按解析结果拨 IP。
//
// 只替换"域名 → IP"这一步，TLS 的 SNI 仍由 http.Transport 按 URL 里的
// 主机名设置，所以证书校验不受影响。
func dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}

	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		// 没有端口（极少见）：交给标准拨号处理
		return d.DialContext(ctx, network, addr)
	}
	if net.ParseIP(host) != nil {
		return d.DialContext(ctx, network, addr)
	}

	key := normalizeHost(host)
	_, _, wasCached := fromCache(key)
	addrs, lerr := LookupHost(ctx, key)
	if lerr != nil {
		return nil, &net.OpError{Op: "dial", Net: network, Err: lerr}
	}
	conn, lastErr := dialAddrs(ctx, d, network, port, addrs)
	if conn != nil {
		return conn, nil
	}

	// 命中了缓存却全部 IP 拨号失败：可能是代理/加速器切换后残留了脏 IP，
	// 在上下文仍有效时主动失效该域名缓存并重新解析再试一轮。
	if wasCached && ctx.Err() == nil {
		InvalidateHost(host)
		if freshAddrs, ferr := LookupHost(ctx, host); ferr == nil && len(freshAddrs) > 0 {
			retryConn, rerr := dialAddrs(ctx, d, network, port, freshAddrs)
			if retryConn != nil {
				return retryConn, nil
			}
			if rerr != nil {
				lastErr = rerr
			}
		}
	}

	if lastErr == nil {
		lastErr = fmt.Errorf("解析 %s 没有得到可用地址", host)
	}
	return nil, lastErr
}

func dialAddrs(ctx context.Context, d *net.Dialer, network, port string, addrs []string) (net.Conn, error) {
	ordered := preferIPv4(addrs)
	var lastErr error
	for _, ip := range ordered {
		if ctx.Err() != nil {
			if lastErr == nil {
				lastErr = ctx.Err()
			}
			break
		}
		conn, derr := d.DialContext(ctx, network, net.JoinHostPort(ip, port))
		if derr == nil {
			return conn, nil
		}
		lastErr = derr
	}
	return nil, lastErr
}

// preferIPv4 将 IPv4 地址排在 IPv6 之前（保持各自原有顺序），
// 避免在代理 Fake-IP 或双栈路由异常网络下优先拨入黑洞 IPv6 导致响应头超时。
func preferIPv4(addrs []string) []string {
	if len(addrs) <= 1 {
		return addrs
	}
	v4 := make([]string, 0, len(addrs))
	other := make([]string, 0, len(addrs))
	for _, a := range addrs {
		if ip := net.ParseIP(a); ip != nil && ip.To4() != nil {
			v4 = append(v4, a)
		} else {
			other = append(other, a)
		}
	}
	if len(v4) == 0 || len(other) == 0 {
		return addrs
	}
	return append(v4, other...)
}

// NewClient 返回一个带 DNS 兜底的 http.Client。
func NewClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: NewTransport()}
}

var (
	sharedOnce      sync.Once
	sharedMu        sync.RWMutex
	sharedTransport *http.Transport
)

// NewTransport 返回带 DNS 兜底的 Transport。
//
// 全局共享一个实例：http.Client 本身很轻，真正值钱的是 Transport 里的
// 连接池。每次新建 Transport 等于每次重开 TCP + TLS，签票这种连续请求
// 会明显变慢（原始代码用 http.DefaultTransport 就是共享的，别退化掉）。
func NewTransport() *http.Transport {
	sharedOnce.Do(func() {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.DialContext = dialContext
		t.IdleConnTimeout = 30 * time.Second
		t.ResponseHeaderTimeout = 12 * time.Second
		t.TLSHandshakeTimeout = 8 * time.Second
		t.ExpectContinueTimeout = 2 * time.Second
		sharedMu.Lock()
		sharedTransport = t
		sharedMu.Unlock()
	})
	sharedMu.RLock()
	t := sharedTransport
	sharedMu.RUnlock()
	return t
}

// Wrap 给一个自己配好的 Transport 接上 DNS 兜底。
//
// 给"必须保留特殊设置"的调用方用：比如九游的扫码网关强制 HTTP/1.1
// （走 h2 时服务端处理表单会 500），不能直接换成 NewTransport() 的默认配置。
// 只替换 DialContext，其它字段原样保留。
func Wrap(t *http.Transport) *http.Transport {
	t.DialContext = dialContext
	return t
}
