// 额度观测装配测试:声明制零 goroutine 的装配闸——无任何 quota 声明时 newQuotaService
// 返回 nil(调用方跳过 Start),有声明时正常构造。
package main

import (
	"io"
	"log/slog"
	"testing"

	"github.com/solvela/muniu/internal/config"
	"github.com/solvela/muniu/internal/keypool"
	"github.com/solvela/muniu/internal/proxy"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestNewQuotaService_无声明返回nil(t *testing.T) {
	// 零渠道与「渠道均未声明 quota/声明 none」两种形态都不得构造 Service。
	for _, tc := range []struct {
		name      string
		providers []config.Provider
	}{
		{"零渠道", nil},
		{"未声明quota", []config.Provider{
			{Name: "a", Adapter: "openai", BaseURL: "https://api.a.com/v1", Weight: 1},
		}},
		{"显式none", []config.Provider{
			{Name: "a", Adapter: "openai", BaseURL: "https://api.a.com/v1", Weight: 1,
				Quota: &config.ProviderQuota{Kind: config.QuotaKindNone}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{Providers: tc.providers}
			svc, err := newQuotaService(cfg, nil, testLogger(), func() *proxy.Proxy { return nil })
			if err != nil {
				t.Fatalf("无声明不应报错: %v", err)
			}
			if svc != nil {
				t.Fatal("无额度声明必须返回 nil(零 goroutine,不 Start)")
			}
		})
	}
}

func TestQuotaBinding_所有来源按定义类别装配(t *testing.T) {
	t.Setenv("MUNIU_TEST_VOLC_AK", "ak-test")
	t.Setenv("MUNIU_TEST_VOLC_SK", "sk-test")
	for _, tc := range []struct {
		kind        string
		wantBinding bool
		account     bool
		keyCount    int
	}{
		{kind: config.QuotaKindNone},
		{kind: config.QuotaKindClaudeOAuth},
		{kind: config.QuotaKindGLMPlan, wantBinding: true, keyCount: 1},
		{kind: config.QuotaKindMiniMaxPlan, wantBinding: true, keyCount: 1},
		{kind: config.QuotaKindMiMoPlan, wantBinding: true, keyCount: 1},
		{kind: config.QuotaKindOpenCodeGo, wantBinding: true, keyCount: 1},
		{kind: config.QuotaKindVolcArk, wantBinding: true, account: true},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			provider := config.Provider{Name: "test", Quota: &config.ProviderQuota{Kind: tc.kind}}
			if tc.kind == config.QuotaKindVolcArk {
				provider.Quota.AccessKeyEnv = "MUNIU_TEST_VOLC_AK"
				provider.Quota.SecretKeyEnv = "MUNIU_TEST_VOLC_SK"
			}
			pool := keypool.NewPool([]keypool.KeyInput{{ID: "k1", Value: "secret"}})
			binding, ok := quotaBinding(testLogger(), provider, pool, nil, "revision")
			if ok != tc.wantBinding {
				t.Fatalf("binding ok = %t, want %t", ok, tc.wantBinding)
			}
			if !ok {
				return
			}
			if binding.AccountLevel != tc.account || len(binding.Keys) != tc.keyCount {
				t.Fatalf("来源类别装配不符: account=%t keys=%d", binding.AccountLevel, len(binding.Keys))
			}
		})
	}
}

func TestNewQuotaService_有声明构造Service(t *testing.T) {
	cfg := &config.Config{Providers: []config.Provider{{
		Name: "a", Adapter: "openai", BaseURL: "https://api.a.com/v1", Weight: 1,
		Quota: &config.ProviderQuota{Kind: config.QuotaKindGLMPlan},
	}}}
	svc, err := newQuotaService(cfg, nil, testLogger(), func() *proxy.Proxy { return nil })
	if err != nil {
		t.Fatalf("合法声明应构造成功: %v", err)
	}
	if svc == nil {
		t.Fatal("有额度声明必须返回 Service")
	}
}
