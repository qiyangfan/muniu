// 控制面 wire 契约提案与本仓客户端常量/端点/必填字段对齐，防止单边漂移。
package control

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
)

type wireContract struct {
	Info struct {
		Version string `yaml:"version"`
	} `yaml:"info"`
	ServiceID       string                    `yaml:"x-service-id"`
	SignatureHeader string                    `yaml:"x-signature-header"`
	ProposalStatus  string                    `yaml:"x-proposal-status"`
	Paths           map[string]map[string]any `yaml:"paths"`
	Components      struct {
		Schemas map[string]struct {
			Required   []string `yaml:"required"`
			Properties map[string]struct {
				Enum []string `yaml:"enum"`
			} `yaml:"properties"`
		} `yaml:"schemas"`
	} `yaml:"components"`
}

func loadWireContract(t *testing.T) wireContract {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "contracts", "control-plane-wire.v1.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var c wireContract
	if err := yaml.Unmarshal(raw, &c); err != nil {
		t.Fatalf("契约 YAML 非法: %v", err)
	}
	return c
}

func TestWireContract_端点与常量对齐(t *testing.T) {
	c := loadWireContract(t)
	if c.Info.Version != "1" || c.ProposalStatus == "" {
		t.Fatalf("契约版本/提案状态缺失: %+v", c)
	}
	if c.ServiceID != ServiceID {
		t.Fatalf("service_id 漂移: 契约=%q 代码=%q", c.ServiceID, ServiceID)
	}
	if c.SignatureHeader != SignatureHeader {
		t.Fatalf("签名头漂移: 契约=%q 代码=%q", c.SignatureHeader, SignatureHeader)
	}
	p := DefaultPaths()
	cases := []struct{ path, method string }{
		{p.Snapshot, "GET"},
		{p.Register, "POST"},
		{p.Heartbeat, "POST"},
		{p.Health, "POST"},
		{p.Usage, "POST"},
		{p.Claim, "POST"},
		{p.Ack, "POST"},
	}
	for _, tc := range cases {
		methods, ok := c.Paths[tc.path]
		if !ok {
			t.Fatalf("契约缺少端点 %s", tc.path)
		}
		if _, ok := methods[strings.ToLower(tc.method)]; !ok {
			t.Fatalf("契约 %s 缺少方法 %s", tc.path, tc.method)
		}
	}
}

func TestWireContract_关键必填字段(t *testing.T) {
	c := loadWireContract(t)
	required := map[string][]string{
		"SnapshotEnvelope":    {"version", "observed_at", "service_id", "etag", "security_sections", "sections"},
		"SnapshotSections":    {"tenant_directory", "entitlements", "policy_packages", "key_revocations"},
		"RegistrationRequest": {"serviceId", "instanceId", "environment", "version"},
		"HeartbeatRequest":    {"serviceId", "instanceId"},
		"HealthEvent":         {"serviceId", "instanceId", "status", "observedAt"},
		"UsageIngest":         {"source", "schema_version", "rows"},
		"WireCommand": {
			"id", "serviceId", "action", "actionSchemaVersion", "params", "reason", "actor",
			"status", "attempts", "maxAttempts", "createdAt", "updatedAt",
		},
		"AckRequest": {"status"},
	}
	for schema, fields := range required {
		entry, ok := c.Components.Schemas[schema]
		if !ok {
			t.Fatalf("契约缺少 schema %s", schema)
		}
		set := map[string]bool{}
		for _, f := range entry.Required {
			set[f] = true
		}
		for _, f := range fields {
			if !set[f] {
				t.Fatalf("schema %s 缺少必填字段 %s", schema, f)
			}
		}
	}
}

// TestWireContract_状态值域对拍 X-01 已冻结的 wire 值域与代码常量逐键锁死:
// 常量误改或契约值域扩收任一侧漂移都在 CI 即炸,而非等跨服务回执失配。
func TestWireContract_状态值域对拍(t *testing.T) {
	c := loadWireContract(t)
	cases := []struct {
		schema string
		want   []string
	}{
		{"HealthEvent", []string{WireHealthUp, WireHealthDegraded}},
		{"AckRequest", []string{WireAckSucceeded, WireAckFailed}},
	}
	for _, tc := range cases {
		entry, ok := c.Components.Schemas[tc.schema]
		if !ok {
			t.Fatalf("契约缺少 schema %s", tc.schema)
		}
		prop, ok := entry.Properties["status"]
		if !ok {
			t.Fatalf("schema %s 缺少 status 值域声明", tc.schema)
		}
		set := map[string]bool{}
		for _, v := range prop.Enum {
			set[v] = true
		}
		if len(set) != len(tc.want) {
			t.Fatalf("schema %s status 值域键数应 %d, got %d (%v)", tc.schema, len(tc.want), len(prop.Enum), prop.Enum)
		}
		for _, w := range tc.want {
			if !set[w] {
				t.Fatalf("schema %s status 值域不含常量 %q (契约=%v)", tc.schema, w, prop.Enum)
			}
		}
	}
}

// TestRegistrationState词表对拍 注册状态词表与 X-01 wire 健康值域是两套词表:
// 本地对拍锁死词表键值,防止误把 wire 值域当本地状态写入。
func TestRegistrationState词表对拍(t *testing.T) {
	got := map[string]string{
		RegStateStarting: "",
		RegStateOK:       "",
		RegStateDegraded: "",
		RegStateDisabled: "",
	}
	want := []string{"starting", "ok", "degraded", "disabled"}
	if len(got) != len(want) {
		t.Fatalf("词表键数应 %d, got %d", len(want), len(got))
	}
	for _, k := range want {
		if _, ok := got[k]; !ok {
			t.Fatalf("词表缺键 %q", k)
		}
	}
	// 两套词表不得混用:wire 值域是大写形态,与本地状态词表无交集
	if WireHealthUp == RegStateOK || WireHealthDegraded == RegStateDegraded {
		t.Fatal("wire 健康值域与注册状态词表混同")
	}
}
