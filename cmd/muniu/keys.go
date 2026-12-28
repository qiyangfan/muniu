// keys 管理子命令用于签发、查询和吊销 API key。
//
//	muniu keys create --tenant default --name kongming [--rpm 120]   # 明文仅此一次展示
//	muniu keys list
//	muniu keys revoke <prefix>
//
// 数据库路径取自配置，与网关同一 store。
package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/solvela/muniu/internal/auth"
	"github.com/solvela/muniu/internal/config"
	"github.com/solvela/muniu/internal/store"
)

// keysMain keys 子命令入口，返回进程退出码；cfg 由调用方加载，与网关共享配置定位。
func keysMain(cfg *config.Config, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, keysUsage)
		return 2
	}
	db, err := store.Open(context.Background(), cfg.Storage.SQLite.Path)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "muniu keys: 打开存储失败: %v\n", err)
		return 1
	}
	defer func() { _ = db.Close() }()

	switch args[0] {
	case "create":
		return keysCreate(db, args[1:], stdout, stderr)
	case "list":
		return keysList(db, stdout, stderr)
	case "revoke":
		return keysRevoke(db, args[1:], stdout, stderr)
	case "disable":
		return keysToggle(db, args[1:], true, stdout, stderr)
	case "enable":
		return keysToggle(db, args[1:], false, stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "muniu keys: 未知子命令 %q\n%s", args[0], keysUsage)
		return 2
	}
}

const keysUsage = `用法:
  muniu keys create --tenant default --name kongming [--rpm 120] [--tpm 0] ` +
	`[--daily-quota-credits 0] [--allowed-models a,b] [--expires-at RFC3339]
  muniu keys list
  muniu keys revoke <prefix>
  muniu keys disable <prefix>
  muniu keys enable <prefix>
`

// keysCreate 签发 key，明文只打印一次并在 stderr 给出警示。
// 限额与过期字段暴露存储层既有能力，tpm 与日配额列本就生效于限流与配额闸。
func keysCreate(db *sql.DB, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("create", flag.ContinueOnError)
	fs.SetOutput(stderr)
	tenant := fs.String("tenant", "default", "租户名(缺省 default)")
	name := fs.String("name", "", "key 名称(必填)")
	rpm := fs.Int64("rpm", 60, "RPM 限额")
	tpm := fs.Int64("tpm", 0, "TPM 限额(0=不限)")
	quota := fs.Int64("daily-quota-credits", 0, "日配额 credit(1 credit = 十亿分之一本币;0=不限)")
	reqBudget := fs.Int64("max-request-cost-credits", 0, "单请求成本预算 credit(0=不限)")
	allowed := fs.String("allowed-models", "", "模型别名白名单,逗号分隔(空=不限;条目空白/含空白条目报错)")
	expires := fs.String("expires-at", "", "过期时刻 RFC3339(空=永不过期)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *name == "" {
		_, _ = fmt.Fprintln(stderr, "muniu keys create: --name 必填")
		return 2
	}
	opts := auth.KeyOpts{TPMLimit: *tpm, DailyQuotaCredits: *quota, MaxRequestCostCredits: *reqBudget}
	if *allowed != "" {
		parts := strings.Split(*allowed, ",")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		opts.AllowedModels = parts // 空白条目的整单拒绝在 auth 归一化，出错即非零退出
	}
	if *expires != "" {
		t, err := time.Parse(time.RFC3339, *expires)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "muniu keys create: --expires-at 须为 RFC3339 形态")
			return 2
		}
		opts.ExpiresAt = &t
	}
	plaintext, rec, err := auth.CreateKey(context.Background(), db, *tenant, *name, *rpm, opts)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "muniu keys create: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintln(stderr, "!! 明文仅此一次展示,请立即保存;库中只存 sha256。")
	exp := "永不过期"
	if rec.ExpiresAt != nil {
		exp = rec.ExpiresAt.UTC().Format(time.RFC3339)
	}
	allow := "不限"
	if len(rec.AllowedModels) > 0 {
		allow = strings.Join(rec.AllowedModels, ",")
	}
	_, _ = fmt.Fprintf(stdout, "key:      %s\nprefix:   %s\nname:     %s\ntenant:   %s\n"+
		"rpm:      %d\ntpm:      %d\nquota:    %d credit/日\nbudget:   %d credit/请求\n"+
		"models:   %s\nexpires:  %s\n",
		plaintext, rec.Prefix, rec.Name, *tenant, rec.RPMLimit, rec.TPMLimit, rec.DailyQuotaCredits,
		rec.MaxRequestCostCredits, allow, exp)
	return 0
}

// truncateDisplayBytes 按字节预算截断展示串，rune 边界安全，多字节字符不拦腰切断：
// 超预算时保留预算内完整 rune 前缀并以省略号收尾，总宽不超 maxBytes。
// 展示列宽以字节计，%-18s 对 CJK 宽度仅近似，终端对齐为尽力语义。
func truncateDisplayBytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	const ellipsis = "…"
	budget := maxBytes - len(ellipsis)
	out := ""
	for _, r := range s {
		size := len(string(r))
		if len(out)+size > budget {
			break
		}
		out += string(r)
	}
	return out + ellipsis
}

// keysList 列出全部 key，不含任何明文与哈希。
func keysList(db *sql.DB, stdout, stderr io.Writer) int {
	keys, err := auth.ListKeys(context.Background(), db)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "muniu keys list: %v\n", err)
		return 1
	}
	if len(keys) == 0 {
		_, _ = fmt.Fprintln(stdout, "(无 key)")
		return 0
	}
	_, _ = fmt.Fprintf(stdout, "%-14s %-16s %-10s %-6s %-9s %-12s %-18s %s\n",
		"PREFIX", "NAME", "TENANT", "RPM", "STATUS", "REQ-BUDGET", "MODELS", "ID")
	for _, k := range keys {
		status := k.Status
		if status == "active" && k.Disabled {
			status = "disabled"
		}
		models := "不限"
		if len(k.AllowedModels) > 0 {
			models = truncateDisplayBytes(strings.Join(k.AllowedModels, ","), 18)
		}
		_, _ = fmt.Fprintf(stdout, "%-14s %-16s %-10s %-6d %-9s %-12d %-18s %s\n",
			k.Prefix, k.Name, k.TenantID, k.RPMLimit, status, k.MaxRequestCostCredits, models, k.ID)
	}
	return 0
}

// keysRevoke 按 prefix 吊销。
func keysRevoke(db *sql.DB, args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		_, _ = fmt.Fprintln(stderr, "muniu keys revoke: 需要一个 <prefix> 参数")
		return 2
	}
	n, err := auth.RevokeKeyByPrefix(context.Background(), db, args[0])
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "muniu keys revoke: %v\n", err)
		return 1
	}
	if n == 0 {
		_, _ = fmt.Fprintf(stdout, "未找到 active 状态的 prefix %s(可能已吊销或不存在)\n", args[0])
		return 1
	}
	// CLI 与网关是两个进程，无法直清网关的鉴权缓存，故如实说明收敛时长而不承诺立即失效。
	_, _ = fmt.Fprintf(stdout, "已吊销 %d 把 key(prefix=%s);运行中网关的鉴权缓存至多 %s 内收敛。\n",
		n, args[0], auth.DefaultVerifierTTL.String())
	return 0
}

// keysToggle 可逆启停 key：按 prefix 定位后 PATCH disabled_at 列。
// CLI 与网关是两个进程，无法直清网关的鉴权缓存，故如实说明收敛时长。
func keysToggle(db *sql.DB, args []string, disable bool, stdout, stderr io.Writer) int {
	verb := "enable"
	if disable {
		verb = "disable"
	}
	if len(args) != 1 {
		_, _ = fmt.Fprintf(stderr, "muniu keys %s: 需要一个 <prefix> 参数\n", verb)
		return 2
	}
	prefix := args[0]
	keys, err := auth.ListKeys(context.Background(), db)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "muniu keys %s: %v\n", verb, err)
		return 1
	}
	var target *auth.KeyRecord
	for i := range keys {
		if keys[i].Prefix == prefix {
			target = &keys[i]
			break
		}
	}
	if target == nil {
		_, _ = fmt.Fprintf(stdout, "未找到 prefix %s 的 key\n", prefix)
		return 1
	}
	if target.Status != "active" {
		_, _ = fmt.Fprintf(stdout, "key %s 已吊销(终态),启停操作不改变其语义\n", prefix)
		return 1
	}
	v := disable
	rec, err := auth.UpdateKeyLimits(context.Background(), db, target.ID, auth.LimitsPatch{Disabled: &v})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "muniu keys %s: %v\n", verb, err)
		return 1
	}
	action := "已启用"
	if rec.Disabled {
		action = "已停用"
	}
	_, _ = fmt.Fprintf(stdout, "%s key(prefix=%s);运行中网关的鉴权缓存至多 %s 内收敛。\n",
		action, rec.Prefix, auth.DefaultVerifierTTL.String())
	return 0
}

// subCommandArgs 判定 args 是否为指定子命令的调用并返回其后参数，容忍 -c <path>
// 出现在子命令前的任意位置。keys/admins/backup 三处 CLI 曾各抄一份同构循环，收敛于此。
func subCommandArgs(args []string, names ...string) ([]string, bool) {
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "-c":
			i++
		default:
			for _, name := range names {
				if args[i] == name {
					return args[i+1:], true
				}
			}
			if strings.HasPrefix(args[i], "-") {
				continue
			}
			return nil, false
		}
	}
	return nil, false
}

// keysSubArgs 判定是否为 keys 子命令调用并返回其后参数。
func keysSubArgs(args []string) ([]string, bool) {
	return subCommandArgs(args, "keys")
}

// runKeys 加载配置并执行 keys 子命令，返回进程退出码。
func runKeys(flagConf string, args []string) int {
	cfg, err := config.Load(flagConf)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "muniu keys: %v\n", err)
		return 1
	}
	return keysMain(cfg, args, os.Stdout, os.Stderr)
}
