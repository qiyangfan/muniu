// API 类型由 openapi-typescript 从 OpenAPI 契约生成。
import type { components } from "./api-types";

export type AdminActor = components["schemas"]["AdminActor"];
export type FederationInfo = components["schemas"]["FederationInfo"];
export type AdminAudit = components["schemas"]["AdminAudit"];

export type ImagePricingEntry = components["schemas"]["ImagePricingView"];

export type Tenant = components["schemas"]["Tenant"];
export type KeyRecord = components["schemas"]["KeyRecord"];
export type KeyCreateResponse = components["schemas"]["KeyCreateResponse"];
export type UsagePoint = components["schemas"]["UsagePoint"];
export type ProviderInfo = components["schemas"]["ProviderInfo"];
export type ProviderPreset = components["schemas"]["ProviderPreset"];
export type CacheStats = components["schemas"]["CacheStats"];
export type PricingEntry = components["schemas"]["PricingView"];
export type QuotasResponse = components["schemas"]["QuotasResponse"];
export type BalancesResponse = components["schemas"]["BalancesResponse"];
export type BalanceOverview = components["schemas"]["BalanceOverview"];
export type BalanceManualRequest = components["schemas"]["BalanceManualRequest"];
export type AlertDeliveryStatus = components["schemas"]["AlertDeliveryStatusResponse"];
export type UpstreamHealthResponse = components["schemas"]["UpstreamHealthResponse"];
export type UpstreamHealthProvider = components["schemas"]["UpstreamHealthProvider"];
export type OAuthAccountView = components["schemas"]["OAuthAccountView"];
export type OAuthAccountsResponse = components["schemas"]["OAuthAccountsResponse"];
export type OAuthAccountCreateRequest = components["schemas"]["OAuthAccountCreateRequest"];
export type OAuthAuthorizeResponse = components["schemas"]["OAuthAuthorizeResponse"];

export type RuntimeStatus = components["schemas"]["RuntimeStatusResponse"];
export type RuntimeCommand = components["schemas"]["RuntimeCommandView"];
export type RuntimeCommandList = components["schemas"]["RuntimeCommandListResponse"];
export type RuntimeCommandRequest = components["schemas"]["RuntimeCommandRequest"];
export type RuntimeLogs = components["schemas"]["RuntimeLogsResponse"];
export type SharedControl = components["schemas"]["SharedControlResponse"];

const TOKEN_KEY = "muniu-admin-token";
let authRevision = 0;

function getToken(): string {
  return sessionStorage.getItem(TOKEN_KEY) ?? "";
}
export function setToken(t: string): void {
  sessionStorage.setItem(TOKEN_KEY, t);
  authRevision++;
}

export class ApiError extends Error {
  constructor(
    public status: number,
    message: string,
    /** 后端原始错误文本供排障；界面展示 message。 */
    public raw: string,
  ) {
    super(message);
  }
}

// 响应没有可读中文错误时，按 HTTP 状态码生成提示。
const HTTP_MESSAGES: Record<number, string> = {
  400: "请求有误,请检查后重试",
  401: "登录已过期,请重新登录",
  403: "没有执行此操作的权限",
  404: "目标不存在或已被删除",
  405: "请求方式不受支持",
  422: "提交的内容未通过校验,请检查后重试",
  429: "操作过于频繁,请稍后再试",
  500: "服务开小差了,请稍后重试",
  502: "服务暂时不可用,请稍后重试",
  503: "服务维护中,请稍后重试",
  504: "服务响应超时,请稍后重试",
};

// 保留后端返回的中文业务错误。
const CJK_RE = /[\u3400-\u4dbf\u4e00-\u9fff]/;

async function call<T>(method: string, path: string, body?: unknown): Promise<T> {
  const revision = authRevision;
  let resp: Response;
  try {
    resp = await fetch(path, {
      method,
      headers: {
        Authorization: `Bearer ${getToken()}`,
        ...(body !== undefined ? { "Content-Type": "application/json" } : {}),
      },
      body: body !== undefined ? JSON.stringify(body) : undefined,
    });
  } catch (err) {
    // 使用统一中文提示，并将原始错误保留在 raw 字段。
    const e = new Error("网络连接失败,请检查网络后重试") as Error & { raw?: string };
    e.raw = err instanceof Error ? err.message : String(err);
    throw e;
  }
  const text = await resp.text();
  // 登录入口只剩整页跳转与 whoami 探测,401 一律视为会话过期
  if (resp.status === 401 && revision === authRevision) {
    window.dispatchEvent(new Event("muniu-session-expired"));
  }
  if (!resp.ok) {
    let detail = "";
    try {
      const env = JSON.parse(text) as { error?: { message?: string } };
      if (env.error?.message) detail = env.error.message;
    } catch {
      /* 非 JSON 错误体使用状态码兜底文案。 */
    }
    const msg = CJK_RE.test(detail)
      ? detail
      : (HTTP_MESSAGES[resp.status] ?? `请求失败(HTTP ${resp.status})`);
    throw new ApiError(resp.status, msg, detail || `HTTP ${resp.status}`);
  }
  return text ? (JSON.parse(text) as T) : (undefined as T);
}

export const api = {
  logout: () => call<{ ok: boolean }>("POST", "/admin/v1/auth/logout"),
  logoutSso: () => call<{ redirect_url: string }>("POST", "/admin/v1/auth/logout/sso"),
  whoami: () => call<AdminActor>("GET", "/admin/v1/auth/whoami"),
  federationInfo: () => call<FederationInfo>("GET", "/admin/v1/auth/federation"),
  audit: (cursor = "") =>
    call<{ items: AdminAudit[]; next_cursor: string }>(
      "GET",
      `/admin/v1/audit?limit=25&cursor=${encodeURIComponent(cursor)}`,
    ),
  listImagePricing: () => call<{ pricing: ImagePricingEntry[] }>("GET", "/admin/v1/image-pricing"),
  putImagePricing: (alias: string, body: ImagePricingEntry) =>
    call<{ ok: boolean }>("PUT", `/admin/v1/image-pricing/${encodeURIComponent(alias)}`, body),
  deleteImagePricing: (alias: string) =>
    call<{ ok: boolean }>("DELETE", `/admin/v1/image-pricing/${encodeURIComponent(alias)}`),
  listTenants: () => call<{ tenants: Tenant[] }>("GET", "/admin/v1/tenants"),
  createTenant: (name: string) => call<{ id: string }>("POST", "/admin/v1/tenants", { name }),
  patchTenant: (
    id: string,
    patch: Partial<Pick<Tenant, "status">> & {
      daily_quota_credits?: number;
      tpm_limit?: number;
      semantic_cache_enabled?: boolean;
    },
  ) => call<{ ok: boolean }>("PATCH", `/admin/v1/tenants/${id}`, patch),
  listKeys: () => call<{ keys: KeyRecord[] }>("GET", "/admin/v1/keys"),
  createKey: (
    tenant: string,
    name: string,
    rpm_limit: number,
    opts?: {
      tpm_limit?: number;
      daily_quota_credits?: number;
      expires_at?: string;
      max_request_cost_credits?: number;
      allowed_models?: string[];
    },
  ) =>
    call<KeyCreateResponse>("POST", "/admin/v1/keys", {
      tenant,
      name,
      rpm_limit,
      ...opts,
    }),
  patchKey: (
    id: string,
    patch: {
      rpm_limit?: number;
      tpm_limit?: number;
      daily_quota_credits?: number;
      expires_at?: string | null;
      disabled?: boolean;
      max_request_cost_credits?: number;
      allowed_models?: string[] | null;
    },
  ) => call<KeyRecord>("PATCH", `/admin/v1/keys/${id}`, patch),
  revokeKey: (prefix: string) => call<{ revoked: number }>("DELETE", `/admin/v1/keys/${prefix}`),
  usage: (q: {
    group_by: string;
    from?: string;
    to?: string;
    tenant_id?: string;
    key_id?: string;
  }) => {
    const qs = new URLSearchParams(
      Object.entries(q).filter((entry): entry is [string, string] => Boolean(entry[1])),
    );
    return call<{ points: UsagePoint[] }>("GET", `/admin/v1/usage?${qs}`);
  },
  providers: () => call<{ providers: ProviderInfo[] }>("GET", "/admin/v1/providers"),
  providerPresets: () => call<{ presets: ProviderPreset[] }>("GET", "/admin/v1/provider-presets"),
  cacheStats: () => call<CacheStats>("GET", "/admin/v1/cache/stats"),
  listPricing: () => call<{ pricing: PricingEntry[] }>("GET", "/admin/v1/pricing"),
  quotas: () => call<QuotasResponse>("GET", "/admin/v1/quotas"),
  balances: () => call<BalancesResponse>("GET", "/admin/v1/balances"),
  balanceManual: (provider: string, body: BalanceManualRequest) =>
    call<{ ok: boolean }>(
      "POST",
      `/admin/v1/balances/${encodeURIComponent(provider)}/manual`,
      body,
    ),
  balanceRefresh: (provider: string) =>
    call<{ ok: boolean }>("POST", `/admin/v1/balances/${encodeURIComponent(provider)}/refresh`),
  oauthAccounts: () => call<OAuthAccountsResponse>("GET", "/admin/v1/oauth/accounts"),
  oauthAccountCreate: (body: OAuthAccountCreateRequest) =>
    call<{ ok: boolean; id: string }>("POST", "/admin/v1/oauth/accounts", body),
  oauthAccountDelete: (id: string) =>
    call<{ ok: boolean }>("DELETE", `/admin/v1/oauth/accounts/${encodeURIComponent(id)}`),
  oauthAuthorize: (accountId: string) =>
    call<OAuthAuthorizeResponse>("POST", "/admin/v1/oauth/authorize", {
      account_id: accountId,
    }),
  alertDeliveryStatus: () => call<AlertDeliveryStatus>("GET", "/admin/v1/alerts/delivery-status"),
  upstreamHealth: () => call<UpstreamHealthResponse>("GET", "/admin/v1/upstream-health"),
  runtimeStatus: () => call<RuntimeStatus>("GET", "/admin/v1/runtime/status"),
  runtimeSharedControl: () => call<SharedControl>("GET", "/admin/v1/runtime/shared-control"),
  runtimeCommands: () => call<RuntimeCommandList>("GET", "/admin/v1/runtime/commands"),
  runtimeExecuteCommand: (body: RuntimeCommandRequest) =>
    call<RuntimeCommand>("POST", "/admin/v1/runtime/commands", body),
  runtimeLogs: (limit = 100) => call<RuntimeLogs>("GET", `/admin/v1/runtime/logs?limit=${limit}`),
  putPricing: (alias: string, body: PricingEntry) =>
    call<{ ok: boolean }>("PUT", `/admin/v1/pricing/${encodeURIComponent(alias)}`, body),
  deletePricing: (alias: string) =>
    call<{ ok: boolean }>("DELETE", `/admin/v1/pricing/${encodeURIComponent(alias)}`),
};
