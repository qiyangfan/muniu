import ImagePricing from "./ImagePricing";
// 价目管理:在线改价(动态价目,metering.md「动态价目」)——列表/编辑/撤销覆盖。
// 价目为运营态数据:改价即时生效零重启;静态配置价的行经编辑即建 DB 覆盖。
import { useCallback, useState } from "react";
import { Plus, X } from "lucide-react";
import { errorMessage } from "../lib/utils";
import { useApiQuery, useManaged } from "../lib/use-api-query";
import { api, type PricingEntry } from "../lib/api";
import { Button } from "../components/ui/button";
import { Input } from "../components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "../components/ui/select";
import { StatusBadge } from "../components/status-badge";
import { Card } from "../components/ui/card";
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
import { DataList, type DataCol } from "../components/data-list";
import { FormRow } from "../components/form-row";
import { formatDateTime } from "../lib/datetime";

const EMPTY: PricingEntry = {
  currency: "CNY",
  input: "",
  cached_input: "",
  vision_input: "",
  output: "",
  timezone: "UTC",
  time_windows: [],
};

// 时区选项:后端仅接受 UTC 或 ±HH:MM 固定偏移(不引 tzdata,IANA 名如 Asia/Shanghai 会被拒;
// 有夏令时的时区须按区间换算为固定偏移),label 以北京时间等惯用称呼辅助理解
const TIMEZONES: { value: string; label: string }[] = [
  { value: "UTC", label: "UTC(协调世界时)" },
  { value: "+08:00", label: "UTC+08:00(北京时间)" },
  { value: "+09:00", label: "UTC+09:00(东京/首尔)" },
  { value: "+07:00", label: "UTC+07:00(曼谷/雅加达)" },
  { value: "+05:30", label: "UTC+05:30(印度)" },
  { value: "+00:00", label: "UTC+00:00(伦敦冬令/GMT)" },
  { value: "-05:00", label: "UTC-05:00(美东标准)" },
  { value: "-08:00", label: "UTC-08:00(美西标准)" },
];

// 时段窗结构化编辑:一行 = 开始 + 结束 + 倍率,提交时拼成后端「HH:MM-HH:MM 倍率」格式。
// 结束为 00:00 与后端「24:00=当日末」同义(跨午夜判定 start>end,0000 < start 即到当日末)。
type WinRow = { start: string; end: string; mult: string };

function windowsToRows(wins: PricingEntry["time_windows"]): WinRow[] {
  return (wins ?? []).map((w) => {
    const [start, end] = (w.window ?? "").split("-");
    return { start: start ?? "", end: end ?? "", mult: w.multiplier ?? "" };
  });
}

// 后端倍率契约:最多 4 位小数,取值 (0,10];开始=结束为空窗,拒绝
function rowsToWindows(rows: WinRow[]): { windows: PricingEntry["time_windows"]; error: string } {
  const windows: PricingEntry["time_windows"] = [];
  for (const r of rows) {
    if (!r.start && !r.end && !r.mult) continue; // 整行留空 = 未使用的行,跳过
    if (!r.start || !r.end || !r.mult)
      return { windows: [], error: "时段窗每行的开始、结束、倍率都须填写完整" };
    if (r.start === r.end) return { windows: [], error: "时段窗的开始与结束不能相同" };
    if (!/^\d+(\.\d{1,4})?$/.test(r.mult) || Number(r.mult) <= 0 || Number(r.mult) > 10)
      return { windows: [], error: "倍率须为大于 0 且不超过 10 的数字,最多 4 位小数" };
    windows.push({ window: `${r.start}-${r.end}`, multiplier: r.mult });
  }
  return { windows, error: "" };
}

export default function Pricing() {
  // 列表读取走 useApiQuery 单源:loaded/加载错误由 hook 承载,页面不再自造状态机。
  const fetchList = useCallback(() => api.listPricing().then((r) => r.pricing), []);
  const list = useApiQuery(fetchList);
  const entries = list.data ?? [];
  // err 只承载保存/撤销等操作与表单校验错误;列表加载错误归 list.err,两条车道不混写。
  const [err, setErr] = useState("");
  const [editing, setEditing] = useState<string | null>(null); // 正在编辑的 alias(null=列表态)
  const [form, setForm] = useState<PricingEntry>(EMPTY);
  const [winRows, setWinRows] = useState<WinRow[]>([]);
  const [busy, setBusy] = useState(false); // 保存防重复
  const [removeTarget, setRemoveTarget] = useState<string | null>(null);
  // managed 判定单源走 useManaged(只认 managed 布尔字段,禁比 mode)。
  const managed = useManaged();

  const startEdit = (e: PricingEntry) => {
    setEditing(e.alias ?? "");
    setForm({ ...e, time_windows: e.time_windows ?? [] });
    setWinRows(windowsToRows(e.time_windows));
  };
  const startNew = () => {
    setEditing("");
    setForm({ ...EMPTY });
    setWinRows([]);
  };

  const save = async () => {
    const alias = (editing ?? "").trim();
    if (!alias) {
      setErr("模型别名必填");
      return;
    }
    const { windows, error } = rowsToWindows(winRows);
    if (error) {
      setErr(error);
      return;
    }
    setBusy(true);
    try {
      await api.putPricing(alias, {
        currency: form.currency ?? "CNY",
        input: form.input ?? "",
        cached_input: form.cached_input ?? "",
        vision_input: form.vision_input ?? "",
        output: form.output ?? "",
        timezone: form.timezone ?? "UTC",
        time_windows: windows,
      });
      setEditing(null);
      setErr("");
      list.reload();
    } catch (e2) {
      setErr(errorMessage(e2));
    } finally {
      setBusy(false);
    }
  };

  const remove = async (alias: string) => {
    try {
      await api.deletePricing(alias);
      setErr("");
      list.reload();
    } catch (e2) {
      setErr(errorMessage(e2));
    }
  };

  // 单价单位随币种标注(后端契约:十进制小数,元|美元 / 百万 Tokens)
  const unit = form.currency === "USD" ? "美元" : "元";
  // 当前时区不在候选列表时仍追加显示，避免编辑时丢失原值。
  const tzValue = form.timezone ?? "UTC";
  const tzOptions = TIMEZONES.some((t) => t.value === tzValue)
    ? TIMEZONES
    : [{ value: tzValue, label: tzValue }, ...TIMEZONES];

  const columns: DataCol<PricingEntry>[] = [
    {
      key: "alias",
      label: "别名",
      primary: true,
      render: (p) => <span className="font-mono break-all">{p.alias}</span>,
    },
    {
      key: "source",
      label: "来源",
      secondary: true,
      render: (p) => (
        /* 未知来源按静态配置价显示。 */
        <StatusBadge
          meta={{ db: { label: "运行态", variant: "success" } }}
          value={p.source}
          fallbackLabel="静态配置价"
          fallbackVariant="secondary"
        />
      ),
    },
    { key: "currency", label: "币种", render: (p) => p.currency },
    {
      key: "input",
      label: "输入价",
      numeric: true,
      headTitle: "单价:本币 / 百万 Tokens",
      cellClassName: "font-mono",
      valueClassName: "font-mono",
      render: (p) => p.input,
    },
    {
      key: "cached",
      label: "缓存命中价",
      numeric: true,
      headTitle: "单价:本币 / 百万 Tokens",
      cellClassName: "font-mono",
      valueClassName: "font-mono",
      render: (p) => p.cached_input || <span className="text-muted-foreground">=输入</span>,
    },
    {
      key: "vision",
      label: "视觉输入价",
      numeric: true,
      headTitle: "单价:本币 / 百万 Tokens",
      cellClassName: "font-mono",
      valueClassName: "font-mono",
      render: (p) => p.vision_input || <span className="text-muted-foreground">=输入</span>,
    },
    {
      key: "output",
      label: "输出价",
      numeric: true,
      headTitle: "单价:本币 / 百万 Tokens",
      cellClassName: "font-mono",
      valueClassName: "font-mono",
      render: (p) => p.output,
    },
    {
      key: "windows",
      label: "时段窗",
      full: true,
      cellClassName: "font-mono text-xs",
      valueClassName: "font-mono text-xs",
      render: (p) =>
        (p.time_windows ?? []).length === 0 ? (
          <span className="text-muted-foreground">—</span>
        ) : (
          (p.time_windows ?? []).map((w, i) => (
            <div key={`${w.window}-${i}`}>
              {w.window} ×{w.multiplier}
            </div>
          ))
        ),
    },
    {
      key: "updated",
      label: "更新时间",
      full: true,
      cellClassName: "text-xs text-muted-foreground",
      valueClassName: "text-xs text-muted-foreground",
      render: (p) => formatDateTime(p.updated_at),
    },
    {
      key: "actions",
      label: <span className="sr-only">操作</span>,
      actions: true,
      render: (p, mobile) => {
        if (managed) return "只读";
        return (
          <>
            <Button
              variant="ghost"
              size={mobile ? "sm" : "xs"}
              onClick={() => p.alias && startEdit({ ...p, alias: p.alias })}
            >
              编辑
            </Button>
            {p.source === "db" && (
              <Button
                variant="ghost-destructive"
                size={mobile ? "sm" : "xs"}
                onClick={() => p.alias && setRemoveTarget(p.alias)}
              >
                撤销覆盖
              </Button>
            )}
          </>
        );
      },
    },
  ];

  if (editing !== null) {
    return (
      <div className="space-y-4">
        {err && <ErrorAlert text={`错误:${err}`} />}
        <Card>
          <form
            className="grid gap-4 p-4 text-sm"
            onSubmit={(e) => {
              e.preventDefault();
              void save();
            }}
          >
            <FormRow label="别名" htmlFor="pricing-alias">
              {/* 新增态须可输入别名(否则新增流程不可用);编辑已有行时锁定 */}
              <Input
                id="pricing-alias"
                value={editing}
                disabled={editing !== ""}
                placeholder="如 deepseek-chat"
                onChange={(e) => setEditing(e.target.value)}
              />
            </FormRow>
            <FormRow label="币种" htmlFor="pricing-currency" className="w-full sm:w-40">
              <Select
                value={form.currency}
                onValueChange={(v) => setForm({ ...form, currency: v as PricingEntry["currency"] })}
              >
                <SelectTrigger id="pricing-currency" className="w-full">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="CNY">CNY</SelectItem>
                  <SelectItem value="USD">USD</SelectItem>
                </SelectContent>
              </Select>
            </FormRow>
            {/* 单价单位 = 该行币种 / 百万 Tokens(后端 ParsePrice 契约),随币种切换 */}
            <div className="flex flex-wrap gap-2">
              <FormRow
                label={`输入价(${unit}/百万 Tokens)`}
                htmlFor="pricing-input"
                className="w-full sm:w-52"
              >
                <Input
                  id="pricing-input"
                  value={form.input ?? ""}
                  placeholder="0.44"
                  onChange={(e) => setForm({ ...form, input: e.target.value })}
                  required
                />
              </FormRow>
              <FormRow
                label={`缓存命中价(${unit}/百万 Tokens;空=同输入价)`}
                htmlFor="pricing-cached-input"
                className="w-full sm:w-52"
              >
                <Input
                  id="pricing-cached-input"
                  value={form.cached_input ?? ""}
                  placeholder="0.014"
                  onChange={(e) => setForm({ ...form, cached_input: e.target.value })}
                />
              </FormRow>
              <FormRow
                label={`视觉输入价(${unit}/百万 Tokens;空=同输入价)`}
                htmlFor="pricing-vision-input"
                className="w-full sm:w-52"
              >
                <Input
                  id="pricing-vision-input"
                  value={form.vision_input ?? ""}
                  placeholder="同输入价"
                  onChange={(e) => setForm({ ...form, vision_input: e.target.value })}
                />
              </FormRow>
            </div>
            <div className="flex flex-wrap gap-2">
              <FormRow
                label={`输出价(${unit}/百万 Tokens)`}
                htmlFor="pricing-output"
                className="w-full sm:w-52"
              >
                <Input
                  id="pricing-output"
                  value={form.output ?? ""}
                  placeholder="1.32"
                  onChange={(e) => setForm({ ...form, output: e.target.value })}
                  required
                />
              </FormRow>
              <FormRow label="时段统计时区" htmlFor="pricing-timezone" className="w-full sm:w-64">
                <Select value={tzValue} onValueChange={(v) => setForm({ ...form, timezone: v })}>
                  <SelectTrigger id="pricing-timezone" className="w-full">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {tzOptions.map((t) => (
                      <SelectItem key={t.value} value={t.value}>
                        {t.label}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </FormRow>
            </div>
            {/* 时段窗为多控件组合行,各自 aria-label 关联,无单一 htmlFor 目标 */}
            <FormRow label="时段窗(按上述时区判定)">
              <div className="space-y-2">
                {winRows.map((row, i) => (
                  /* 移动端两列网格(开始|结束 / 倍率|删除),sm+ 恢复单行内联 */
                  <div
                    key={i}
                    className="grid grid-cols-2 items-center gap-2 sm:flex sm:flex-wrap sm:items-center"
                  >
                    <Input
                      type="time"
                      aria-label="开始时刻"
                      value={row.start}
                      onChange={(e) =>
                        setWinRows(
                          winRows.map((r, j) => (j === i ? { ...r, start: e.target.value } : r)),
                        )
                      }
                    />
                    <span className="hidden text-xs text-muted-foreground sm:inline">至</span>
                    <Input
                      type="time"
                      aria-label="结束时刻"
                      value={row.end}
                      onChange={(e) =>
                        setWinRows(
                          winRows.map((r, j) => (j === i ? { ...r, end: e.target.value } : r)),
                        )
                      }
                    />
                    <Input
                      type="number"
                      step="0.0001"
                      min="0"
                      max="10"
                      aria-label="计价倍率"
                      placeholder="0.5"
                      value={row.mult}
                      onChange={(e) =>
                        setWinRows(
                          winRows.map((r, j) => (j === i ? { ...r, mult: e.target.value } : r)),
                        )
                      }
                    />
                    <Button
                      type="button"
                      variant="ghost-destructive"
                      size="icon-sm"
                      aria-label="删除该时段"
                      className="justify-self-start sm:justify-self-auto"
                      onClick={() => setWinRows(winRows.filter((_, j) => j !== i))}
                    >
                      <X className="size-4" aria-hidden />
                    </Button>
                  </div>
                ))}
                <div>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() => setWinRows([...winRows, { start: "", end: "", mult: "" }])}
                  >
                    <Plus className="size-4" aria-hidden />
                    添加时段
                  </Button>
                </div>
                <p className="text-xs text-muted-foreground">
                  窗口内请求按倍率计价(0.5 = 半价),倍率最多 4 位小数;开始晚于结束 = 跨午夜 (如
                  16:30-00:30);结束填 00:00 表示到当日末。
                </p>
              </div>
            </FormRow>
            {/* 移动端主操作在上(flex-col-reverse),按钮整行可点 */}
            <div className="flex flex-col-reverse gap-2 sm:flex-row sm:justify-end">
              <Button
                type="button"
                variant="outline"
                className="w-full sm:w-auto"
                onClick={() => setEditing(null)}
              >
                取消
              </Button>
              <Button type="submit" disabled={busy} className="w-full sm:w-auto">
                {busy ? "保存中…" : "保存并生效"}
              </Button>
            </div>
          </form>
        </Card>
      </div>
    );
  }

  return (
    <div className="space-y-4">
      {err && <ErrorAlert text={`错误:${err}`} />}
      {list.err && <ErrorAlert text={`加载失败:${list.err}`} />}
      {managed && <NoticeBanner>managed 模式下价目由锦官统一下发，本地价目只读。</NoticeBanner>}
      {!managed && (
        <div className="flex sm:justify-end">
          <Button onClick={startNew} className="w-full sm:w-auto">
            新增价目
          </Button>
        </div>
      )}
      {/* loading 必须显式传递:加载完成前禁闪「暂无价目」空态(与 Providers 页同一纪律)。 */}
      <DataList
        columns={columns}
        rows={entries}
        rowKey={(p) => p.alias ?? ""}
        empty="暂无价目"
        loading={!list.loaded}
      />

      <ImagePricing readOnly={managed} />
      <AlertDialog
        open={removeTarget !== null}
        onOpenChange={(o) => {
          if (!o) setRemoveTarget(null);
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>撤销运行态覆盖</AlertDialogTitle>
            <AlertDialogDescription>
              {removeTarget
                ? `撤销 ${removeTarget} 的运行态覆盖?该别名暂无运行态价格,按配置文件中的静态价计费。`
                : ""}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>取消</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              onClick={() => {
                if (!removeTarget) return;
                void remove(removeTarget);
              }}
            >
              撤销覆盖
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
