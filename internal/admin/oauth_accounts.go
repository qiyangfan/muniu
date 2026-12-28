// OAuth 订阅账号管理端点(oauth-subscription-lane 契约):列表(脱敏)/手动录入/删除
// (引用校验)/授权发起/回调换 token。凭据值任何响应不回原文(明文落库事实由列表 meta
// 披露);非 GET 操作审计由 auditOperators 中间件统一覆盖,回调是 GET 在处理器内显式留痕。
package admin

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"uuid"

	"github.com/solvela/muniu/internal/logging"
	"github.com/solvela/muniu/internal/oauth"
	"github.com/solvela/muniu/internal/protocol"
	"github.com/solvela/muniu/internal/store"
)

// defaultOAuthProviderType 未声明 provider_type 时的缺省订阅提供方(录入与回调落库同源)。
const defaultOAuthProviderType = "claude"

// oauthAccountIDRe 账号 ID 形态:配置引用主键,限定可读字符防注入路径/日志混淆。
var oauthAccountIDRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

// maskToken 凭据脱敏:长值前 6 字符 + 长度提示;短值整体掩码(前缀回原文=泄漏,评审域二 P3)。
func maskToken(s string) string {
	if s == "" {
		return ""
	}
	n := utf8.RuneCountInString(s)
	if n <= 6 {
		return "**(" + itoaLen(n) + " 字符)"
	}
	return string([]rune(s)[:6]) + "…(" + itoaLen(n) + " 字符)"
}

func itoaLen(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// oauthAccountView 列表投影:状态展示值(行状态 + 过期推导),凭据恒脱敏。
type oauthAccountView struct {
	ID                string `json:"id"`
	ProviderType      string `json:"provider_type"`
	Status            string `json:"status"` // active | auth_failed | expired(行 active 但已过期的展示推导)
	StatusReason      string `json:"status_reason"`
	ExpiresAt         string `json:"expires_at"`
	AccessTokenMasked string `json:"access_token_masked"`
	RefreshPresent    bool   `json:"refresh_present"` // refresh token 是否已录入(明文落库事实的如实提示)
}

func oauthAccountRowToView(r store.OAuthAccountRow, now time.Time) oauthAccountView {
	status := r.Status
	if r.Status == store.OAuthStatusActive && !r.ExpiresAt.IsZero() && r.ExpiresAt.Before(now) {
		status = "expired"
	}
	return oauthAccountView{
		ID: r.ID, ProviderType: r.ProviderType, Status: status, StatusReason: r.StatusReason,
		ExpiresAt:         r.ExpiresAt.UTC().Format(time.RFC3339),
		AccessTokenMasked: maskToken(r.AccessToken),
		RefreshPresent:    r.RefreshToken != "",
	}
}

func oauthAccountsList(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rows, err := store.ListOAuthAccounts(r.Context(), d.DB)
		if err != nil {
			respondErr(d, w, r, err, "oauth_list_failed")
			return
		}
		now := time.Now()
		out := make([]oauthAccountView, 0, len(rows))
		for _, row := range rows {
			out = append(out, oauthAccountRowToView(row, now))
		}
		writeJSON(w, 200, map[string]any{
			"accounts": out,
			"meta": map[string]any{
				// 契约披露:凭据明文落库(SQLite),缓解 = DB 文件权限与部署边界;备份含敏感凭据
				"plaintext_disclosure": "refresh token 以明文存储于本地数据库(无法哈希,刷新需原文),请以文件权限与部署边界保护;state-backup 备份因此含敏感凭据",
				"flow_configured":      d.OAuthFlow != nil,
			},
		})
	}
}

// oauthCreateRequest POST /admin/v1/oauth/accounts 请求体。
type oauthCreateRequest struct {
	ID           string `json:"id"`
	ProviderType string `json:"provider_type"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresAt    string `json:"expires_at"` // RFC3339;空 = 视为已过期,刷新器下一轮自愈
}

// oauthAccountID 取账号 ID：缺省生成 UUIDv7，形态不合法返回错误文案。
func oauthAccountID(raw string) (string, string) {
	id := strings.TrimSpace(raw)
	if id == "" {
		id = uuid.NewV7().String()
	}
	if !oauthAccountIDRe.MatchString(id) {
		return "", "账号 id 须为 [a-zA-Z0-9][a-zA-Z0-9_-]{0,63}"
	}
	return id, ""
}

// oauthAccountExpiry 解析可选过期时刻；空串得零时刻（视为已过期）。
func oauthAccountExpiry(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339, s)
}

func oauthAccountsCreate(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req oauthCreateRequest
		if err := decode(r, &req); err != nil {
			writeAdminError(w, r, 400, protocol.TypeBadRequest, "bad_request", "请求体须为 JSON")
			return
		}
		id, msg := oauthAccountID(req.ID)
		if msg != "" {
			writeAdminError(w, r, 400, protocol.TypeBadRequest, "bad_request", msg)
			return
		}
		pt := strings.TrimSpace(req.ProviderType)
		if pt == "" {
			pt = defaultOAuthProviderType
		}
		now := time.Now()
		exp, perr := oauthAccountExpiry(req.ExpiresAt)
		if perr != nil {
			writeAdminError(w, r, 400, protocol.TypeBadRequest, "bad_request", "expires_at 须为 RFC3339")
			return
		}
		row := store.OAuthAccountRow{
			ID: id, ProviderType: pt, Status: store.OAuthStatusActive,
			AccessToken: strings.TrimSpace(req.AccessToken), RefreshToken: strings.TrimSpace(req.RefreshToken),
			ExpiresAt: exp, CreatedAt: now, UpdatedAt: now,
		}
		if row.AccessToken == "" || row.RefreshToken == "" {
			writeAdminError(w, r, 400, protocol.TypeBadRequest, "bad_request", "access_token 与 refresh_token 必填")
			return
		}
		if err := store.CreateOAuthAccount(r.Context(), d.DB, row); err != nil {
			// 仅唯一键冲突报 409;磁盘满等 DB 故障如实 500,不得伪装成「已存在」误导排障
			if errors.Is(err, store.ErrOAuthAccountExists) {
				writeAdminError(w, r, 409, protocol.TypeBadRequest, "oauth_account_exists", "账号已存在: "+id)
				return
			}
			respondErr(d, w, r, err, "internal")
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "id": id})
	}
}

func oauthAccountDelete(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		// 引用校验:拓扑内任何渠道 keys 仍引用该账号时拒绝删除(引用方列表透出)
		var referrers []string
		if d.Topology != nil {
			provs, _ := d.Topology()
			seen := map[string]bool{}
			for _, p := range provs {
				referenced := false
				for _, kr := range p.Keys {
					if kr.Account == id {
						referenced = true
						break
					}
				}
				if referenced && !seen[p.Name] {
					seen[p.Name] = true
					referrers = append(referrers, p.Name)
				}
			}
		}
		if len(referrers) > 0 {
			writeAdminError(w, r, 409, protocol.TypeBadRequest, "oauth_account_referenced",
				"账号仍被渠道引用,先移除配置引用再删除: "+strings.Join(referrers, ", "))
			return
		}
		if err := store.DeleteOAuthAccount(r.Context(), d.DB, id); err != nil {
			if errors.Is(err, store.ErrOAuthAccountNotFound) {
				writeAdminError(w, r, 404, protocol.TypeNotFound, "oauth_account_not_found", "账号不存在: "+id)
				return
			}
			respondErr(d, w, r, err, "internal")
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "id": id})
	}
}

func oauthAuthorize(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d.OAuthFlow == nil {
			writeAdminError(w, r, 400, protocol.TypeBadRequest, "oauth_disabled",
				"OAuth 授权流未配置,请在 muniu.yaml 声明 oauth 段(authorize_url/token_url/client_id/callback_url)")
			return
		}
		var req struct {
			AccountID string `json:"account_id"` // 空 = 授权新账号;非空 = 重授权既有账号
		}
		if err := decode(r, &req); err != nil {
			writeAdminError(w, r, 400, protocol.TypeBadRequest, "bad_request", "请求体须为 JSON")
			return
		}
		if aid := strings.TrimSpace(req.AccountID); aid != "" {
			if !oauthAccountIDRe.MatchString(aid) {
				writeAdminError(w, r, 400, protocol.TypeBadRequest, "bad_request", "account_id 形态非法")
				return
			}
		}
		u, err := d.OAuthFlow.Begin(strings.TrimSpace(req.AccountID))
		if err != nil {
			// Begin 失败携带内部细节(配置缺失/上游不可达),归一出口 + 细节只进日志
			respondErr(d, w, r, err, "oauth_begin_failed")
			return
		}
		writeJSON(w, 200, map[string]any{"authorize_url": u})
	}
}

// oauthCallbackRow 回调换得的凭据落库行；重授权与新建共用同一形态。
func oauthCallbackRow(id string, pair oauth.TokenPair, exp, now time.Time) store.OAuthAccountRow {
	return store.OAuthAccountRow{
		ID: id, ProviderType: defaultOAuthProviderType, Status: store.OAuthStatusActive,
		AccessToken: pair.AccessToken, RefreshToken: pair.RefreshToken,
		ExpiresAt: exp, CreatedAt: now, UpdatedAt: now,
	}
}

// reauthorizeAccount 重授权既有账号：凭据回写 + 状态恢复 active(刷新器终态的唯一恢复路径);
// 目标账号不存在 → 以声明 ID 落库创建(对配置预引用账号发起授权是合法路径)。
// 返回是否成功落库(失败已写信封),供回调审计归因。
func reauthorizeAccount(
	d Deps, w http.ResponseWriter, r *http.Request,
	accountID string, pair oauth.TokenPair,
	exp, now time.Time,
) bool {
	uerr := store.UpdateOAuthAccountTokens(r.Context(), d.DB, accountID, pair.AccessToken, pair.RefreshToken, exp, now)
	switch {
	case uerr == nil:
		writeJSON(w, 200, map[string]any{"ok": true, "id": accountID, "mode": "reauthorize"})
		return true
	case errors.Is(uerr, store.ErrOAuthAccountNotFound):
		if cerr := store.CreateOAuthAccount(r.Context(), d.DB, oauthCallbackRow(accountID, pair, exp, now)); cerr != nil {
			respondErr(d, w, r, cerr, "internal")
			return false
		}
		writeJSON(w, 200, map[string]any{"ok": true, "id": accountID, "mode": "created"})
		return true
	default:
		respondErr(d, w, r, uerr, "internal")
		return false
	}
}

func oauthCallback(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d.OAuthFlow == nil {
			writeAdminError(w, r, 400, protocol.TypeBadRequest, "oauth_disabled", "OAuth 授权流未配置")
			auditOAuthCallback(d, r, "", "denied", "oauth_disabled")
			return
		}
		code := r.URL.Query().Get("code")
		state := r.URL.Query().Get("state")
		if code == "" || state == "" {
			writeAdminError(w, r, 400, protocol.TypeBadRequest, "bad_request", "回调缺 code 或 state")
			auditOAuthCallback(d, r, "", "denied", "missing_params")
			return
		}
		pair, accountID, err := d.OAuthFlow.Exchange(r.Context(), state, code)
		if err != nil {
			if errors.Is(err, oauth.ErrStateInvalid) {
				writeAdminError(w, r, 400, protocol.TypeBadRequest, "oauth_state_invalid",
					"state 非法、过期或已使用(重放拒绝)")
				auditOAuthCallback(d, r, "", "denied", "state_invalid")
				return
			}
			// 换码失败携带上游端点细节,归一 message + 细节只进日志
			d.Logger.Warn("OAuth 回调换码失败", "request_id", logging.RequestIDFrom(r.Context()),
				"error_detail", err.Error())
			writeAdminError(w, r, 502, protocol.TypeUpstreamError, "oauth_exchange_failed",
				"token 端点换取失败,请重新授权")
			auditOAuthCallback(d, r, "", "denied", "exchange_failed")
			return
		}
		if pair.RefreshToken == "" {
			// 与手动录入同一校验口径:空 RT 账号入库后首轮刷新即空凭据重探或误判终态(评审域二 P1 协同)
			writeAdminError(w, r, 502, protocol.TypeUpstreamError, "oauth_exchange_failed",
				"token 端点响应缺 refresh_token,凭据不落库,请重新授权")
			auditOAuthCallback(d, r, accountID, "denied", "missing_refresh_token")
			return
		}
		now := time.Now()
		exp := now.Add(pair.ExpiresIn)
		if accountID != "" {
			if ok := reauthorizeAccount(d, w, r, accountID, pair, exp, now); ok {
				auditOAuthCallback(d, r, accountID, "ok", "")
			} else {
				auditOAuthCallback(d, r, accountID, "denied", "persist_failed")
			}
			return
		}
		id := uuid.NewV7().String()
		if cerr := store.CreateOAuthAccount(r.Context(), d.DB, oauthCallbackRow(id, pair, exp, now)); cerr != nil {
			respondErr(d, w, r, cerr, "internal")
			auditOAuthCallback(d, r, id, "denied", "persist_failed")
			return
		}
		auditOAuthCallback(d, r, id, "ok", "")
		writeJSON(w, 200, map[string]any{"ok": true, "id": id, "mode": "created"})
	}
}

// auditOAuthCallback 记录订阅账号授权回调结果:回调是 GET,不经过 auditOperators 变更
// 审计,必须在此显式留痕(与 federation.auditOIDCLogin 同款写入姿势,失败仅记日志不影响
// 主流程)。凭据与 token 值绝不入 detail,只记 provider/账号 id/固定原因码。
func auditOAuthCallback(d Deps, r *http.Request, accountID, outcome, reason string) {
	if d.DB == nil {
		return
	}
	detail, _ := json.Marshal(map[string]string{"provider": defaultOAuthProviderType, "reason": reason})
	a := store.AdminAudit{
		ID:        uuid.NewV7().String(),
		RequestID: logging.RequestIDFrom(r.Context()),
		ActorKind: ActorKindFederated,
		ActorName: defaultOAuthProviderType,
		Action:    "oauth.callback",
		TargetID:  accountID,
		Outcome:   outcome,
		Detail:    string(detail),
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if err := store.AppendAdminAudit(r.Context(), d.DB, a); err != nil {
		d.Logger.Error("OAuth 回调审计写入失败", "request_id", a.RequestID, "error_detail", err.Error())
	}
}
