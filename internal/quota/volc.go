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
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/solvela/muniu/internal/obskit"
)

// volcAFP 端点与签名作用域(官方文档固定值)。
const (
	volcAFPEndpoint = "https://ark.cn-beijing.volcengineapi.com/"
	volcAFPAction   = "GetAFPUsage"
	volcAFPVersion  = "2024-01-01"
	volcAFPService  = "ark"
	volcAFPRegion   = "cn-beijing"
)

type volcAFPQuerier struct {
	accessKey string
	secretKey string
	endpoint  string       // 空 = 官方端点;测试注入 stub
	client    *http.Client // 渠道出站代理 client;nil = 共享 obskit.DefaultHTTP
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
		cl = obskit.DefaultHTTP
	}
	resp, err := cl.Do(req.WithContext(ctx))
	if err != nil {
		// 超时/网络归类单源 obskit.NewRequestError:ctx 截止归 timeout(语义修正:
		// 此前恒归 network),与 balance 取数路径同口径。
		return volcAFPResp{}, obskit.NewRequestError("quota", "volc 请求失败", err)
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
		return obskit.NewError(obskit.ClassCredential, "quota: volc 拒绝凭证 HTTP %d", status)
	}
	if status < 200 || status >= 300 {
		return obskit.NewError(obskit.ClassHTTP, "quota: volc HTTP %d", status)
	}
	return nil
}

// decodeVolcAFP 限量读取并判定官方 API 业务错误信封。
func decodeVolcAFP(r io.Reader) (volcAFPResp, error) {
	var body volcAFPResp
	if err := json.NewDecoder(io.LimitReader(r, obskit.RespLimit)).Decode(&body); err != nil {
		return volcAFPResp{}, obskit.NewError(obskit.ClassParse, "quota: volc 响应解析失败: %v", err)
	}
	if md := body.ResponseMetadata; md != nil && md.Error != nil && md.Error.Code != "" {
		return volcAFPResp{}, obskit.NewError(obskit.ClassUpstream, "quota: volc 错误 %s", md.Error.Code)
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
		return nil, obskit.NewError(obskit.ClassParse, "quota: volc 无可解析窗口(待真机 fixture)")
	}
	return out, nil
}

// volcAFPWindowOf 单窗口换算:剩余 = (Quota−Used)/Quota×100;Quota 非正/不可解析跳过。
func volcAFPWindowOf(kind string, w *volcAFPWindow) (Window, bool) {
	if w == nil {
		return Window{}, false
	}
	quota, ok := obskit.ParseFloat64(w.Quota)
	if !ok || quota <= 0 {
		return Window{}, false
	}
	used, ok := obskit.ParseFloat64(w.Used)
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

// finiteAFP 解析有限 AFP 数值字符串;NaN/Inf 拒绝逻辑单源 obskit.ParseFloat64(直接内联调用,
// 不留同签名包装——包装层无额外语义,属死代码)。

// signedRequest 构造 V4 签名 POST(空 JSON body);签名骨架单源 obskit.VolcSign。
func (q *volcAFPQuerier) signedRequest(ctx context.Context) (*http.Request, error) {
	xDate := time.Now().UTC().Format("20060102T150405Z")
	signed := obskit.VolcSign(obskit.V4SignParams{
		Method: http.MethodPost, Path: "/",
		Query:     url.Values{"Action": {volcAFPAction}, "Version": {volcAFPVersion}},
		Payload:   "{}",
		AccessKey: q.accessKey, SecretKey: q.secretKey, Region: volcAFPRegion, Service: volcAFPService,
		XDate: xDate,
	}, q.addr())

	endpoint := q.addr() + "?" + signed.CanonicalQuery
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader([]byte("{}")))
	if err != nil {
		return nil, obskit.NewError(obskit.ClassParse, "quota: volc 构造请求失败: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Date", signed.XDate)
	req.Header.Set("X-Content-Sha256", signed.PayloadHash)
	req.Header.Set("Authorization", signed.Authorization)
	return req, nil
}

func (q *volcAFPQuerier) addr() string {
	if q.endpoint != "" {
		return q.endpoint
	}
	return volcAFPEndpoint
}

// volcSigningKey 已随签名收敛进 obskit.VolcSign;volcAFPSignedHdrs 同步由骨架内置。

// canonicalQuery 已随签名收敛进 obskit.VolcSign(返回值挂在 V4SignedOutput.CanonicalQuery)。
