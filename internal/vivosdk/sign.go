package vivosdk

import (
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// MD5Hex 计算字符串的 32 位小写十六进制 MD5 摘要。
func MD5Hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

// Sign 按 vivo 账号 SDK 算法计算表单请求签名参数 s。
//
// 算法流程：
//  1. 取出 params 中除键 "s" 外所有条目的值，按字典序升序排列；
//  2. 以 ":" 为前导分隔符拼接成 raw；
//  3. 计算 oldmd5 = MD5Hex(signSalt + raw)；
//  4. 将 oldmd5 倒序得到 remd5；
//  5. 截取 remd5[7:14] 与 remd5[14:24] 解析为十六进制整数并相加，截断为 uint32；
//  6. 返回 "2|<val>"。
func Sign(params map[string]string) string {
	vals := make([]string, 0, len(params))
	for k, v := range params {
		if k == "s" {
			continue
		}
		vals = append(vals, v)
	}
	sort.Strings(vals)

	var raw strings.Builder
	for _, v := range vals {
		raw.WriteByte(':')
		raw.WriteString(v)
	}

	oldMD5 := MD5Hex(signSalt + raw.String())
	reMD5 := reverseASCII(oldMD5)

	a, _ := strconv.ParseUint(reMD5[7:14], 16, 64)
	b, _ := strconv.ParseUint(reMD5[14:24], 16, 64)
	val := uint32(a + b)
	return fmt.Sprintf("2|%d", val)
}

// reverseASCII 将 ASCII 字符串按字节倒序。
func reverseASCII(s string) string {
	buf := []byte(s)
	for i, j := 0, len(buf)-1; i < j; i, j = i+1, j-1 {
		buf[i], buf[j] = buf[j], buf[i]
	}
	return string(buf)
}
