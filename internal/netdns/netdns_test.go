package netdns

// 这里测的是"系统解析失败之后"的那条链：公共 DNS 兜底、DoH 兜底、缓存。
// 真机上系统 DNS 是好的，兜底永远不被触发，所以必须把系统解析换成假的才能测到。

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 假 DNS 只答 A 记录；AAAA 回空（NODATA），Go 的解析器会当成"没有 v6"。
func dnsReply(q []byte, ip net.IP) []byte {
	if len(q) < 12 {
		return nil
	}
	i := 12
	for i < len(q) && q[i] != 0 {
		i += int(q[i]) + 1
	}
	if i+5 > len(q) {
		return nil
	}
	qtype := binary.BigEndian.Uint16(q[i+1:])
	end := i + 5 // QNAME 的 0x00 + QTYPE + QCLASS
	out := make([]byte, end, end+16)
	copy(out, q[:end])
	out[2] = 0x81                           // QR=1, RD=1
	out[3] = 0x80                           // RA=1, RCODE=0
	binary.BigEndian.PutUint16(out[6:], 0)  // ANCOUNT
	binary.BigEndian.PutUint16(out[8:], 0)  // NSCOUNT
	binary.BigEndian.PutUint16(out[10:], 0) // ARCOUNT：请求里的 EDNS OPT 不抄回来
	if qtype == 1 {
		if v4 := ip.To4(); v4 != nil {
			out = append(out, 0xC0, 0x0C, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0x00, 0x3C, 0x00, 0x04)
			out = append(out, v4...)
			binary.BigEndian.PutUint16(out[6:], 1)
		}
	}
	return out
}

func startFakeDNS(t *testing.T, ip net.IP) (string, *atomic.Int32) {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("起假 DNS 失败: %v", err)
	}
	var hits atomic.Int32
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			hits.Add(1)
			if resp := dnsReply(buf[:n], ip); resp != nil {
				_, _ = pc.WriteTo(resp, from)
			}
		}
	}()
	t.Cleanup(func() { _ = pc.Close() })
	return pc.LocalAddr().String(), &hits
}

// isolate 把整条解析链换掉：系统解析用传入的函数，公共 DNS 指向假服务器，
// DoH 关掉（否则测试会真连外网）。
func isolate(t *testing.T, dnsAddr string, sys func(context.Context, string) ([]string, error)) {
	t.Helper()
	oldDNS, oldSys, oldDoH := publicDNS, systemLookup, dohServers
	publicDNS = []string{dnsAddr}
	systemLookup = sys
	dohServers = nil
	clearCache()
	t.Cleanup(func() {
		publicDNS, systemLookup, dohServers = oldDNS, oldSys, oldDoH
		clearCache()
	})
}

func clearCache() {
	cacheMu.Lock()
	cache = map[string]cacheEntry{}
	fallbackHosts = map[string]time.Time{}
	cacheMu.Unlock()
}

func systemFails(_ context.Context, host string) ([]string, error) {
	return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
}

func TestLookupHostFallsBackToPublicDNS(t *testing.T) {
	addr, hits := startFakeDNS(t, net.IPv4(203, 0, 113, 7))
	isolate(t, addr, systemFails)

	addrs, err := LookupHost(context.Background(), "fallback.test")
	if err != nil {
		t.Fatalf("系统解析失败时应当由公共 DNS 兜底: %v", err)
	}
	if len(addrs) != 1 || addrs[0] != "203.0.113.7" {
		t.Fatalf("兜底解析结果不对: %v", addrs)
	}
	if hits.Load() == 0 {
		t.Fatal("没有真的去问公共 DNS")
	}

	// 一次签票流程里同一个域名会被问好几次，每次都重跑 4 秒系统超时会把流程拖死。
	before := hits.Load()
	if _, err := LookupHost(context.Background(), "fallback.test"); err != nil {
		t.Fatalf("第二次解析失败: %v", err)
	}
	if hits.Load() != before {
		t.Fatalf("成功结果没有缓存，又问了一次 DNS（%d → %d）", before, hits.Load())
	}
}

func TestLookupHostPrefersSystem(t *testing.T) {
	addr, hits := startFakeDNS(t, net.IPv4(203, 0, 113, 8))
	isolate(t, addr, func(context.Context, string) ([]string, error) {
		return []string{"192.0.2.1"}, nil
	})

	addrs, err := LookupHost(context.Background(), "system.test")
	if err != nil {
		t.Fatalf("系统解析成功时不该报错: %v", err)
	}
	if len(addrs) != 1 || addrs[0] != "192.0.2.1" {
		t.Fatalf("应当用系统解析结果: %v", addrs)
	}
	if hits.Load() != 0 {
		t.Fatalf("系统解析已经成功，不该再去问公共 DNS（问了 %d 次）", hits.Load())
	}
}

func TestLookupHostAllFailCachesError(t *testing.T) {
	// 127.0.0.1:1 上没有 DNS 服务，一拨就回端口不可达
	isolate(t, "127.0.0.1:1", systemFails)
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()

	if _, err := LookupHost(ctx, "fail.test"); err == nil {
		t.Fatal("系统和公共 DNS 都失败时应当报错")
	}

	// 失败也要缓存：否则同一次启动里每个请求都要重付一遍 4 秒系统超时
	start := time.Now()
	if _, err := LookupHost(ctx, "fail.test"); err == nil {
		t.Fatal("第二次也应当报错")
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("失败结果没有被缓存，第二次耗时 %v", d)
	}
}

func TestParseDoHAnswer(t *testing.T) {
	body := []byte(`{"Status":0,"Answer":[
		{"name":"mgb.example.","type":5,"data":"target.example."},
		{"name":"target.example.","type":1,"data":"203.0.113.9"},
		{"name":"target.example.","type":28,"data":"::1"}]}`)
	got := parseDoHAnswer(body)
	if len(got) != 1 || got[0] != "203.0.113.9" {
		t.Fatalf("只该取 A 记录: %v", got)
	}

	// NXDOMAIN 不能当成功
	if got := parseDoHAnswer([]byte(`{"Status":3}`)); len(got) != 0 {
		t.Fatalf("NXDOMAIN 不该返回地址: %v", got)
	}
	// 坏 JSON 不能 panic
	if got := parseDoHAnswer([]byte(`not json`)); len(got) != 0 {
		t.Fatalf("坏 JSON 不该返回地址: %v", got)
	}
}

func TestNewTransportTimeoutsAndSingleton(t *testing.T) {
	tr1 := NewTransport()
	tr2 := NewTransport()
	if tr1 == nil {
		t.Fatal("NewTransport 不应返回 nil")
	}
	if tr1 != tr2 {
		t.Fatal("NewTransport 应当返回同一个单例 Transport")
	}
	if tr1.IdleConnTimeout <= 0 || tr1.IdleConnTimeout > 30*time.Second {
		t.Fatalf("IdleConnTimeout 不符合预期（应位于 (0, 30s]）: %v", tr1.IdleConnTimeout)
	}
	if tr1.ResponseHeaderTimeout <= 0 {
		t.Fatalf("ResponseHeaderTimeout 应当大于 0: %v", tr1.ResponseHeaderTimeout)
	}
	if tr1.TLSHandshakeTimeout <= 0 {
		t.Fatalf("TLSHandshakeTimeout 应当大于 0: %v", tr1.TLSHandshakeTimeout)
	}
	if tr1.ExpectContinueTimeout <= 0 {
		t.Fatalf("ExpectContinueTimeout 应当大于 0: %v", tr1.ExpectContinueTimeout)
	}
}

func TestInvalidateHostAndResetConnections(t *testing.T) {
	clearCache()
	t.Cleanup(clearCache)

	putCache("a.example", []string{"1.1.1.1"}, nil, okTTL)
	putCache("b.example", []string{"2.2.2.2"}, nil, okTTL)

	InvalidateHost("a.example")
	if _, _, ok := fromCache("a.example"); ok {
		t.Fatal("InvalidateHost 后 a.example 缓存应当被清除")
	}
	if _, _, ok := fromCache("b.example"); !ok {
		t.Fatal("InvalidateHost 不应影响其它域名的缓存")
	}

	_ = NewTransport()
	ResetConnections()
	if _, _, ok := fromCache("b.example"); ok {
		t.Fatal("ResetConnections 后所有缓存应当被清空")
	}

	// 并发安全压测：并发读写缓存、InvalidateHost 与 ResetConnections 不应 panic 或数据损坏
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			host := fmt.Sprintf("host-%d.example", id%4)
			for i := 0; i < 50; i++ {
				putCache(host, []string{"127.0.0.1"}, nil, okTTL)
				_, _, _ = fromCache(host)
				if i%3 == 0 {
					InvalidateHost(host)
				}
				if i%10 == 0 {
					ResetConnections()
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestRecoverOnError(t *testing.T) {
	clearCache()
	t.Cleanup(clearCache)
	_ = NewTransport()

	// 普通业务错误不应清空缓存
	putCache("keep.example", []string{"1.2.3.4"}, nil, okTTL)
	RecoverOnError(nil)
	RecoverOnError(errors.New("普通业务错误：token 已失效"))
	if _, _, ok := fromCache("keep.example"); !ok {
		t.Fatal("普通业务错误不应导致 DNS 缓存被清空")
	}

	// context.DeadlineExceeded 应当清空缓存
	RecoverOnError(fmt.Errorf("请求超时: %w", context.DeadlineExceeded))
	if _, _, ok := fromCache("keep.example"); ok {
		t.Fatal("context.DeadlineExceeded 应当触发 ResetConnections 清空缓存")
	}

	// 连接断开类错误也应当清空缓存
	for _, err := range []error{
		io.EOF,
		errors.New("read tcp 127.0.0.1:12345: connection reset by peer"),
		errors.New("net/http: timeout awaiting response headers"),
	} {
		putCache("conn.example", []string{"1.2.3.4"}, nil, okTTL)
		RecoverOnError(err)
		if _, _, ok := fromCache("conn.example"); ok {
			t.Fatalf("可恢复网络错误 %q 应当清空缓存", err)
		}
	}
}

func TestDialContextInvalidatesStaleCacheAndReResolves(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听本地端口失败: %v", err)
	}
	defer ln.Close()

	// 后台接收测试连接，避免半连接队列干扰
	accepted := make(chan net.Conn, 2)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted <- c
		}
	}()

	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatalf("解析本地监听端口失败: %v", err)
	}

	// 找一个确定对 127.0.0.1:port 不通且能快速返回失败的本地脏 IP
	var staleIP string
	for _, candidate := range []string{"127.0.0.2", "::1"} {
		c, derr := net.DialTimeout("tcp", net.JoinHostPort(candidate, port), 300*time.Millisecond)
		if derr != nil {
			staleIP = candidate
			break
		}
		_ = c.Close()
	}
	if staleIP == "" {
		t.Skip("当前环境未找到可立即拒绝连接的本地测试地址，跳过脏缓存重解析测试")
	}

	var sysCalls atomic.Int32
	isolate(t, "127.0.0.1:1", func(_ context.Context, host string) ([]string, error) {
		sysCalls.Add(1)
		return []string{"127.0.0.1"}, nil
	})

	// 预置一条指向不可达 IP 的脏缓存（用 .localhost 合法指向本地回环测试端）
	putCache("stale.localhost", []string{staleIP}, nil, okTTL)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, err := dialContext(ctx, "tcp", net.JoinHostPort("stale.localhost", port))
	if err != nil {
		t.Fatalf("命中脏缓存后应当自动失效并重新解析成功，但拨号失败: %v", err)
	}
	_ = conn.Close()

	select {
	case srvConn := <-accepted:
		_ = srvConn.Close()
	case <-time.After(time.Second):
		t.Fatal("本地监听端未收到拨号连接")
	}

	if got := sysCalls.Load(); got != 1 {
		t.Fatalf("应当在脏缓存失效后重新解析 1 次，实际解析次数: %d", got)
	}
	addrs, _, ok := fromCache("stale.localhost")
	if !ok || len(addrs) != 1 || addrs[0] != "127.0.0.1" {
		t.Fatalf("重新解析后缓存应当更新为 127.0.0.1，实际为: %v (ok=%v)", addrs, ok)
	}
}

func TestPreferIPv4(t *testing.T) {
	in := []string{"2001:2::4d", "198.18.0.92", "2408:8000::1", "114.114.114.114"}
	got := preferIPv4(in)
	want := []string{"198.18.0.92", "114.114.114.114", "2001:2::4d", "2408:8000::1"}
	if len(got) != len(want) {
		t.Fatalf("长度不符: got=%v want=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("preferIPv4 排序异常: got=%v want=%v", got, want)
		}
	}
}

func TestRecoverOnErrorSwitchesHostToFallbackDNS(t *testing.T) {
	dnsAddr, hits := startFakeDNS(t, net.IPv4(203, 0, 113, 55))
	var sysCalls atomic.Int32
	isolate(t, dnsAddr, func(context.Context, string) ([]string, error) {
		sysCalls.Add(1)
		return []string{"198.18.0.99"}, nil
	})
	_ = NewTransport()

	// 初始状态：系统 DNS 优先
	addrs, err := LookupHost(context.Background(), "service.mkey.163.com")
	if err != nil || len(addrs) != 1 || addrs[0] != "198.18.0.99" {
		t.Fatalf("初始应当使用系统 DNS，实际 addrs=%v err=%v", addrs, err)
	}
	if hits.Load() != 0 {
		t.Fatalf("初始不该查公共 DNS，实际 %d 次", hits.Load())
	}

	// context.Canceled / io.EOF 只清缓存不切 DNS 降级
	if RecoverOnError(&url.Error{Op: "Get", URL: "https://service.mkey.163.com/x", Err: context.Canceled}) {
		t.Fatal("context.Canceled 不应触发单域名 DNS 降级")
	}
	if RecoverOnError(&url.Error{Op: "Get", URL: "https://service.mkey.163.com/x", Err: io.EOF}) {
		t.Fatal("io.EOF 不应触发单域名 DNS 降级")
	}

	// 响应头超时：首次触发应返回 switched=true 并切入公共 DNS 优先
	timeoutErr := &url.Error{
		Op:  "Post",
		URL: "https://service.mkey.163.com/mpay/api/qrcode/confirm_login",
		Err: errors.New("http2: timeout awaiting response headers"),
	}
	if !RecoverOnError(timeoutErr) {
		t.Fatal("首次响应头超时应返回 true（刚切入公共 DNS 降级）")
	}
	if RecoverOnError(timeoutErr) {
		t.Fatal("已在降级窗口内的重复超时应返回 false，避免无限重试")
	}

	// 降级窗口内再次解析：应优先走公共 DNS 而不是继续拿坏系统 IP
	sysBefore := sysCalls.Load()
	addrs, err = LookupHost(context.Background(), "service.mkey.163.com")
	if err != nil || len(addrs) != 1 || addrs[0] != "203.0.113.55" {
		t.Fatalf("降级后应当优先拿到公共 DNS 地址 203.0.113.55，实际 addrs=%v err=%v", addrs, err)
	}
	if sysCalls.Load() != sysBefore {
		t.Fatalf("降级命中公共 DNS 时不应再调系统 DNS（%d -> %d）", sysBefore, sysCalls.Load())
	}

	// 公共 DNS 不可用时，仍应回退系统 DNS（保住企业代理/内网环境）
	oldPublic := publicDNS
	publicDNS = []string{"127.0.0.1:1"}
	InvalidateHost("service.mkey.163.com")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	addrs, err = LookupHost(ctx, "service.mkey.163.com")
	publicDNS = oldPublic
	if err != nil || len(addrs) != 1 || addrs[0] != "198.18.0.99" {
		t.Fatalf("降级后若公共 DNS/DoH 均不可达，应回退系统 DNS，实际 addrs=%v err=%v", addrs, err)
	}

	// 降级过期后恢复系统优先
	cacheMu.Lock()
	fallbackHosts["service.mkey.163.com"] = time.Now().Add(-time.Second)
	delete(cache, "service.mkey.163.com")
	cacheMu.Unlock()
	hitsBefore := hits.Load()
	addrs, err = LookupHost(context.Background(), "service.mkey.163.com")
	if err != nil || len(addrs) != 1 || addrs[0] != "198.18.0.99" {
		t.Fatalf("降级过期后应恢复系统 DNS，实际 addrs=%v err=%v", addrs, err)
	}
	if hits.Load() != hitsBefore {
		t.Fatalf("降级过期后不应再问公共 DNS（%d -> %d）", hitsBefore, hits.Load())
	}
}

func TestLookupHostBypassesLoopbackHostsHijack(t *testing.T) {
	dnsAddr, hits := startFakeDNS(t, net.IPv4(42, 186, 120, 246))
	isolate(t, dnsAddr, func(context.Context, string) ([]string, error) {
		return []string{"127.0.0.1"}, nil
	})

	// 公网域名被 hosts 劫持到 127.0.0.1 时，应直接绕过并走公共 DNS 拿到真实 IP
	addrs, err := LookupHost(context.Background(), "service.mkey.163.com")
	if err != nil {
		t.Fatalf("hosts 劫持到 127.0.0.1 时应当由公共 DNS 绕过: %v", err)
	}
	if len(addrs) != 1 || addrs[0] != "42.186.120.246" {
		t.Fatalf("应当拿到公共 DNS 真实 IP，实际: %v", addrs)
	}
	if hits.Load() == 0 {
		t.Fatal("未触发公共 DNS 查询")
	}

	// localhost 不应触发公共 DNS
	before := hits.Load()
	addrs, err = LookupHost(context.Background(), "localhost")
	if err != nil || len(addrs) != 1 || addrs[0] != "127.0.0.1" {
		t.Fatalf("localhost 应当直接返回 127.0.0.1，实际 addrs=%v err=%v", addrs, err)
	}
	if hits.Load() != before {
		t.Fatal("localhost 不该查公共 DNS")
	}
}
