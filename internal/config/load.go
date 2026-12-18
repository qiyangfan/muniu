package config

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/goccy/go-yaml"
)

// varPattern 只展开 ${VAR} 引用形式，裸 $VAR 不动以避免误伤。
var varPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// rejectRetiredKeys 拒绝已退役配置，避免 YAML 解码忽略旧键后实例仍沿用旧管线。
func rejectRetiredKeys(raw []byte) error {
	var doc map[string]any
	_ = yaml.Unmarshal(raw, &doc) // 语法错误交给后续强类型解码统一报
	if doc == nil {
		return nil
	}
	retired := []struct {
		section, key, replacement string
	}{
		{"control_plane", "pricing_url", "control_plane.mode: managed + base_url（统一快照）"},
		{"control_plane", "topology_url", "control_plane.mode: managed + base_url（统一快照）"},
		{"auth", "revocations_url", "control_plane.mode: managed（吊销随快照下发）"},
		{"auth", "revocations_interval_sec", "control_plane.mode: managed（吊销随快照下发）"},
		{"metering", "ingest_url", "metering.sink: control + control_plane.base_url"},
		{"metering", "ingest_token", "control_plane 服务身份（service_token 或 client credentials）"},
	}
	for _, r := range retired {
		if _, ok := sectionMap(doc, r.section)[r.key]; ok {
			return fmt.Errorf("配置键 %s.%s 已退役，改用 %s", r.section, r.key, r.replacement)
		}
	}
	if sink, ok := sectionMap(doc, "metering")["sink"].(string); ok && sink == "ingest" {
		return fmt.Errorf("metering.sink=ingest 已退役，改用 metering.sink: control（服务身份推送）")
	}
	return nil
}

func sectionMap(doc map[string]any, name string) map[string]any {
	section, _ := doc[name].(map[string]any)
	if section == nil {
		return map[string]any{}
	}
	return section
}

// Load 定位、展开、解析、校验配置；校验错误一次性列全。
func Load(pathFlag string) (*Config, error) {
	path, err := Locate(pathFlag)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path) //nolint:gosec // 路径来自 -c 参数或环境变量,属运维显式指定的启动入参
	if err != nil {
		return nil, fmt.Errorf("读取配置 %s: %w", path, err)
	}
	expanded, err := expandEnv(raw)
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := rejectRetiredKeys(expanded); err != nil {
		return nil, fmt.Errorf("解析 YAML %s: %w", path, err)
	}
	if err := yaml.Unmarshal(expanded, &cfg); err != nil {
		return nil, fmt.Errorf("解析 YAML %s: %w", path, err)
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Locate 配置文件定位：显式参数 > 环境变量 > 工作目录默认名。
// 导出是为了让 SIGHUP 热加载与启动走同一解析链，消除路径双写。
func Locate(pathFlag string) (string, error) {
	if pathFlag != "" {
		return pathFlag, nil
	}
	if p := os.Getenv("MUNIU_CONFIG"); p != "" {
		return p, nil
	}
	return "./muniu.yaml", nil
}

// expandEnv 展开 ${VAR}；缺失变量收集全部后一次报错，fail-fast。
func expandEnv(raw []byte) ([]byte, error) {
	var missing []string
	out := varPattern.ReplaceAllFunc(raw, func(m []byte) []byte {
		name := varPattern.FindSubmatch(m)[1]
		if v, ok := os.LookupEnv(string(name)); ok {
			return []byte(v)
		}
		missing = append(missing, string(name))
		return m
	})
	if len(missing) > 0 {
		return nil, fmt.Errorf("环境变量未定义(全部列出): %s", strings.Join(missing, ", "))
	}
	return out, nil
}
