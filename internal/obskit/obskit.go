// Package obskit 收敛 balance/quota/health/store 四域的叶子观测件单源:V4 签名原语、
// host/origin 提取、RFC3339 时间戳、非正值缺省兜底、共享取数件。
// 叶子工具件,不承载策略;包依赖方向:balance/quota/health/store → obskit → stdlib。
package obskit

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---- V4 签名原语(volc BSS/AFP 同源对拍结论;历史 SignatureDoesNotMatch 事故修正件) ----

// HMACSHA256 V4 签名原语。
func HMACSHA256(key []byte, msg string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(msg))
	return mac.Sum(nil)
}

// HexSha256 字符串 SHA-256 十六进制摘要。
func HexSha256(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// SigningKey V4 派生密钥链:日期 → region → service → 终止符 "request"。
func SigningKey(secret, date, region, service string) []byte {
	key := HMACSHA256([]byte(secret), date)
	key = HMACSHA256(key, region)
	key = HMACSHA256(key, service)
	return HMACSHA256(key, "request")
}

// HostOf 从端点 URL 取签名用 host(去 scheme 与 path,保留端口)。
func HostOf(base string) string {
	host := strings.TrimPrefix(strings.TrimPrefix(base, "https://"), "http://")
	if i := strings.IndexByte(host, '/'); i >= 0 {
		host = host[:i]
	}
	return host
}

// ---- host/origin 提取(观测端点路径固定,只继承 base_url 协议与主机) ----

// Origin 从 base_url 提取 scheme://host(:port)。
func Origin(baseURL string) string {
	for i := 0; i < len(baseURL); i++ {
		if baseURL[i] == '/' && i > 0 && baseURL[i-1] == '/' { // 跳过 "://" 的第二个斜杠
			rest := baseURL[i+1:]
			if j := IndexSlash(rest); j >= 0 {
				return baseURL[:i+1+j]
			}
			return baseURL
		}
	}
	return baseURL
}

// IndexSlash 首个 '/' 下标,无则 -1。
func IndexSlash(s string) int {
	for i := 0; i < len(s); i++ {
		if s[i] == '/' {
			return i
		}
	}
	return -1
}

// SortKeys url.Values 键字典序(V4 canonical query 要求);键数恒小,插入排序免引 sort。
func SortKeys(v url.Values) []string {
	keys := make([]string, 0, len(v))
	for k := range v {
		keys = append(keys, k)
	}
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

// SortStringKeys map[string]string 键字典序(签名参数序列化共用)。
func SortStringKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ---- 时间戳(观测留痕统一秒级 UTC RFC3339) ----

// RFC3339 秒级 UTC RFC3339。
func RFC3339(t time.Time) string {
	return t.UTC().Truncate(time.Second).Format(time.RFC3339)
}

// ---- 非正值缺省兜底(显式零值不构成合法配置) ----

// DefaultDur 非正取缺省。
func DefaultDur(v, def time.Duration) time.Duration {
	if v <= 0 {
		return def
	}
	return v
}

// DefaultInt 非正取缺省。
func DefaultInt(v, def int) int {
	if v <= 0 {
		return def
	}
	return v
}

// DefaultInt64 非正取缺省。
func DefaultInt64(v, def int64) int64 {
	if v <= 0 {
		return def
	}
	return v
}

// ---- 共享取数件(Bearer/rawAuth 鉴权,金额零 float 纪律经 ForceJSONNumber 统一开启) ----

// RespLimit 响应体读取上限:观测端点响应极小,防御性截断防呆上游。
const RespLimit = 1 << 20

// 归类常量:与 balance/quota 既有 Class 同值域。
const (
	ClassTimeout    = "timeout"
	ClassNetwork    = "network"
	ClassHTTP       = "http"
	ClassParse      = "parse"
	ClassCredential = "credential"
	ClassUpstream   = "upstream"
)

// DefaultHTTP 共享出站客户端;超时由评估循环统一经 ctx 注入,保证可测可关停。
var DefaultHTTP = &http.Client{}

// Error 带归类的观测查询失败;调用方经 errors.As 取 Class 写留痕载荷。
// Class 为字符串以适配 balance(Class 类型)与 quota(string 常量)两套既有口径。
type Error struct {
	Class string
	Msg   string
	err   error
}

func (e *Error) Error() string { return e.Msg }

func (e *Error) Unwrap() error { return e.err }

func ferr(class, kind, format string, args ...any) *Error {
	return &Error{Class: class, Msg: fmt.Sprintf(kind+": "+format, args...)}
}

func ferrWrap(class, kind, msg string, err error) *Error {
	return &Error{Class: class, Msg: kind + ": " + msg + ": " + err.Error(), err: err}
}

// NewError 观测失败信封构造口:balance/quota 各自的解析/业务错误分类共用同一 Error
// 类型,消息由调用方自带 "balance: "/"quota: " 前缀(与 FetchJSON 的 kind 拼接语义一致)。
func NewError(class, format string, args ...any) *Error {
	return &Error{Class: class, Msg: fmt.Sprintf(format, args...)}
}

// NewRequestError 出站请求失败的统一归类口:ctx 截止归 timeout、其余归 network——
// 超时与网络故障在余额/额度源的告警与重试语义中不同类,特判单源在此,FetchJSON 与
// 各签名查询器(自管 HTTP 的云账务路径)共用;错误链保留供 errors.Is 穿透。
func NewRequestError(kind, msg string, err error) *Error {
	if errors.Is(err, context.DeadlineExceeded) {
		return ferrWrap(ClassTimeout, kind, msg, err)
	}
	return ferrWrap(ClassNetwork, kind, msg, err)
}

// FetchJSON GET 观测端点并解码 JSON。authMode:"bearer"(Authorization: Bearer <key>)
// 或 "rawAuth"(裸 Authorization 值,如 GLM);cl nil = 共享 DefaultHTTP。
// 解码恒开 UseNumber:金额整数纪律在出站侧同样生效,数值一律不经 float64。
// kind 用于错误信封前缀(与各包既有 "balance: "/"quota: " 文案对齐),
// 失败恒为 *obskit.Error,Class 语义与两包既有归类一致。
func FetchJSON(ctx context.Context, cl *http.Client, endpoint, key, authMode, kind string, out any) error {
	if cl == nil {
		cl = DefaultHTTP
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return ferr(ClassParse, kind, "构造请求失败: %v", err)
	}
	if authMode == "rawAuth" {
		req.Header.Set("Authorization", key)
	} else {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := cl.Do(req)
	if err != nil {
		return NewRequestError(kind, "请求上游失败", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return ferr(ClassCredential, kind, "上游拒绝凭证 HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ferr(ClassHTTP, kind, "上游 HTTP %d", resp.StatusCode)
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, RespLimit))
	dec.UseNumber()
	if err := dec.Decode(out); err != nil {
		return ferr(ClassParse, kind, "响应解析失败: %v", err)
	}
	return nil
}

// ParseFloat64 解析有限数值字符串,拒绝 NaN/Inf(不向存储写入不可排序浮点值)。
func ParseFloat64(raw string) (float64, bool) {
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	return v, err == nil && !math.IsNaN(v) && !math.IsInf(v, 0)
}
