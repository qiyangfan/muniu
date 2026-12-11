// 火山方舟 AgentPlan 账户级额度查询(官方文档 docs.volcengine.com/docs/ark/get-afp-usage-api):
// POST ark.cn-beijing.volcengineapi.com/?Action=GetAFPUsage&Version=2024-01-01,Access-Key
// HMAC-SHA256 签名(X-Date/X-Content-Sha256 头 + 派生密钥链,与 balance volc-bss 同族机制,
// service=ark / region=cn-beijing / 终止符 request),空 body {}。Result 携带
// AFPFiveHour/AFPDaily/AFPWeekly/AFPMonthly 四滚动窗口 {Quota,Used 字符串,
// SubscribeTime/ResetTime 毫秒 epoch}。个人版专用(企业版 GetSeatAFPUsage 不进首切片);
// 观测落账户哨兵行(store.AccountQuotaMemberID),不回写任何池成员、不参与逐成员调度排序。
// 按模型分摊明细(GetUsageDetails)是用量明细端点非余量端点,本 change 不查询。
package quota

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// volcAFP 端点与签名作用域(官方文档固定值)。
const (
	volcAFPEndpoint   = "https://ark.cn-beijing.volcengineapi.com/"
	volcAFPAction     = "GetAFPUsage"
	volcAFPVersion    = "2024-01-01"
	volcAFPService    = "ark"
	volcAFPRegion     = "cn-beijing"
	volcAFPSignedHdrs = "content-type;host;x-content-sha256;x-date"
)

type volcAFPQuerier struct {
	accessKey string
	secretKey string
	endpoint  string       // 空 = 官方端点;测试注入 stub
	client    *http.Client // 渠道出站代理 client;nil = 共享 quotaHTTP
}

type volcAFPResp struct {
	ResponseMetadata *struct {
		Error *struct {
			Code    string `json:"Code"`
			Message string `json:"Message"`
		} `json:"Error"`
	} `json:"ResponseMetadata"`
	Result struct {
		AFPFiveHour *volcAFPWindow `json:"AFPFiveHour"`
		AFPDaily    *volcAFPWindow `json:"AFPDaily"`
		AFPWeekly   *volcAFPWindow `json:"AFPWeekly"`
		AFPMonthly  *volcAFPWindow `json:"AFPMonthly"`
	} `json:"Result"`
}

type volcAFPWindow struct {
	Quota         string `json:"Quota"` // 官方文档:字符串形态 AFP 总配额
	Used          string `json:"Used"`
	SubscribeTime int64  `json:"SubscribeTime"`
	ResetTime     int64  `json:"ResetTime"` // Unix 毫秒
}

// volcAFPKinds 窗口字段 → 归一种类(展示与排序用,顺序即响应优先级无意义)。
var volcAFPKinds = []struct {
	field string
	kind  string
}{
	{"AFPFiveHour", "5h"},
	{"AFPDaily", "daily"},
	{"AFPWeekly", "weekly"},
	{"AFPMonthly", "monthly"},
}

// Query 账户级查询 AFP 四窗口;key 参数忽略。
func (q *volcAFPQuerier) Query(ctx context.Context, _ string) ([]Window, error) {
	req, err := q.signedRequest(ctx)
	if err != nil {
		return nil, err
	}
	body, err := q.execute(ctx, req)
	if err != nil {
		return nil, err
	}
	return volcAFPWindows(body)
}

// execute 执行签名请求并检查 HTTP/业务错误。
func (q *volcAFPQuerier) execute(ctx context.Context, req *http.Request) (volcAFPResp, error) {
	cl := q.client
	if cl == nil {
		cl = quotaHTTP
	}
	resp, err := cl.Do(req.WithContext(ctx))
	if err != nil {
		return volcAFPResp{}, qerrWrap(ClassNetwork, err, "quota: volc 请求失败")
	}
	defer func() { _ = resp.Body.Close() }()
	if err := volcStatusError(resp.StatusCode); err != nil {
		return volcAFPResp{}, err
	}
	return decodeVolcAFP(resp.Body)
}

// volcStatusError HTTP 状态归一:401/403 为凭证类,其余非 2xx 为 HTTP 类。
func volcStatusError(status int) error {
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return qerr(ClassCredential, "quota: volc 拒绝凭证 HTTP %d", status)
	}
	if status < 200 || status >= 300 {
		return qerr(ClassHTTP, "quota: volc HTTP %d", status)
	}
	return nil
}

// decodeVolcAFP 限量读取并判定官方 API 业务错误信封。
func decodeVolcAFP(r io.Reader) (volcAFPResp, error) {
	var body volcAFPResp
	if err := json.NewDecoder(io.LimitReader(r, respLimit)).Decode(&body); err != nil {
		return volcAFPResp{}, qerr(ClassParse, "quota: volc 响应解析失败: %v", err)
	}
	if md := body.ResponseMetadata; md != nil && md.Error != nil && md.Error.Code != "" {
		return volcAFPResp{}, qerr(ClassUpstream, "quota: volc 错误 %s", md.Error.Code)
	}
	return body, nil
}

// volcAFPWindows 四窗口固定结构转归一档案;字段漂移/缺失窗口跳过,全缺失报解析错误。
func volcAFPWindows(body volcAFPResp) ([]Window, error) {
	byField := map[string]*volcAFPWindow{
		"AFPFiveHour": body.Result.AFPFiveHour,
		"AFPDaily":    body.Result.AFPDaily,
		"AFPWeekly":   body.Result.AFPWeekly,
		"AFPMonthly":  body.Result.AFPMonthly,
	}
	var out []Window
	for _, e := range volcAFPKinds {
		if w, ok := volcAFPWindowOf(e.kind, byField[e.field]); ok {
			out = append(out, w)
		}
	}
	if len(out) == 0 {
		return nil, qerr(ClassParse, "quota: volc 无可解析窗口(待真机 fixture)")
	}
	return out, nil
}

// volcAFPWindowOf 单窗口换算:剩余 = (Quota−Used)/Quota×100;Quota 非正/不可解析跳过。
func volcAFPWindowOf(kind string, w *volcAFPWindow) (Window, bool) {
	if w == nil {
		return Window{}, false
	}
	quota, ok := finiteAFP(w.Quota)
	if !ok || quota <= 0 {
		return Window{}, false
	}
	used, ok := finiteAFP(w.Used)
	if !ok || used < 0 {
		return Window{}, false
	}
	rem := (quota - used) / quota * 100
	if rem < 0 {
		rem = 0
	}
	out := Window{Kind: kind, RemainingPercent: rem}
	if w.ResetTime > 0 {
		out.ResetAt = time.UnixMilli(w.ResetTime).UTC()
	}
	return out, true
}

// finiteAFP 解析有限 AFP 数值字符串,拒绝 NaN/Inf(不向存储写入不可排序浮点值)。
func finiteAFP(raw string) (float64, bool) {
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	return v, err == nil && !math.IsNaN(v) && !math.IsInf(v, 0)
}

// signedRequest 构造 V4 签名 POST(空 JSON body;签名机制与 balance volc-bss 同族)。
func (q *volcAFPQuerier) signedRequest(ctx context.Context) (*http.Request, error) {
	now := time.Now().UTC()
	xDate := now.Format("20060102T150405Z")
	query := url.Values{"Action": {volcAFPAction}, "Version": {volcAFPVersion}}
	payload := "{}"
	payloadHash := hexSha256(payload)
	host := volcHostOf(q.addr())
	canonicalHeaders := "content-type:application/json\n" +
		"host:" + host + "\n" +
		"x-content-sha256:" + payloadHash + "\n" +
		"x-date:" + xDate + "\n"
	canonicalRequest := strings.Join([]string{
		http.MethodPost, "/", canonicalQuery(query), canonicalHeaders, volcAFPSignedHdrs, payloadHash,
	}, "\n")
	scope := xDate[:8] + "/" + volcAFPRegion + "/" + volcAFPService + "/request"
	stringToSign := strings.Join([]string{"HMAC-SHA256", xDate, scope, hexSha256(canonicalRequest)}, "\n")
	signature := hex.EncodeToString(hmacSHA256(volcSigningKey(q.secretKey, xDate[:8]), stringToSign))

	endpoint := q.addr() + "?" + canonicalQuery(query)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader([]byte(payload)))
	if err != nil {
		return nil, qerr(ClassParse, "quota: volc 构造请求失败: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Date", xDate)
	req.Header.Set("X-Content-Sha256", payloadHash)
	req.Header.Set("Authorization", fmt.Sprintf(
		"HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		q.accessKey, scope, volcAFPSignedHdrs, signature))
	return req, nil
}

func (q *volcAFPQuerier) addr() string {
	if q.endpoint != "" {
		return q.endpoint
	}
	return volcAFPEndpoint
}

// volcSigningKey V4 派生密钥链(终止符 request;与 balance volc-bss 同源对拍结论)。
func volcSigningKey(secret, date string) []byte {
	key := hmacSHA256([]byte(secret), date)
	key = hmacSHA256(key, volcAFPRegion)
	key = hmacSHA256(key, volcAFPService)
	return hmacSHA256(key, "request")
}

func hexSha256(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func hmacSHA256(key []byte, msg string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(msg))
	return mac.Sum(nil)
}

// canonicalQuery V4 canonical query:键字典序;本源键值(Action/Version)无空格,
// QueryEscape 与 RFC3986 编码等价。
func canonicalQuery(query url.Values) string {
	keys := make([]string, 0, len(query))
	for k := range query {
		keys = append(keys, k)
	}
	for i := 1; i < len(keys); i++ { // 插入排序:键数恒为 2
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	encoded := make([]string, 0, len(keys))
	for _, k := range keys {
		encoded = append(encoded, url.QueryEscape(k)+"="+url.QueryEscape(query.Get(k)))
	}
	return strings.Join(encoded, "&")
}

// volcHostOf 从端点 URL 取签名用 host(去 scheme 与 path)。
func volcHostOf(base string) string {
	host := strings.TrimPrefix(strings.TrimPrefix(base, "https://"), "http://")
	if i := strings.IndexByte(host, '/'); i >= 0 {
		host = host[:i]
	}
	return host
}
