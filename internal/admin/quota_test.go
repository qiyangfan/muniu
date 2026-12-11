// quotas 总览端点测试:只读呈现 + 陈旧态判定 + 未鉴权拒绝 + 契约无漂移
// (响应键集与 contracts/openapi.yaml QuotasResponse 双向比对)。
package admin_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-yaml"
	"github.com/solvela/muniu/internal/admin"
	"github.com/solvela/muniu/internal/config"
	"github.com/solvela/muniu/internal/store"
)

func TestQuota_总览与陈旧态(t *testing.T) {
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "admin-quota.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Now().UTC()
	fresh := now.Add(-30 * time.Minute)
	stale := now.Add(-3 * time.Hour)
	if err := store.UpsertMemberQuotas(context.Background(), db, "glm", "glm-plan", []store.MemberQuotaRow{
		{QuotaKind: "glm-plan", MemberID: "K1", WindowKind: "5h", RemainingMilli: 57500, ObservedAt: fresh, Source: "active"}, // 无重置字段源
		{QuotaKind: "glm-plan", MemberID: "K1", WindowKind: "weekly", RemainingMilli: 81000, ResetAt: now.Add(3 * 24 * time.Hour), ObservedAt: fresh, Source: "active"},
		{QuotaKind: "glm-plan", MemberID: "K2", WindowKind: "5h", RemainingMilli: 90000, ObservedAt: stale, Source: "passive"}, // 超新鲜期 → 陈旧
	}, now); err != nil {
		t.Fatalf("种档案: %v", err)
	}
	h := admin.New(context.Background(), admin.Deps{
		DB:    db,
		Token: "tk",
		Providers: []config.Provider{
			{Name: "glm", Adapter: "openai", BaseURL: "https://x", Quota: &config.ProviderQuota{Kind: config.QuotaKindGLMPlan},
				Keys: []config.KeyRef{{Env: "K", Weight: 1}}},
			{Name: "plain", Adapter: "openai", BaseURL: "https://y", Keys: []config.KeyRef{{Env: "K", Weight: 1}}},
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	// 未鉴权与其他 admin 端点同语义拒绝
	if status, _ := call(t, h, "GET", "/admin/v1/quotas", "", ""); status != 401 {
		t.Fatalf("未鉴权应 401: %d", status)
	}
	status, body := call(t, h, "GET", "/admin/v1/quotas", "tk", "")
	if status != 200 {
		t.Fatalf("鉴权后应 200: %d %s", status, body)
	}
	var resp struct {
		Providers []struct {
			Name    string `json:"name"`
			Kind    string `json:"kind"`
			Members []struct {
				MemberID string `json:"member_id"`
				Windows  []struct {
					Kind             string  `json:"kind"`
					RemainingPercent float64 `json:"remaining_percent"`
					ResetAt          string  `json:"reset_at,omitempty"`
					ObservedAt       string  `json:"observed_at"`
					Source           string  `json:"source"`
					Stale            bool    `json:"stale"`
				} `json:"windows"`
			} `json:"members"`
		} `json:"providers"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("响应解析: %v %s", err, body)
	}
	if len(resp.Providers) != 1 || resp.Providers[0].Name != "glm" || resp.Providers[0].Kind != "glm-plan" {
		t.Fatalf("零声明渠道不得入列: %s", body)
	}
	members := resp.Providers[0].Members
	if len(members) != 2 {
		t.Fatalf("应两成员: %s", body)
	}
	if members[0].MemberID != "K1" || len(members[0].Windows) != 2 {
		t.Fatalf("K1 应两窗口: %s", body)
	}
	w0, w1 := members[0].Windows[0], members[0].Windows[1]
	if w0.Kind != "5h" || w0.RemainingPercent != 57.5 || w0.ResetAt != "" || w0.Stale {
		t.Fatalf("5h 仅百分比档案不符: %+v", w0)
	}
	if w1.Kind != "weekly" || w1.ResetAt == "" || w1.Stale {
		t.Fatalf("weekly 档案不符: %+v", w1)
	}
	if members[1].MemberID != "K2" || len(members[1].Windows) != 1 || !members[1].Windows[0].Stale {
		t.Fatalf("超新鲜期档案应标记陈旧: %s", body)
	}
}

func TestQuota_契约无漂移(t *testing.T) {
	// 双向比对:handler 响应键集 ↔ openapi QuotasResponse schema 属性
	raw, err := os.ReadFile(filepath.Join("..", "..", "contracts", "openapi.yaml"))
	if err != nil {
		t.Fatalf("读取 openapi.yaml: %v", err)
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Required   []string       `yaml:"required"`
				Properties map[string]any `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("openapi.yaml 非法: %v", err)
	}
	// 属性集与 required 集分别校验:reset_at 因 MiMo/GLM 源缺少重置事实而可选。
	wantProps := map[string][]string{
		"QuotasResponse": {"providers"},
		"QuotaProvider":  {"name", "kind", "members"},
		"QuotaMember":    {"member_id", "windows"},
		"QuotaWindow":    {"kind", "remaining_percent", "reset_at", "observed_at", "source", "stale"},
	}
	wantRequired := map[string][]string{
		"QuotasResponse": {"providers"},
		"QuotaProvider":  {"name", "kind", "members"},
		"QuotaMember":    {"member_id", "windows"},
		"QuotaWindow":    {"kind", "remaining_percent", "observed_at", "source", "stale"},
	}
	for schema, want := range wantProps {
		schemaObj, ok := doc.Components.Schemas[schema]
		if !ok {
			t.Fatalf("契约缺 schema %s", schema)
		}
		if len(schemaObj.Properties) != len(want) {
			t.Fatalf("%s 属性数漂移: got %v want %v", schema, schemaObj.Properties, want)
		}
		for _, k := range want {
			if _, ok := schemaObj.Properties[k]; !ok {
				t.Fatalf("%s 缺属性 %s", schema, k)
			}
		}
		gotRequired := map[string]bool{}
		for _, k := range schemaObj.Required {
			gotRequired[k] = true
		}
		if len(gotRequired) != len(wantRequired[schema]) {
			t.Fatalf("%s required 集漂移: got %v want %v", schema, schemaObj.Required, wantRequired[schema])
		}
		for _, k := range wantRequired[schema] {
			if !gotRequired[k] {
				t.Fatalf("%s required 缺字段 %s", schema, k)
			}
		}
	}
	// handler 实际响应键集(用 TestQuota_总览与陈旧态 同构造;此处仅验 JSON 形态键)
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "admin-quota2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Now().UTC()
	if err := store.UpsertMemberQuotas(context.Background(), db, "g", "glm-plan", []store.MemberQuotaRow{
		{QuotaKind: "glm-plan", MemberID: "K", WindowKind: "5h", RemainingMilli: 1000, ResetAt: now.Add(time.Hour), ObservedAt: now, Source: "active"},
	}, now); err != nil {
		t.Fatal(err)
	}
	h := admin.New(context.Background(), admin.Deps{
		DB:    db,
		Token: "tk",
		Providers: []config.Provider{
			{Name: "g", Adapter: "openai", BaseURL: "https://x", Quota: &config.ProviderQuota{Kind: config.QuotaKindGLMPlan},
				Keys: []config.KeyRef{{Env: "K", Weight: 1}}},
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	_, body := call(t, h, "GET", "/admin/v1/quotas", "tk", "")
	for _, key := range []string{`"providers"`, `"name"`, `"kind"`, `"members"`, `"member_id"`, `"windows"`,
		`"remaining_percent"`, `"reset_at"`, `"observed_at"`, `"source"`, `"stale"`} {
		if !strings.Contains(body, key) {
			t.Fatalf("响应缺契约键 %s: %s", key, body)
		}
	}
}
