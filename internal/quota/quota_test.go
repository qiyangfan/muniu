// quota 查询器 conformance 测试:fixture 钉形态(镜像断言须 stdlib 独立预言,见
// 测试敏感性纪律——本文件断言值全部为人工从 fixture 与官方文档换算的预期,非实现回显)、
// 认证形态逐家一致、解析失败零副作用。
package quota

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/solvela/muniu/internal/keypool"
	"github.com/solvela/muniu/internal/obskit"
	"github.com/solvela/muniu/internal/store"
)

// fixture 读 conformance 响应样本;缺失即 Fatal(fixture 是形态契约资产)。
func fixture(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile("../../conformance/quota/" + path)
	if err != nil {
		t.Fatalf("读 fixture %s: %v", path, err)
	}
	return string(b)
}

// stubQuota 假额度上游:固定响应体,捕获请求头供认证形态断言(与 balance stubScript 同构)。
type stubQuota struct {
	last http.Header
	body string
}

func newStubQuota(t *testing.T, body string) (*stubQuota, string) {
	t.Helper()
	s := &stubQuota{body: body}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.last = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(s.body))
	}))
	t.Cleanup(srv.Close)
	return s, srv.URL
}

func TestGLMQuerier_fixture解析与裸Authorization(t *testing.T) {
	s, url := newStubQuota(t, fixture(t, "glm-plan/quota_limit.json"))
	q, err := For(KindGLMPlan, SourceConfig{BaseURL: url}, nil)
	if err != nil {
		t.Fatalf("构造 glm querier: %v", err)
	}
	ws, err := q.Query(context.Background(), "glm-key-1")
	if err != nil {
		t.Fatalf("查询: %v", err)
	}
	// 独立预言:真机 TOKENS_LIMIT unit=3/6 分别为 5h/weekly;已用 1%/3% → 剩余 99/97;
	// TIME_LIMIT 已用 13% → mcp-monthly 剩余 87。重置毫秒值转 UTC。
	if len(ws) != 3 {
		t.Fatalf("应解析出 5h/weekly/mcp-monthly 三窗口: %+v", ws)
	}
	if ws[0].Kind != "5h" || ws[0].RemainingPercent != 99 {
		t.Fatalf("unit=3 应映射 5h 且剩余 99: %+v", ws[0])
	}
	if want := time.UnixMilli(1796984301826).UTC(); !ws[0].ResetAt.Equal(want) {
		t.Fatalf("5h 重置毫秒值换算不符: got %v want %v", ws[0].ResetAt, want)
	}
	if ws[1].Kind != "weekly" || ws[1].RemainingPercent != 97 {
		t.Fatalf("unit=6 应映射 weekly 且剩余 97: %+v", ws[1])
	}
	if want := time.UnixMilli(1797544582983).UTC(); !ws[1].ResetAt.Equal(want) {
		t.Fatalf("weekly 重置毫秒值换算不符: got %v want %v", ws[1].ResetAt, want)
	}
	if ws[2].Kind != "mcp-monthly" || ws[2].RemainingPercent != 87 {
		t.Fatalf("mcp-monthly 窗口换算不符: %+v", ws[2])
	}
	if want := time.UnixMilli(1798332304983).UTC(); !ws[2].ResetAt.Equal(want) {
		t.Fatalf("MCP 重置毫秒值换算不符: got %v want %v", ws[2].ResetAt, want)
	}

	// 认证形态:裸 Authorization 值,不带 Bearer 前缀(官方插件源码实证)
	if got := s.last.Get("Authorization"); got != "glm-key-1" {
		t.Fatalf("GLM 认证应为裸凭据值: %q", got)
	}
}

func TestGLMQuerier_未知显式unit不猜窗口(t *testing.T) {
	_, url := newStubQuota(t, `{"data":{"limits":[{"type":"TOKENS_LIMIT","unit":9,"percentage":1}]}}`)
	q, _ := For(KindGLMPlan, SourceConfig{BaseURL: url}, nil)
	if ws, err := q.Query(context.Background(), "k"); err == nil || ws != nil {
		t.Fatalf("未知显式 unit 应跳过并按无有效窗口报错: %v %+v", err, ws)
	}
}

func TestGLMQuerier_解析失败零副作用(t *testing.T) {
	_, url := newStubQuota(t, `{"data":{"limits":[{"type":"TOKENS_LIMIT","percentage":"oops"}]}}`)
	q, _ := For(KindGLMPlan, SourceConfig{BaseURL: url}, nil)
	ws, err := q.Query(context.Background(), "k")
	if err == nil || ws != nil {
		t.Fatalf("不可解析百分比应报错且零窗口: %v %+v", err, ws)
	}
}

func TestMiniMaxQuerier_额度端点按官方区域域名(t *testing.T) {
	for _, tc := range []struct {
		baseURL      string
		wantPrimary  string
		wantFallback string
	}{
		{"https://api.minimaxi.com/v1", "https://api.minimaxi.com/v1/token_plan/remains", "https://api.minimax.cn/backend/account/token_plan/remains_percent"},
		{"https://api.minimax.cn/v1", "https://api.minimax.cn/v1/token_plan/remains", "https://api.minimax.cn/backend/account/token_plan/remains_percent"},
		{"https://api.minimax.io/v1", "https://api.minimax.io/v1/token_plan/remains", "https://api.minimax.io/backend/account/token_plan/remains_percent"},
	} {
		q, err := For(KindMiniMaxPlan, SourceConfig{BaseURL: tc.baseURL}, nil)
		if err != nil {
			t.Fatal(err)
		}
		got := q.(*miniMaxQuerier)
		if got.endpoint != tc.wantPrimary || got.fallbackEndpoint != tc.wantFallback {
			t.Errorf("base_url=%s: endpoints=(%s, %s), want (%s, %s)",
				tc.baseURL, got.endpoint, got.fallbackEndpoint, tc.wantPrimary, tc.wantFallback)
		}
	}
}

func TestMiniMaxQuerier_fixture解析(t *testing.T) {
	s, url := newStubQuota(t, fixture(t, "minimax-plan/remains_percent.json"))
	q, _ := For(KindMiniMaxPlan, SourceConfig{BaseURL: url}, nil)
	ws, err := q.Query(context.Background(), "mm-key")
	if err != nil {
		t.Fatalf("查询: %v", err)
	}
	// 独立预言:5h 已用 8% → 剩余 92,end_time=1796731215319ms;weekly 19% → 81
	if len(ws) != 2 {
		t.Fatalf("应解析出 5h/weekly 两窗口: %+v", ws)
	}
	if ws[0].Kind != "5h" || ws[0].RemainingPercent != 92 {
		t.Fatalf("5h 换算不符: %+v", ws[0])
	}
	if want := time.UnixMilli(1796731215319).UTC(); !ws[0].ResetAt.Equal(want) {
		t.Fatalf("5h 重置时刻不符: got %v want %v", ws[0].ResetAt, want)
	}
	if ws[1].Kind != "weekly" || ws[1].RemainingPercent != 81 {
		t.Fatalf("weekly 换算不符: %+v", ws[1])
	}
	// 认证形态:Bearer
	if got := s.last.Get("Authorization"); got != "Bearer mm-key" {
		t.Fatalf("MiniMax 认证应为 Bearer: %q", got)
	}
}

func TestMiniMaxQuerier_tokenPlanFixture解析剩余额度(t *testing.T) {
	s, url := newStubQuota(t, fixture(t, "minimax-plan/token_plan_remains.json"))
	q, _ := For(KindMiniMaxPlan, SourceConfig{BaseURL: url}, nil)
	ws, err := q.Query(context.Background(), "mm-token-plan-key")
	if err != nil {
		t.Fatalf("查询 Token Plan: %v", err)
	}
	if len(ws) != 2 || ws[0].Kind != "5h" || ws[0].RemainingPercent != 92 ||
		ws[1].Kind != "weekly" || ws[1].RemainingPercent != 81 {
		t.Fatalf("Token Plan numeric remaining 百分比换算不符: %+v", ws)
	}
	if want := time.UnixMilli(1796731215319).UTC(); !ws[0].ResetAt.Equal(want) {
		t.Fatalf("5h end_time 换算不符: got %v want %v", ws[0].ResetAt, want)
	}
	if got := s.last.Get("Authorization"); got != "Bearer mm-token-plan-key" {
		t.Fatalf("Token Plan 认证应为 Bearer: %q", got)
	}
}

func TestMiniMaxQuerier_空TokenPlan响应回退文档端点(t *testing.T) {
	legacy := fixture(t, "minimax-plan/remains_percent.json")
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/token_plan/remains" {
			_, _ = w.Write([]byte(`{"model_remains":[],"base_resp":{"status_code":0}}`))
			return
		}
		_, _ = w.Write([]byte(legacy))
	}))
	t.Cleanup(srv.Close)
	q, _ := For(KindMiniMaxPlan, SourceConfig{BaseURL: srv.URL}, nil)
	ws, err := q.Query(context.Background(), "mm-key")
	if err != nil || len(ws) != 2 {
		t.Fatalf("当前端点空响应应回退到兼容端点: windows=%+v err=%v", ws, err)
	}
	want := []string{"/v1/token_plan/remains", "/backend/account/token_plan/remains_percent"}
	if strings.Join(paths, ",") != strings.Join(want, ",") {
		t.Fatalf("额度端点调用顺序不符: got %v want %v", paths, want)
	}
}

func TestMiniMaxQuerier_仅general且status语义明确(t *testing.T) {
	body := `{"model_remains":[
		{"model_name":"general","current_interval_remaining_percent":0,"current_interval_status":2,"end_time":1796731215319,"current_weekly_remaining_percent":25,"current_weekly_status":3},
		{"model_name":"video","current_interval_remaining_percent":0,"current_interval_status":1,"current_weekly_remaining_percent":0,"current_weekly_status":1}
	],"base_resp":{"status_code":0}}`
	_, url := newStubQuota(t, body)
	q, _ := For(KindMiniMaxPlan, SourceConfig{BaseURL: url}, nil)
	ws, err := q.Query(context.Background(), "mm-key")
	if err != nil {
		t.Fatalf("有效耗尽窗口应被保留: %v", err)
	}
	if len(ws) != 1 || ws[0].Kind != "5h" || ws[0].RemainingPercent != 0 {
		t.Fatalf("应只保留 general 的 status=2 5h 窗口,status=3 与 video 不入档: %+v", ws)
	}

	for _, row := range []string{
		`{"model_name":"general","current_interval_remaining_percent":90,"current_interval_status":9}`,
		`{"model_name":"general","current_interval_remaining_percent":90}`,
	} {
		_, url = newStubQuota(t, `{"model_remains":[`+row+`],"base_resp":{"status_code":0}}`)
		q, _ = For(KindMiniMaxPlan, SourceConfig{BaseURL: url}, nil)
		if ws, err := q.Query(context.Background(), "mm-key"); err == nil || ws != nil {
			t.Fatalf("未知或缺失 status 不应产生额度窗口: row=%s windows=%+v err=%v", row, ws, err)
		}
	}
}

func TestMiniMaxQuerier_缺少业务状态但有效窗口可解析(t *testing.T) {
	_, url := newStubQuota(t, `{"model_remains":[{"model_name":"general","current_interval_used_percent":"0%","current_interval_status":1}]}`)
	q, _ := For(KindMiniMaxPlan, SourceConfig{BaseURL: url}, nil)
	ws, err := q.Query(context.Background(), "mm-key")
	if err != nil || len(ws) != 1 || ws[0].RemainingPercent != 100 {
		t.Fatalf("schema未公开的Token Plan响应缺失 base_resp 时仍应按有效窗口解析: %v %+v", err, ws)
	}
}

func TestMiniMaxQuerier_业务错误零窗口(t *testing.T) {
	_, url := newStubQuota(t, `{"model_remains":[],"base_resp":{"status_code":1016,"status_msg":"invalid key"}}`)
	q, _ := For(KindMiniMaxPlan, SourceConfig{BaseURL: url}, nil)
	ws, err := q.Query(context.Background(), "k")
	if err == nil || ws != nil || !strings.Contains(err.Error(), "1016") {
		t.Fatalf("业务错误应归类留痕: %v %+v", err, ws)
	}
}

func TestMiMoQuerier_fixture解析(t *testing.T) {
	_, url := newStubQuota(t, fixture(t, "mimo-plan/token_plan.json"))
	q, _ := For(KindMiMoPlan, SourceConfig{BaseURL: url}, nil)
	ws, err := q.Query(context.Background(), "mimo-key")
	if err != nil {
		t.Fatalf("查询: %v", err)
	}
	// 独立预言:剩余 30M/100M → 30%;官方 period.end_at 为 UTC 日期时间字符串。
	if len(ws) != 1 || ws[0].Kind != "plan" || ws[0].RemainingPercent != 30 {
		t.Fatalf("mimo 换算不符: %+v", ws)
	}
	if want := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC); !ws[0].ResetAt.Equal(want) {
		t.Fatalf("mimo 套餐周期结束时刻不符: got %v want %v", ws[0].ResetAt, want)
	}
}

func TestMiMoQuerier_非tokenPlan形态拒绝(t *testing.T) {
	_, url := newStubQuota(t, `{"object":"balance","quota":{"remaining_credits":1,"total_credits":2}}`)
	q, _ := For(KindMiMoPlan, SourceConfig{BaseURL: url}, nil)
	if ws, err := q.Query(context.Background(), "k"); err == nil || ws != nil {
		t.Fatalf("非 token_plan 形态应拒绝(钱包余额不并入本能力): %v %+v", err, ws)
	}
}

func TestOpenCodeQuerier_fixture解析(t *testing.T) {
	_, url := newStubQuota(t, fixture(t, "opencode-go/usage.json"))
	q, _ := For(KindOpenCodeGo, SourceConfig{BaseURL: url}, nil)
	ws, err := q.Query(context.Background(), "oc-key")
	if err != nil {
		t.Fatalf("查询: %v", err)
	}
	// 独立预言:rolling 30% 已用 → 5h 剩余 70;weekly 100% → 0;monthly 50% → 50
	if len(ws) != 3 {
		t.Fatalf("应解析出三窗口: %+v", ws)
	}
	if ws[0].Kind != "5h" || ws[0].RemainingPercent != 70 {
		t.Fatalf("rolling→5h 换算不符: %+v", ws[0])
	}
	if want := time.Date(2026, 11, 21, 15, 0, 0, 0, time.UTC); !ws[0].ResetAt.Equal(want) {
		t.Fatalf("5h resetsAt 不符: %v", ws[0].ResetAt)
	}
	if ws[1].Kind != "weekly" || ws[1].RemainingPercent != 0 {
		t.Fatalf("weekly 已用尽应为剩余 0: %+v", ws[1])
	}
	if ws[2].Kind != "monthly" || ws[2].RemainingPercent != 50 {
		t.Fatalf("monthly 换算不符: %+v", ws[2])
	}
}

func TestOpenCodeQuerier_缺失percent不当作零已用(t *testing.T) {
	_, url := newStubQuota(t, `{"usage":{"rolling":{"status":"ok"},"weekly":{"status":"ok","percent":null},"monthly":{"status":"ok","percent":0}}}`)
	q, _ := For(KindOpenCodeGo, SourceConfig{BaseURL: url}, nil)
	ws, err := q.Query(context.Background(), "oc-key")
	if err != nil {
		t.Fatalf("有一个有效窗口时应成功: %v", err)
	}
	if len(ws) != 1 || ws[0].Kind != "monthly" || ws[0].RemainingPercent != 100 {
		t.Fatalf("缺失/null percent 应跳过,显式 0 应保留为 100%% 剩余: %+v", ws)
	}

	_, url = newStubQuota(t, `{"usage":{"rolling":{"status":"ok"},"weekly":{"status":"ok","percent":null}}}`)
	q, _ = For(KindOpenCodeGo, SourceConfig{BaseURL: url}, nil)
	if ws, err := q.Query(context.Background(), "oc-key"); err == nil || ws != nil {
		t.Fatalf("全窗口 percent 缺失/null 应整体拒绝: %v %+v", err, ws)
	}
}

func TestOpenCodeQuerier_zeroPercent无重置证据(t *testing.T) {
	_, url := newStubQuota(t, `{"usage":{"rolling":{"status":"ok","percent":0,"resetsAt":"2026-12-20T00:00:00Z"}}}`)
	q, _ := For(KindOpenCodeGo, SourceConfig{BaseURL: url}, nil)
	ws, err := q.Query(context.Background(), "oc-key")
	if err != nil {
		t.Fatalf("显式 0%% 用量仍是有效窗口: %v", err)
	}
	if len(ws) != 1 || ws[0].RemainingPercent != 100 || !ws[0].ResetAt.IsZero() {
		t.Fatalf("0%% 用量的占位 resetsAt 不应成为排序/冷却证据: %+v", ws)
	}
}

func TestVolcAFPQuerier_fixture解析与签名形态(t *testing.T) {
	s, url := newStubQuota(t, fixture(t, "volc-ark/get_afp_usage.json"))
	// For 不注入测试 endpoint(与 balance 同构),stub 直构查询器;For 的 volc 分支另有值域用例覆盖
	q := &volcAFPQuerier{accessKey: "AK", secretKey: "SK", endpoint: url}
	ws, err := q.Query(context.Background(), "")
	if err != nil {
		t.Fatalf("查询: %v", err)
	}
	// 独立预言:5h (50-12.5)/50=75%;daily 77.5%;weekly 70%;monthly 57.475%
	if len(ws) != 4 {
		t.Fatalf("应解析出四窗口: %+v", ws)
	}
	want := map[string]float64{"5h": 75, "daily": 77.5, "weekly": 70, "monthly": 57.475}
	for _, w := range ws {
		if diff := want[w.Kind] - w.RemainingPercent; diff > 0.001 || diff < -0.001 {
			t.Fatalf("%s 剩余度不符: got %v want %v", w.Kind, w.RemainingPercent, want[w.Kind])
		}
	}
	if want := time.UnixMilli(1778806800000).UTC(); !ws[0].ResetAt.Equal(want) {
		t.Fatalf("5h ResetTime 不符: %v", ws[0].ResetAt)
	}
	// 签名形态:HMAC-SHA256 + X-Date + X-Content-Sha256 + POST 空 body
	if got := s.last.Get("Authorization"); !strings.HasPrefix(got, "HMAC-SHA256 Credential=AK/") {
		t.Fatalf("volc 签名头形态不符: %q", got)
	}
	if s.last.Get("X-Date") == "" || s.last.Get("X-Content-Sha256") == "" {
		t.Fatalf("volc 签名头缺 X-Date/X-Content-Sha256: %v", s.last)
	}
}

func TestFor_kind值域与被动源(t *testing.T) {
	// none 与 claude-oauth(被动源)无查询器
	for _, kind := range []string{KindNone, KindClaudeOAuth} {
		q, err := For(kind, SourceConfig{}, nil)
		if err != nil || q != nil {
			t.Fatalf("%s 应无查询器: %v %+v", kind, err, q)
		}
	}
	if _, err := For("codex", SourceConfig{}, nil); err == nil {
		t.Fatal("未知 kind 应报哨兵错误")
	}
	// bearer 系四源全部可构造
	for _, kind := range []string{KindGLMPlan, KindMiniMaxPlan, KindMiMoPlan, KindOpenCodeGo} {
		if q, err := For(kind, SourceConfig{BaseURL: "https://x.example"}, nil); err != nil || q == nil {
			t.Fatalf("%s 应可构造: %v", kind, err)
		}
	}
}

func TestParseUnifiedHeaders_被动捕获解析(t *testing.T) {
	// 双窗口齐全:utilization 0-1 已用口径 → 剩余 100−;reset epoch 秒 → UTC
	h := http.Header{}
	h.Set("anthropic-ratelimit-unified-status", "allowed")
	h.Set("anthropic-ratelimit-unified-5h-utilization", "0.07")
	h.Set("anthropic-ratelimit-unified-5h-reset", "1774933200")
	h.Set("anthropic-ratelimit-unified-7d-utilization", "0.53")
	h.Set("anthropic-ratelimit-unified-7d-reset", "1775400000")
	ws := ParseUnifiedHeaders(h)
	if len(ws) != 2 {
		t.Fatalf("应解析出 5h/7d 两窗口: %+v", ws)
	}
	if ws[0].Kind != "5h" || ws[0].RemainingPercent != 93 {
		t.Fatalf("5h 剩余换算不符: %+v", ws[0])
	}
	if want := time.Unix(1774933200, 0).UTC(); !ws[0].ResetAt.Equal(want) {
		t.Fatalf("5h reset 不符: %v", ws[0].ResetAt)
	}
	if ws[1].Kind != "7d" || ws[1].RemainingPercent != 47 {
		t.Fatalf("7d 剩余换算不符: %+v", ws[1])
	}
	// 仅 utilization 无 reset → 仅百分比档案
	h2 := http.Header{}
	h2.Set("anthropic-ratelimit-unified-5h-utilization", "0.2")
	ws2 := ParseUnifiedHeaders(h2)
	if len(ws2) != 1 || ws2[0].RemainingPercent != 80 || !ws2[0].ResetAt.IsZero() {
		t.Fatalf("仅百分比档案应成立: %+v", ws2)
	}
	// 头缺失 → 空切片(调用方零覆写)
	if ws3 := ParseUnifiedHeaders(http.Header{}); len(ws3) != 0 {
		t.Fatalf("头缺失应零档案: %+v", ws3)
	}
	// 越界 utilization → 该窗口跳过(零副作用,不臆测)
	h4 := http.Header{}
	h4.Set("anthropic-ratelimit-unified-5h-utilization", "1.5")
	h4.Set("anthropic-ratelimit-unified-7d-utilization", "0.1")
	ws4 := ParseUnifiedHeaders(h4)
	if len(ws4) != 1 || ws4[0].Kind != "7d" {
		t.Fatalf("越界窗口应跳过: %+v", ws4)
	}
}

// TestQuerier_ctx超时归类timeout 超时与网络故障在额度源的告警/重试语义中不同类;
// 2026-12 语义修正:quota 侧 ctx 超时此前恒归 network,信封单源 obskit 后与 balance
// 同口径(timeout)。
func TestQuerier_ctx超时归类timeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = w.Write([]byte(`{"model_remains":[]}`))
	}))
	t.Cleanup(srv.Close)
	q := &miniMaxQuerier{endpoint: srv.URL + "/v1/token_plan/remains"}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := q.Query(ctx, "k")
	var oe *obskit.Error
	if !errors.As(err, &oe) || oe.Class != obskit.ClassTimeout {
		t.Fatalf("ctx 超时应归类 timeout, got %v", err)
	}
}

func TestServiceLoop_落库入池与失败留痕(t *testing.T) {
	db := openQuotaDB(t)
	var sinkCalls []string
	sinks := func(provider, sourceKind, revision, keyID string, windows []Window) {
		sinkCalls = append(sinkCalls, provider+"/"+sourceKind+"/"+keyID)
	}
	binding := func(status int, body string) func() map[string]ChannelBinding {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(srv.Close)
		q := &miniMaxQuerier{endpoint: srv.URL + "/backend/account/token_plan/remains_percent"}
		return func() map[string]ChannelBinding {
			return map[string]ChannelBinding{"mm": {Kind: KindMiniMaxPlan, Querier: q,
				Keys: []ChannelKey{{ID: "k1", Value: "v1"}, {ID: "k2", Value: "v2"}}}}
		}
	}
	now := time.Now()
	svc := NewService(Options{DB: db, Logger: testQuotaLogger(),
		Interval: time.Hour, PollTimeout: time.Second,
		Now:      func() time.Time { return now },
		Sources:  binding(200, fixture(t, "minimax-plan/remains_percent.json")),
		PoolSink: sinks,
	})
	svc.EvaluateAll(context.Background())
	// 双 key 各自入池
	if len(sinkCalls) != 2 || sinkCalls[0] != "mm/minimax-plan/k1" || sinkCalls[1] != "mm/minimax-plan/k2" {
		t.Fatalf("逐 key 入池回调不符: %v", sinkCalls)
	}
	rows, err := store.LoadMemberQuotas(context.Background(), db, "mm", KindMiniMaxPlan)
	if err != nil || len(rows) != 4 { // 双 key × (5h+weekly)
		t.Fatalf("档案落库不符: %v %+v", err, rows)
	}
	// 失败留痕:计数递增,池回调零调用,冷却面零接触(本测试无池即零副作用的最强形态)
	svc2 := NewService(Options{DB: db, Logger: testQuotaLogger(),
		Interval: time.Hour, PollTimeout: time.Second,
		Now:     func() time.Time { return now },
		Sources: binding(401, `{}`), PoolSink: sinks})
	svc2.EvaluateAll(context.Background())
	if svc2.FailCount("mm") != 2 {
		t.Fatalf("失败计数应递增: %d", svc2.FailCount("mm"))
	}
	if len(sinkCalls) != 2 {
		t.Fatalf("失败路径不得触发入池回调: %v", sinkCalls)
	}
}

func TestServiceLoop_账户级哨兵行零入池(t *testing.T) {
	db := openQuotaDB(t)
	sinkCalled := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(fixture(t, "volc-ark/get_afp_usage.json")))
	}))
	t.Cleanup(srv.Close)
	// stub 直构(endpoint 注入;For 不带 endpoint,与查询器测试同构)
	vq := &volcAFPQuerier{accessKey: "AK", secretKey: "SK", endpoint: srv.URL}
	svc := NewService(Options{DB: db, Logger: testQuotaLogger(),
		Interval: time.Hour, PollTimeout: time.Second,
		Sources: func() map[string]ChannelBinding {
			return map[string]ChannelBinding{"volc": {Kind: KindVolcArk, Querier: vq, AccountLevel: true}}
		},
		PoolSink: func(provider, sourceKind, revision, keyID string, windows []Window) { sinkCalled = true },
	})
	svc.EvaluateAll(context.Background())
	if sinkCalled {
		t.Fatal("账户级观测不得入池(零池副作用)")
	}
	rows, err := store.LoadMemberQuotas(context.Background(), db, "volc", KindVolcArk)
	if err != nil || len(rows) != 4 {
		t.Fatalf("哨兵行应落四窗口: %v %+v", err, rows)
	}
	for _, r := range rows {
		if r.MemberID != store.AccountQuotaMemberID {
			t.Fatalf("账户级观测应落哨兵成员: %+v", r)
		}
	}
}

// openQuotaDB 测试库(store.Open 真迁移,member_quotas/usage_logs 表就绪)。
func openQuotaDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "quota.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func testQuotaLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestServiceLoop_每个成员独立超时且空成员集不做账户查询(t *testing.T) {
	db := openQuotaDB(t)
	var calls []string
	var sunk []string
	q := querierFunc(func(ctx context.Context, key string) ([]Window, error) {
		calls = append(calls, key)
		if key == "slow" {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return []Window{{Kind: "5h", RemainingPercent: 80}}, nil
	})
	svc := NewService(Options{
		DB: db, Logger: testQuotaLogger(), PollTimeout: 5 * time.Millisecond,
		Sources: func() map[string]ChannelBinding {
			return map[string]ChannelBinding{
				"keys": {Kind: KindGLMPlan, Querier: q, Keys: []ChannelKey{{ID: "s", Value: "slow"}, {ID: "f", Value: "fast"}}},
				// 空 bearer 成员集不是账户级查询,必须零查询
				"empty": {Kind: KindGLMPlan, Querier: q},
			}
		},
		PoolSink: func(provider, sourceKind, revision, id string, _ []Window) {
			sunk = append(sunk, provider+"/"+sourceKind+"/"+id)
		},
	})
	svc.EvalChannel(context.Background(), "keys")
	svc.EvalChannel(context.Background(), "empty")
	if len(calls) != 2 || calls[0] != "slow" || calls[1] != "fast" {
		t.Fatalf("每个成员应独立获得查询窗口,空成员集不得作账户查询: %v", calls)
	}
	if svc.FailCount("keys", "s") != 1 || svc.FailCount("keys", "f") != 0 {
		t.Fatalf("失败计数应按成员隔离: slow=%d fast=%d", svc.FailCount("keys", "s"), svc.FailCount("keys", "f"))
	}
	if len(sunk) != 1 || sunk[0] != "keys/glm-plan/f" {
		t.Fatalf("仅成功成员入池: %v", sunk)
	}
}

type querierFunc func(context.Context, string) ([]Window, error)

func (f querierFunc) Query(ctx context.Context, key string) ([]Window, error) { return f(ctx, key) }

func TestService_被动档案异步持久化带源kind(t *testing.T) {
	db := openQuotaDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc := NewService(Options{DB: db, Logger: testQuotaLogger(), Sources: func() map[string]ChannelBinding {
		return map[string]ChannelBinding{"claude": {Kind: KindClaudeOAuth}}
	}})
	svc.Start(ctx)
	now := time.Now().UTC()
	svc.ObservePassive("claude", KindClaudeOAuth, "", "account-1", []Window{{
		Kind: "5h", RemainingPercent: 93, ResetAt: now.Add(2 * time.Hour),
	}}, now)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		rows, err := store.LoadMemberQuotas(context.Background(), db, "claude", KindClaudeOAuth)
		if err == nil && len(rows) == 1 {
			if rows[0].Source != SourcePassive || rows[0].QuotaKind != KindClaudeOAuth || rows[0].MemberID != "account-1" {
				t.Fatalf("被动档案字段不符: %+v", rows[0])
			}
			if activeRows, err := store.LoadMemberQuotas(context.Background(), db, "claude", KindOpenCodeGo); err != nil || len(activeRows) != 0 {
				t.Fatalf("档案必须按 quota kind 隔离: %v %+v", err, activeRows)
			}
			// 重启恢复窗口档案后,订阅 429 可消费此前响应头提供的 reset_at 证据。
			pool := keypool.NewPool([]keypool.KeyInput{{ID: "account-1", Value: "at", Weight: 1}}).
				WithQuotaKind(keypool.QuotaKindClaudeOAuth)
			records := make([]keypool.WindowRecord, 0, len(rows))
			for _, row := range rows {
				records = append(records, keypool.WindowRecord{KeyID: row.MemberID, WindowObs: keypool.WindowObs{
					Kind: row.WindowKind, RemainingPercent: float64(row.RemainingMilli) / 1000,
					ResetAt: row.ResetAt, ObservedAt: row.ObservedAt, Source: row.Source,
				}})
			}
			pool.LoadWindows(records)
			pool.Report(&keypool.Key{ID: "account-1"}, keypool.OutcomeRateLimited, now, 0)
			if remain := pool.CooldownRemain("account-1", now); remain < 119*time.Minute {
				t.Fatalf("重启恢复的 reset_at 应驱动订阅 429 冷却: %v", remain)
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("被动档案未在后台队列落库")
}

func TestService_拓扑热替换丢弃迟到查询结果(t *testing.T) {
	db := openQuotaDB(t)
	current := ChannelBinding{Kind: KindGLMPlan, Revision: "old", Keys: []ChannelKey{{ID: "k", Value: "old-key"}}}
	q := querierFunc(func(context.Context, string) ([]Window, error) {
		current = ChannelBinding{Kind: KindGLMPlan, Revision: "new", Keys: []ChannelKey{{ID: "k", Value: "new-key"}}}
		return []Window{{Kind: "5h", RemainingPercent: 20}}, nil
	})
	current.Querier = q
	var sinkCalls int
	svc := NewService(Options{
		DB: db, Logger: testQuotaLogger(),
		Sources:  func() map[string]ChannelBinding { return map[string]ChannelBinding{"p": current} },
		PoolSink: func(string, string, string, string, []Window) { sinkCalls++ },
	})
	svc.EvalChannel(context.Background(), "p")
	rows, err := store.LoadMemberQuotas(context.Background(), db, "p", KindGLMPlan)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 || sinkCalls != 0 || svc.FailCount("p") != 0 {
		t.Fatalf("旧拓扑查询结果不得落库/入池/污染失败计数: rows=%+v sink=%d failures=%d",
			rows, sinkCalls, svc.FailCount("p"))
	}
}

func TestService_启动首轮与手动刷新共用评估路径(t *testing.T) {
	db := openQuotaDB(t)
	var calls atomic.Int32
	q := querierFunc(func(context.Context, string) ([]Window, error) {
		calls.Add(1)
		return []Window{{Kind: "5h", RemainingPercent: 75}}, nil
	})
	svc := NewService(Options{DB: db, Logger: testQuotaLogger(), Interval: time.Hour,
		Sources: func() map[string]ChannelBinding {
			return map[string]ChannelBinding{"p": {Kind: KindGLMPlan, Revision: "r1", Querier: q,
				Keys: []ChannelKey{{ID: "k", Value: "v"}}}}
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	svc.Start(ctx)
	deadline := time.Now().Add(time.Second)
	for calls.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if calls.Load() != 1 {
		cancel()
		svc.wg.Wait()
		t.Fatalf("Start 应启动首轮评估, calls=%d", calls.Load())
	}
	svc.RefreshChannel(context.Background(), "p")
	if calls.Load() != 2 {
		cancel()
		svc.wg.Wait()
		t.Fatalf("手动刷新应复用同一评估路径, calls=%d", calls.Load())
	}
	cancel()
	svc.wg.Wait()
	rows, err := store.LoadMemberQuotas(context.Background(), db, "p", KindGLMPlan)
	if err != nil || len(rows) != 1 || rows[0].RemainingMilli != 75000 {
		t.Fatalf("启动/手动评估应落同一档案行: %v %+v", err, rows)
	}
}

func TestService_被动队列淘汰旧拓扑指纹(t *testing.T) {
	db := openQuotaDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	svc := NewService(Options{DB: db, Logger: testQuotaLogger(), Sources: func() map[string]ChannelBinding {
		return map[string]ChannelBinding{"claude": {Kind: KindClaudeOAuth, Revision: "current"}}
	}})
	svc.Start(ctx)
	svc.ObservePassive("claude", KindClaudeOAuth, "replaced", "account-1", []Window{{
		Kind: "5h", RemainingPercent: 90,
	}}, time.Now().UTC())
	time.Sleep(10 * time.Millisecond) // 让后台消费者处理队列事件
	cancel()
	svc.wg.Wait()
	rows, err := store.LoadMemberQuotas(context.Background(), db, "claude", KindClaudeOAuth)
	if err != nil || len(rows) != 0 {
		t.Fatalf("旧 topology 被动事件不得落库: %v %+v", err, rows)
	}
}

func TestService_Start幂等且Close后不重启(t *testing.T) {
	var calls atomic.Int32
	svc := NewService(Options{Sources: func() map[string]ChannelBinding {
		calls.Add(1)
		return nil
	}})
	svc.Start(context.Background())
	svc.Start(context.Background())
	svc.Close()
	svc.Start(context.Background())
	if got := calls.Load(); got != 1 {
		t.Fatalf("重复 Start 或 Close 后 Start 不得启动第二轮评估, calls=%d", got)
	}
}

func TestService_CloseBeforeStartPreventsStart(t *testing.T) {
	var calls atomic.Int32
	svc := NewService(Options{Sources: func() map[string]ChannelBinding {
		calls.Add(1)
		return nil
	}})
	svc.Close()
	svc.Start(context.Background())
	if got := calls.Load(); got != 0 {
		t.Fatalf("Close 后 Start 不得启动评估, calls=%d", got)
	}
}
