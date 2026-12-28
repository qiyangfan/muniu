// 密钥管理:列表/签发(明文仅此一次)/吊销。
import { useCallback, useEffect, useRef, useState } from "react";
import { KeyRound } from "lucide-react";
import { api, type KeyRecord, type Tenant } from "../lib/api";
import { Button } from "../components/ui/button";
import { Input } from "../components/ui/input";
import { Textarea } from "../components/ui/textarea";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "../components/ui/select";
import { ErrorAlert } from "../components/error-alert";
import { NoticeBanner } from "../components/notice-banner";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "../components/ui/alert-dialog";
import { Card } from "../components/ui/card";
import { CopyButton } from "../components/copy-button";
import { DataList, type DataCol } from "../components/data-list";
import { FormRow } from "../components/form-row";
import { StatusBadge, type StatusMeta } from "../components/status-badge";
import { formatDateTime, formatNumber } from "../lib/datetime";
import { dateToLocalInput, fmtCredits, rfc3339ToLocal, errorMessage } from "../lib/utils";

// 状态优先级：已吊销、已停用、启用。
const KEY_STATUS_META: StatusMeta = {
  active: { label: "启用", variant: "success" },
  disabled: { label: "已停用", variant: "warning" },
  revoked: { label: "已吊销", variant: "destructive" },
};
const keyStatusOf = (k: KeyRecord): string =>
  k.status === "revoked" ? "revoked" : k.disabled ? "disabled" : "active";

// 白名单每行一个别名，避免含逗号的别名被拆开；忽略空行。
const allowlistToText = (models: string[] | null | undefined) => (models ?? []).join("\n");
const textToAllowlist = (text: string) =>
  text
    .split("\n")
    .map((s) => s.trim())
    .filter(Boolean);

// 填入 N 天后的本地时刻;签发和编辑表单共用。
function QuickExpires({ onPick }: { onPick: (v: string) => void }) {
  return (
    <div className="flex flex-wrap gap-2">
      {[1, 7, 30].map((days) => (
        <Button
          key={days}
          type="button"
          variant="outline"
          size="sm"
          onClick={() => {
            onPick(dateToLocalInput(new Date(Date.now() + days * 24 * 60 * 60 * 1000)));
          }}
        >
          {days} 天后
        </Button>
      ))}
    </div>
  );
}

export default function Keys() {
  const [keys, setKeys] = useState<KeyRecord[]>([]);
  // 明文 key 用于请求鉴权，ID 用于平台绑定，二者不可互换。
  const [issued, setIssued] = useState<{ key: string; id: string } | null>(null);
  // 错误双车道(对齐 Balances 页):err 只承载列表/租户加载失败,actionErr 承载
  // 签发/吊销/启停/编辑保存等操作失败;弹窗内只渲染 actionErr,避免页面级加载错误串进编辑弹窗。
  const [err, setErr] = useState("");
  const [actionErr, setActionErr] = useState("");
  const [name, setName] = useState("");
  // 租户选择来自 GET /tenants:后端已按管理范围收敛,TENANT 主体天然只能选绑定租户。
  const [tenants, setTenants] = useState<Tenant[]>([]);
  const [tenant, setTenant] = useState("");
  const [rpm, setRpm] = useState(60);
  const [tpm, setTpm] = useState(0);
  const [quota, setQuota] = useState(0);
  const [budget, setBudget] = useState(0);
  const [allowed, setAllowed] = useState("");
  const [expires, setExpires] = useState("");
  const [busy, setBusy] = useState(false);
  const [loaded, setLoaded] = useState(false);
  const [revokeTarget, setRevokeTarget] = useState<KeyRecord | null>(null);
  const [editTarget, setEditTarget] = useState<KeyRecord | null>(null);
  const [editForm, setEditForm] = useState({
    rpm: 0,
    tpm: 0,
    quota: 0,
    budget: 0,
    expires: "",
    allowed: "",
  });

  // 请求序号守卫:启停/吊销后的重取与加载连发时,慢的旧响应不得覆盖新列表。
  const seq = useRef(0);
  const refresh = useCallback(() => {
    const current = ++seq.current;
    api
      .listKeys()
      .then((r) => {
        if (current !== seq.current) return;
        setKeys(r.keys);
        setErr("");
        setLoaded(true);
      })
      .catch((e) => {
        if (current !== seq.current) return;
        setErr(errorMessage(e));
        setLoaded(true);
      });
  }, []);
  useEffect(refresh, [refresh]);
  useEffect(() => {
    let cancelled = false;
    api
      .listTenants()
      .then((r) => {
        if (cancelled) return;
        setTenants(r.tenants);
        // 默认选中首个可管理租户,消除手输不存在的租户名。
        setTenant((cur) => cur || (r.tenants[0]?.name ?? ""));
      })
      .catch((e) => {
        if (!cancelled) setErr(errorMessage(e));
      });
    return () => {
      cancelled = true;
    };
  }, []);

  const revoke = async (prefix: string) => {
    try {
      await api.revokeKey(prefix);
      setActionErr("");
      refresh();
    } catch (e2) {
      setActionErr(errorMessage(e2));
    }
  };

  // 吊销后的 key 不允许启停。
  const toggleDisabled = async (k: KeyRecord) => {
    if (!k.id || k.status === "revoked") return;
    try {
      await api.patchKey(k.id, { disabled: !k.disabled });
      setActionErr("");
      refresh();
    } catch (e2) {
      setActionErr(errorMessage(e2));
    }
  };

  const openEdit = (k: KeyRecord) => {
    // 只清操作车道:页面级加载错误与本弹窗无关,不得由打开编辑动作清除。
    setActionErr("");
    setEditTarget(k);
    setEditForm({
      rpm: k.rpm_limit ?? 0,
      tpm: k.tpm_limit ?? 0,
      quota: k.daily_quota_credits ?? 0,
      budget: k.max_request_cost_credits ?? 0,
      expires: rfc3339ToLocal(k.expires_at ?? ""),
      allowed: allowlistToText(k.allowed_models),
    });
  };

  const saveEdit = async () => {
    if (!editTarget?.id) return;
    setBusy(true);
    try {
      await api.patchKey(editTarget.id, {
        rpm_limit: editForm.rpm,
        tpm_limit: editForm.tpm,
        daily_quota_credits: editForm.quota,
        max_request_cost_credits: editForm.budget,
        // 空值表示清除过期时间；选中的本地时间转换为 UTC。
        expires_at: editForm.expires === "" ? null : new Date(editForm.expires).toISOString(),
        // 白名单整体替换；空列表表示不限。
        allowed_models:
          textToAllowlist(editForm.allowed).length === 0 ? null : textToAllowlist(editForm.allowed),
      });
      setActionErr("");
      setEditTarget(null);
      refresh();
    } catch (e2) {
      setActionErr(errorMessage(e2));
    } finally {
      setBusy(false);
    }
  };

  const fmtExpires = (v: string | null | undefined) => (v ? formatDateTime(v) : "永不过期");
  // 0 表示不限。
  const fmtLimit = (n: number | null | undefined) => (!n ? "不限" : formatNumber(n));
  const fmtQuota = (n: number | null | undefined) => (!n ? "不限" : fmtCredits(n));

  const columns: DataCol<KeyRecord>[] = [
    {
      key: "prefix",
      label: "密钥前缀",
      secondary: true,
      render: (k, mobile) => (
        <span className={mobile ? "font-mono text-xs text-muted-foreground" : "font-mono"}>
          {k.prefix}
        </span>
      ),
    },
    {
      // Key ID 用于用量归账和平台绑定，与明文 key 和 prefix 区分。
      // 长 ID 截短显示并通过 title 暴露全值；复制仍使用完整原值。
      key: "id",
      label: "Key ID",
      headTitle: "用量归账与锦官绑定使用的真实 ID(不是明文密钥/前缀)",
      render: (k, mobile) =>
        k.id ? (
          <span className="inline-flex items-center gap-1.5">
            <span className={mobile ? "font-mono text-xs" : "font-mono"} title={k.id}>
              {k.id.length > 18 ? `${k.id.slice(0, 16)}…` : k.id}
            </span>
            <CopyButton
              value={k.id}
              label="复制 ID"
              size={mobile ? "sm" : "xs"}
              variant="ghost"
              aria-label={`复制 ${k.name ?? k.prefix ?? ""} 的 Key ID`}
            />
          </span>
        ) : (
          // 缺少 ID 时显示不可用，不从 prefix 或序号推导。
          <span className="inline-flex items-center gap-1.5">
            <span className="text-muted-foreground">ID 不可用</span>
            <CopyButton
              value=""
              label="复制 ID"
              disabled
              size={mobile ? "sm" : "xs"}
              variant="ghost"
              aria-label={`复制 ${k.name ?? k.prefix ?? ""} 的 Key ID`}
            />
          </span>
        ),
    },
    { key: "name", label: "名称", primary: true, render: (k) => k.name },
    {
      key: "tenant",
      label: "租户",
      // 截短长租户 ID，避免撑宽表格；title 保留完整值。
      render: (k) => {
        const v = k.tenant_id ?? "—";
        return <span title={v}>{v.length > 18 ? `${v.slice(0, 16)}…` : v}</span>;
      },
    },
    {
      key: "rpm",
      label: "RPM",
      numeric: true,
      headTitle: "每分钟请求数;不限 = 未设置上限",
      render: (k) => fmtLimit(k.rpm_limit),
    },
    {
      key: "tpm",
      label: "TPM",
      numeric: true,
      headTitle: "每分钟 Tokens 数;不限 = 未设置上限",
      render: (k) => fmtLimit(k.tpm_limit),
    },
    {
      key: "quota",
      label: "日配额(credit)",
      numeric: true,
      headTitle: "1 credit = 十亿分之一本币",
      render: (k) => fmtQuota(k.daily_quota_credits),
    },
    {
      key: "budget",
      label: "请求预算(credit)",
      numeric: true,
      headTitle: "单请求成本上界:预检拒绝超预算请求,流式超限中断;0 = 不限",
      render: (k) => fmtQuota(k.max_request_cost_credits),
    },
    {
      key: "status",
      label: "状态",
      render: (k) => <StatusBadge meta={KEY_STATUS_META} value={keyStatusOf(k)} />,
    },
    {
      key: "allowed",
      label: "模型白名单",
      headTitle: "白名单外的别名请求将被拒绝(403);空 = 不限",
      render: (k) => {
        const models = k.allowed_models ?? [];
        if (models.length === 0) return <span className="text-muted-foreground">不限</span>;
        const text = models.join(", ");
        return (
          <span title={text} className="font-mono">
            {text.length > 24 ? `${text.slice(0, 22)}…` : text}
          </span>
        );
      },
    },
    { key: "expires", label: "过期", render: (k) => fmtExpires(k.expires_at) },
    {
      key: "actions",
      label: <span className="sr-only">操作</span>,
      actions: true,
      render: (k, mobile) => (
        <>
          <Button variant="ghost" size={mobile ? "sm" : "xs"} onClick={() => openEdit(k)}>
            编辑
          </Button>
          {k.status !== "revoked" && (
            <Button
              variant="ghost"
              size={mobile ? "sm" : "xs"}
              onClick={() => void toggleDisabled(k)}
            >
              {k.disabled ? "启用" : "停用"}
            </Button>
          )}
          <Button
            variant="ghost-destructive"
            size={mobile ? "sm" : "xs"}
            onClick={() => {
              if (k.prefix) setRevokeTarget(k);
            }}
          >
            吊销
          </Button>
        </>
      ),
    },
  ];

  const submitKey = async () => {
    if (!tenant) {
      setActionErr("请选择租户");
      return;
    }
    setBusy(true);
    try {
      const r = await api.createKey(tenant, name, rpm, {
        tpm_limit: tpm,
        daily_quota_credits: quota,
        max_request_cost_credits: budget,
        // 留空表示不限；填写后按行设置白名单。
        ...(textToAllowlist(allowed).length > 0
          ? { allowed_models: textToAllowlist(allowed) }
          : {}),
        ...(expires ? { expires_at: new Date(expires).toISOString() } : {}),
      });
      setIssued({ key: r.key, id: r.id });
      setActionErr("");
      setName("");
      // 重置表单，避免沿用上一把 key 的过期时间。
      setExpires("");
      setTpm(0);
      setQuota(0);
      setBudget(0);
      setAllowed("");
      refresh();
    } catch (e2) {
      setActionErr(errorMessage(e2));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="space-y-4">
      {/* datetime-local 控件与快捷按钮需要较宽布局。 */}
      <Card className="p-4">
        <form
          className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4"
          onSubmit={(e) => {
            e.preventDefault();
            void submitKey();
          }}
        >
          <FormRow label="租户" htmlFor="key-tenant">
            <Select value={tenant} onValueChange={setTenant}>
              <SelectTrigger id="key-tenant" className="w-full" aria-label="选择租户">
                <SelectValue placeholder="选择租户" />
              </SelectTrigger>
              <SelectContent>
                {tenants.map((t) =>
                  t.name ? (
                    <SelectItem key={t.name} value={t.name}>
                      {t.name}
                    </SelectItem>
                  ) : null,
                )}
              </SelectContent>
            </Select>
          </FormRow>
          <FormRow label="key 名称" htmlFor="key-name">
            <Input
              id="key-name"
              placeholder="key 名称"
              value={name}
              onChange={(e) => setName(e.target.value)}
              required
            />
          </FormRow>
          <FormRow label="RPM(每分钟请求数)" htmlFor="key-rpm">
            <Input
              id="key-rpm"
              type="number"
              value={rpm}
              onChange={(e) => setRpm(Number(e.target.value))}
            />
          </FormRow>
          <FormRow label="TPM(每分钟 Tokens 数)" htmlFor="key-tpm">
            <Input
              id="key-tpm"
              type="number"
              value={tpm}
              onChange={(e) => setTpm(Number(e.target.value))}
            />
          </FormRow>
          <FormRow label="日配额(credit)" htmlFor="key-quota">
            <Input
              id="key-quota"
              type="number"
              value={quota}
              onChange={(e) => setQuota(Number(e.target.value))}
            />
          </FormRow>
          <FormRow label="请求预算(credit)" htmlFor="key-budget">
            <Input
              id="key-budget"
              type="number"
              value={budget}
              onChange={(e) => setBudget(Number(e.target.value))}
            />
          </FormRow>
          <FormRow label="过期时刻(本地时间)" htmlFor="key-expires">
            <>
              <Input
                id="key-expires"
                type="datetime-local"
                value={expires}
                onChange={(e) => setExpires(e.target.value)}
              />
              <QuickExpires onPick={setExpires} />
            </>
          </FormRow>
          <FormRow
            label="模型白名单(每行一个别名)"
            htmlFor="key-allowed"
            className="lg:col-span-2 xl:col-span-1"
          >
            <Textarea
              id="key-allowed"
              rows={2}
              placeholder={"留空 = 不限\nm-flash\nm-pro"}
              value={allowed}
              onChange={(e) => setAllowed(e.target.value)}
            />
          </FormRow>
          <div className="flex items-end sm:col-span-2 lg:col-span-3 xl:col-span-4">
            <Button type="submit" disabled={busy} className="w-full sm:w-auto">
              {busy ? "签发中…" : "签发"}
            </Button>
          </div>
        </form>
      </Card>
      <p className="text-xs text-muted-foreground">
        RPM/TPM 与日配额填 0 表示不限制;请求预算填 0 表示不限(超预算的请求会被拒绝或中断流式);
        过期时刻留空表示永不过期;模型白名单留空表示不限,白名单外的别名请求将被拒绝(403);1 credit =
        十亿分之一本币。
      </p>
      {/* 错误与明文 key 分开显示，避免误复制。加载错误与操作错误双车道分列。 */}
      {err && <ErrorAlert text={`加载失败:${err}`} />}
      {actionErr && <ErrorAlert text={`操作失败:${actionErr}`} />}
      {issued && (
        <NoticeBanner>
          <div className="space-y-1.5">
            <div>
              明文仅此一次: <code className="break-all font-mono">{issued.key}</code>
            </div>
            <div className="flex flex-wrap items-center gap-2">
              <span>
                Key ID: <code className="break-all font-mono">{issued.id}</code>
              </span>
              <CopyButton value={issued.id} label="复制 Key ID" size="xs" variant="outline" />
            </div>
            {/* 平台绑定使用 Key ID；明文 key 仅用于请求鉴权。 */}
            <p className="text-xs">锦官绑定填写 Key ID(不是明文密钥);明文仅用于调用方请求鉴权。</p>
          </div>
        </NoticeBanner>
      )}
      <DataList
        columns={columns}
        rows={keys}
        rowKey={(k) => k.id ?? k.prefix ?? ""}
        empty="暂无密钥"
        emptyIcon={KeyRound}
        loading={!loaded}
        skeletonRows={2}
      />

      <AlertDialog
        open={editTarget !== null}
        onOpenChange={(o) => {
          if (!o) setEditTarget(null);
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>调整限额 — {editTarget?.prefix}</AlertDialogTitle>
            <AlertDialogDescription>
              局部生效:保存后下一请求即用新限额;过期时刻清空 = 永不过期。
            </AlertDialogDescription>
          </AlertDialogHeader>
          {/* 弹窗只渲染操作车道:页面级加载错误不该在编辑弹窗里出现。 */}
          {actionErr && <ErrorAlert text={`操作失败:${actionErr}`} />}
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <FormRow label="RPM(每分钟请求数)" htmlFor="edit-rpm">
              <Input
                id="edit-rpm"
                type="number"
                value={editForm.rpm}
                onChange={(e) => setEditForm({ ...editForm, rpm: Number(e.target.value) })}
              />
            </FormRow>
            <FormRow label="TPM(每分钟 Tokens 数)" htmlFor="edit-tpm">
              <Input
                id="edit-tpm"
                type="number"
                value={editForm.tpm}
                onChange={(e) => setEditForm({ ...editForm, tpm: Number(e.target.value) })}
              />
            </FormRow>
            <FormRow label="日配额(credit)" htmlFor="edit-quota">
              <Input
                id="edit-quota"
                type="number"
                value={editForm.quota}
                onChange={(e) => setEditForm({ ...editForm, quota: Number(e.target.value) })}
              />
            </FormRow>
            <FormRow label="请求预算(credit)" htmlFor="edit-budget">
              <Input
                id="edit-budget"
                type="number"
                value={editForm.budget}
                onChange={(e) => setEditForm({ ...editForm, budget: Number(e.target.value) })}
              />
            </FormRow>
            <FormRow label="过期时刻(本地时间)" htmlFor="edit-expires">
              <>
                <Input
                  id="edit-expires"
                  type="datetime-local"
                  value={editForm.expires}
                  onChange={(e) => setEditForm({ ...editForm, expires: e.target.value })}
                />
                <QuickExpires onPick={(v) => setEditForm({ ...editForm, expires: v })} />
              </>
            </FormRow>
            <FormRow label="模型白名单(每行一个别名)" htmlFor="edit-allowed">
              <Textarea
                id="edit-allowed"
                rows={2}
                placeholder={"清空 = 不限\nm-flash\nm-pro"}
                value={editForm.allowed}
                onChange={(e) => setEditForm({ ...editForm, allowed: e.target.value })}
              />
            </FormRow>
          </div>
          <p className="text-xs text-muted-foreground">
            RPM/TPM 与日配额、请求预算填 0 表示不限制;过期时刻清空 = 永不过期;白名单保存即整体设定,
            清空 = 恢复不限。
          </p>
          <AlertDialogFooter>
            <AlertDialogCancel>取消</AlertDialogCancel>
            <AlertDialogAction
              disabled={busy}
              onClick={(e) => {
                // 失败时保留弹窗供修改；成功后由 saveEdit 关闭。
                e.preventDefault();
                void saveEdit();
              }}
            >
              {busy ? "保存中…" : "保存"}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <AlertDialog
        open={revokeTarget !== null}
        onOpenChange={(o) => {
          if (!o) setRevokeTarget(null);
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>吊销密钥</AlertDialogTitle>
            <AlertDialogDescription>
              {revokeTarget ? `确认吊销 ${revokeTarget.prefix} ?吊销后该 key 立即不可用。` : ""}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>取消</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              onClick={() => {
                if (!revokeTarget?.prefix) return;
                void revoke(revokeTarget.prefix);
              }}
            >
              吊销
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
