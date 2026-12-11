// Package quota 承载上游套餐/账号额度观测(ADR-0029):多源窗口查询(逐 key Bearer/
// 裸 Authorization/账户级签名)与归一(剩余百分比 0-100 + 重置时刻)。评估循环异步于
// 数据面,查询失败只留痕不冷却(漂移最坏=回到升级前行为);未声明额度源的渠道零行为。
// 与 balance 包同构:Querier 接口 + 构造语义 + 评估循环;包不 import keypool/protocol,
// 观测经装配层回调入池。被动头捕获(anthropic unified-*)不进查询器:捕获点是协议路径
// (proxy 出站),本包只提供解析纯函数。
package quota

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Kind 值域单一事实点(与 config.QuotaKindDecl / keypool.QuotaKindClaudeOAuth 同值;
// 装配层传 config 常量,本处常量供包内判定与测试)。
const (
	KindNone        = "none"
	KindClaudeOAuth = "claude-oauth"
	KindGLMPlan     = "glm-plan"
	KindMiniMaxPlan = "minimax-plan"
	KindMiMoPlan    = "mimo-plan"
	KindOpenCodeGo  = "opencode-go"
	KindVolcArk     = "volc-ark"
)

// 观测来源标签(与 keypool 同值语义;查询器产出恒 active,passive 由捕获路径构造)。
const (
	SourcePassive = "passive"
	SourceActive  = "active"
)

// bearerPlanKinds 逐 key 凭据查询的 kind 集合;volc-ark 为账户级(每渠道单查)。
var bearerPlanKinds = map[string]bool{
	KindGLMPlan: true, KindMiniMaxPlan: true, KindMiMoPlan: true, KindOpenCodeGo: true,
}

// IsBearerKind 报告 kind 是否逐 key 查询源(装配层据此决定逐 key 还是单查)。
func IsBearerKind(kind string) bool { return bearerPlanKinds[kind] }

// Window 归一后的窗口观测:RemainingPercent 为剩余口径 0-100(各源已用口径已换算),
// ResetAt zero = 源未提供重置时刻(仅百分比档案,单维落库)。
type Window struct {
	Kind             string  // 源侧窗口种类(5h/7d/daily/weekly/monthly/rolling 等,归一)
	RemainingPercent float64 // 0-100
	ResetAt          time.Time
}

// Querier 套餐窗口查询器。逐 key 源每把 key 各查一次(key 参数传入凭据);
// 账户级源忽略 key(构造期已持有 AK/SK)。
type Querier interface {
	Query(ctx context.Context, key string) ([]Window, error)
}

// SourceConfig 单渠道构造参数。AccessKey/SecretKey 由装配层启动时经环境变量解析为
// 明文传入,只存活于内存;绝不写日志、落库或进入告警载荷。
type SourceConfig struct {
	BaseURL   string // 渠道 base_url;取 origin 拼各家额度端点
	Endpoint  string // 测试专用端点覆盖(生产为空,使用官方端点)
	AccessKey string // volc-ark AccessKey ID
	SecretKey string // volc-ark Secret Key
}

// ErrUnknownSource kind 不在值域的哨兵错误(装配期 fail-fast,config 校验为第一道防线)。
type ErrUnknownSource struct{ Kind string }

func (e ErrUnknownSource) Error() string {
	return fmt.Sprintf("quota: 未知额度源 kind %q", e.Kind)
}

// For 按 kind 构造查询器;none 返回 nil(零查询行为)。cl 绑定渠道出站 client
// (渠道声明代理时由装配层注入);nil = 共享 quotaHTTP。
func For(kind string, cfg SourceConfig, cl *http.Client) (Querier, error) {
	switch kind {
	case KindNone, KindClaudeOAuth:
		// claude-oauth 为被动头捕获源,无主动查询器(零额外上游请求)
		return nil, nil
	case KindGLMPlan:
		return &glmQuerier{endpoint: origin(cfg.BaseURL) + "/api/monitor/usage/quota/limit", client: cl}, nil
	case KindMiniMaxPlan:
		return &miniMaxQuerier{
			endpoint:         miniMaxEndpoint(cfg.BaseURL),
			fallbackEndpoint: miniMaxLegacyEndpoint(cfg.BaseURL),
			client:           cl,
		}, nil

	case KindMiMoPlan:
		return &mimoQuerier{endpoint: origin(cfg.BaseURL) + "/v1/platform/token_plan", client: cl}, nil
	case KindOpenCodeGo:
		return &openCodeQuerier{endpoint: origin(cfg.BaseURL) + "/inference/go/v1/usage", client: cl}, nil
	case KindVolcArk:
		return &volcAFPQuerier{accessKey: cfg.AccessKey, secretKey: cfg.SecretKey, endpoint: cfg.Endpoint, client: cl}, nil
	default:
		return nil, ErrUnknownSource{Kind: kind}
	}
}

// 查询失败归类:与 balance Class 同纪律(留痕载荷区分度)。
const (
	ClassTimeout    = "timeout"
	ClassNetwork    = "network"
	ClassHTTP       = "http"
	ClassParse      = "parse"
	ClassCredential = "credential"
	ClassUpstream   = "upstream"
)

// QueryError 带归类的查询失败(评估循环据此写留痕日志)。
type QueryError struct {
	Class string
	Msg   string
	err   error
}

func (e *QueryError) Error() string { return e.Msg }

func (e *QueryError) Unwrap() error { return e.err }

func qerr(class, format string, args ...any) *QueryError {
	return &QueryError{Class: class, Msg: fmt.Sprintf(format, args...)}
}

func qerrWrap(class string, err error, msg string) *QueryError {
	return &QueryError{Class: class, Msg: msg + ": " + err.Error(), err: err}
}

// quotaHTTP 共享客户端;超时由评估循环统一经 ctx 注入。
var quotaHTTP = &http.Client{}

// respLimit 响应体读取上限:额度端点响应极小,防御性截断。
const respLimit = 1 << 20

// authHeader 形态逐家实证(GLM 官方插件源码为裸 Authorization 值不带 Bearer 前缀,
// 其余为 Bearer):mode 取 rawAuth/bearer,判定错误归一类。
func fetchJSON(ctx context.Context, cl *http.Client, endpoint, key, authMode string, out any) error {
	if cl == nil {
		cl = quotaHTTP
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return qerr(ClassParse, "quota: 构造请求失败: %v", err)
	}
	if authMode == "rawAuth" {
		req.Header.Set("Authorization", key)
	} else {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := cl.Do(req)
	if err != nil {
		return qerrWrap(ClassNetwork, err, "quota: 请求上游失败")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return qerr(ClassCredential, "quota: 上游拒绝凭证 HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return qerr(ClassHTTP, "quota: 上游 HTTP %d", resp.StatusCode)
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, respLimit))
	if err := dec.Decode(out); err != nil {
		return qerr(ClassParse, "quota: 响应解析失败: %v", err)
	}
	return nil
}

// origin 从 base_url 提取 scheme://host(与 balance.origin 同语义:各家额度端点路径
// 固定,只继承渠道 base_url 的协议与主机)。
func origin(baseURL string) string {
	for i := 0; i < len(baseURL); i++ {
		if baseURL[i] == '/' && i > 0 && baseURL[i-1] == '/' {
			rest := baseURL[i+1:]
			if j := indexSlash(rest); j >= 0 {
				return baseURL[:i+1+j]
			}
			return baseURL
		}
	}
	return baseURL
}

func indexSlash(s string) int {
	for i := 0; i < len(s); i++ {
		if s[i] == '/' {
			return i
		}
	}
	return -1
}

// parsePercent 剩余口径换算:used 为已用百分比(0-100),返回 100−used。
// 带 % 后缀字符串与裸数值两种形态均接受(官方文档实证字段形态不一);
// 越界/不可解析返回 false(零副作用,不臆测)。
func parsePercent(used float64) (float64, bool) {
	if math.IsNaN(used) || math.IsInf(used, 0) || used < 0 || used > 100 {
		return 0, false
	}
	return 100 - used, true
}

// parsePercentString 带 % 后缀字符串形态的剩余换算。
func parsePercentString(s string) (float64, bool) {
	s = strings.TrimSuffix(s, "%")
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0, false
	}
	return parsePercent(v)
}
