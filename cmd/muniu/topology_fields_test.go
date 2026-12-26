// prepareTopology 手工 DTO 复制的结构守卫：control.Topology→config.Provider 等
// 五对结构体靠逐字段手抄搬运，新增字段漏抄即「快照下发字段静默丢弃」。本测试用反射
// 比对两侧字段名集合，漏抄在 CI 即炸，而非等运维发现渠道行为回落。
package main

import (
	"reflect"
	"testing"

	"github.com/solvela/muniu/internal/config"
	"github.com/solvela/muniu/internal/control"
)

// copiedFields 返回结构体（含指针元素指向的结构体）的字段名集合。
func copiedFields(t *testing.T, typ reflect.Type) map[string]bool {
	t.Helper()
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	out := make(map[string]bool, typ.NumField())
	for i := 0; i < typ.NumField(); i++ {
		out[typ.Field(i).Name] = true
	}
	return out
}

func TestPrepareTopologyFieldCoverage(t *testing.T) {
	pairs := [][3]any{
		{"Provider", control.Provider{}, config.Provider{}},
		{"KeyRef", control.KeyRef{}, config.KeyRef{}},
		{"Route→Candidate", control.Route{}, config.Candidate{}},
		{"ModelCapability", control.ModelCapability{}, config.ModelCapability{}},
		{"ProviderQuota", control.ProviderQuota{}, config.ProviderQuota{}},
	}
	for _, p := range pairs {
		src := copiedFields(t, reflect.TypeOf(p[1]))
		dst := copiedFields(t, reflect.TypeOf(p[2]))
		// 目标侧允许存在拓扑不携带的本地字段（ProxyURL/NativeResponses/Balance/Health 等
		// 配置面自有声明），但源侧每个字段都必须被手工搬运覆盖。
		for f := range src {
			if !dst[f] {
				t.Errorf("control.%s.%s 在 config 侧无同名字段: 拓扑下发字段无落点，属契约错误", p[0], f)
			}
		}
		// 手抄搬运点在 cmd/muniu/control.go prepareTopology；本断言只守「字段名对得上」，
		// 「每个字段真的被赋值」由 control_e2e/control_fail 的端到端下发断言覆盖。
		_ = p[2]
	}
}
