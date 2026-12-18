import { useCallback, useEffect, useRef, useState } from "react";
import { RefreshCw } from "lucide-react";

import { api, type QuotasResponse } from "../lib/api";
import { Badge } from "../components/ui/badge";
import { Button } from "../components/ui/button";
import { CardTitle } from "../components/ui/card";
import { DataList, type DataCol } from "../components/data-list";
import { EmptyState } from "../components/empty-state";
import { ErrorAlert } from "../components/error-alert";
import { Skeleton } from "../components/ui/skeleton";
import { formatDateTime, formatNumber } from "../lib/datetime";
import { errorMessage } from "../lib/utils";

type QuotaProvider = QuotasResponse["providers"][number];
type QuotaWindow = QuotaProvider["members"][number]["windows"][number];
type QuotaWindowRow = {
  memberID: string;
  window: QuotaWindow;
};

const PROVIDER_LABELS: Record<string, string> = {
  "claude-oauth": "Claude OAuth",
  "glm-plan": "GLM 计划",
  "minimax-plan": "MiniMax Token Plan",
  "mimo-plan": "MiMo Token Plan",
  "opencode-go": "OpenCode Go",
  "volc-ark": "火山方舟 Ark",
};

const WINDOW_LABELS: Record<string, string> = {
  "5h": "5 小时",
  "7d": "7 天",
  daily: "日额度",
  weekly: "周额度",
  monthly: "月额度",
  "mcp-monthly": "MCP 月额度",
  plan: "套餐周期",
};

const SOURCE_LABELS: Record<string, string> = {
  active: "主动查询",
  passive: "被动采集",
};

const columns: DataCol<QuotaWindowRow>[] = [
  {
    key: "member",
    label: "成员",
    primary: true,
    render: (row) => (row.memberID === "__account__" ? "账户级" : row.memberID),
  },
  {
    key: "freshness",
    label: "状态",
    secondary: true,
    render: (row) => (
      <Badge variant={row.window.stale ? "warning" : "success"}>
        {row.window.stale ? "陈旧" : "有效"}
      </Badge>
    ),
  },
  {
    key: "window",
    label: "窗口",
    render: (row) => WINDOW_LABELS[row.window.kind] ?? row.window.kind,
  },
  {
    key: "remaining",
    label: "剩余",
    numeric: true,
    render: (row) => `${formatNumber(row.window.remaining_percent)}% 剩余`,
  },
  {
    key: "reset",
    label: "重置时刻",
    render: (row) => (row.window.reset_at ? formatDateTime(row.window.reset_at) : "不可用"),
  },
  {
    key: "observed",
    label: "观测时刻",
    render: (row) => formatDateTime(row.window.observed_at),
  },
  {
    key: "source",
    label: "采集方式",
    render: (row) => SOURCE_LABELS[row.window.source] ?? row.window.source,
  },
];

function providerLabel(kind: string): string {
  return PROVIDER_LABELS[kind] ?? kind;
}

function rowsFor(provider: QuotaProvider): QuotaWindowRow[] {
  return provider.members.flatMap((member) =>
    member.windows.map((window) => ({ memberID: member.member_id, window })),
  );
}

type QuotaSnapshotRead = {
  data: QuotasResponse | null;
  error: string;
};

async function readQuotaSnapshot(): Promise<QuotaSnapshotRead> {
  try {
    return { data: await api.quotas(), error: "" };
  } catch (error) {
    return { data: null, error: errorMessage(error) };
  }
}

export default function Quotas() {
  const [data, setData] = useState<QuotasResponse | null>(null);
  const [error, setError] = useState("");
  const [loaded, setLoaded] = useState(false);
  const [reading, setReading] = useState(true);
  const initialRead = useRef<Promise<QuotaSnapshotRead> | null>(null);

  const applySnapshot = useCallback(({ data: snapshot, error: message }: QuotaSnapshotRead) => {
    if (snapshot) setData(snapshot);
    setError(message);
    setLoaded(true);
    setReading(false);
  }, []);

  const reload = useCallback(async () => {
    setReading(true);
    applySnapshot(await readQuotaSnapshot());
  }, [applySnapshot]);

  useEffect(() => {
    let active = true;
    initialRead.current ??= readQuotaSnapshot();
    void initialRead.current.then((result) => {
      if (active) applySnapshot(result);
    });
    return () => {
      active = false;
    };
  }, [applySnapshot]);

  const providers = [...(data?.providers ?? [])].sort((a, b) => a.name.localeCompare(b.name));

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <CardTitle as="h2">套餐额度</CardTitle>
        <Button variant="outline" onClick={() => void reload()} disabled={reading}>
          <RefreshCw aria-hidden />
          {reading ? "读取中…" : data ? "重新读取" : "重试"}
        </Button>
      </div>

      {error && <ErrorAlert text={`读取失败：${error}`} />}

      {!loaded ? (
        <div role="status" aria-label="正在读取套餐额度" className="space-y-2">
          <Skeleton className="h-12 w-full" />
          <Skeleton className="h-12 w-full" />
          <Skeleton className="h-12 w-full" />
        </div>
      ) : !data ? null : providers.length === 0 ? (
        <EmptyState>尚未声明套餐额度来源</EmptyState>
      ) : (
        <div className="space-y-6">
          {providers.map((provider, index) => {
            const rows = rowsFor(provider);
            const titleID = `quota-provider-${index}`;
            return (
              <section key={provider.name} aria-labelledby={titleID} className="space-y-3">
                <div>
                  <CardTitle as="h3" id={titleID}>
                    {provider.name}
                  </CardTitle>
                  <p className="mt-1 text-sm text-muted-foreground">
                    额度源：{providerLabel(provider.kind)}
                  </p>
                </div>
                {rows.length === 0 ? (
                  <EmptyState>该渠道尚无已保存的额度观测</EmptyState>
                ) : (
                  <DataList
                    tableClassName="min-w-[920px]"
                    columns={columns}
                    rows={rows}
                    rowKey={(row) => `${row.memberID}:${row.window.kind}`}
                    empty="该渠道尚无已保存的额度观测"
                  />
                )}
              </section>
            );
          })}
        </div>
      )}
    </div>
  );
}
