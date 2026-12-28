// 总览展示按日用量、成本和语义缓存统计,以及告警通道投递失败的显著警示。
import { useEffect, useState } from "react";
import { Bar, BarChart, CartesianGrid, ResponsiveContainer, Tooltip, XAxis, YAxis } from "recharts";
import { api, type AlertDeliveryStatus, type CacheStats, type UsagePoint } from "../lib/api";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "../components/ui/card";
import { ErrorAlert } from "../components/error-alert";
import { EmptyState } from "../components/empty-state";
import { NoticeBanner } from "../components/notice-banner";
import { Skeleton } from "../components/ui/skeleton";
import { StatCard } from "../components/stat-card";
import { formatNumber } from "../lib/datetime";
import { fmtCredits, errorMessage } from "../lib/utils";

export default function Overview() {
  const [points, setPoints] = useState<UsagePoint[]>([]);
  const [stats, setStats] = useState<CacheStats | null>(null);
  const [delivery, setDelivery] = useState<AlertDeliveryStatus | null>(null);
  const [err, setErr] = useState("");
  // 加载期间与零数据状态分开显示。
  const [loaded, setLoaded] = useState(false);

  useEffect(() => {
    // 三路读取各自 cancelled 守卫:卸载/StrictMode 双挂载后不回写状态。
    let cancelled = false;
    api
      .usage({ group_by: "day" })
      .then((r) => {
        if (!cancelled) setPoints(r.points);
      })
      .catch((e) => {
        if (!cancelled) setErr(errorMessage(e));
      })
      .finally(() => {
        if (!cancelled) setLoaded(true);
      });
    api
      .cacheStats()
      .then((s) => {
        if (!cancelled) setStats(s);
      })
      .catch(() => {
        if (!cancelled) setStats(null);
      });
    // 投递状态加载失败静默降级(横幅是辅助面,不为它挡总览)
    api
      .alertDeliveryStatus()
      .then((s) => {
        if (!cancelled) setDelivery(s);
      })
      .catch(() => {
        if (!cancelled) setDelivery(null);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  return (
    <div className="space-y-4">
      {/* 通道挂了不能再用通道自报:投递失败只在此落库可见,恢复后自动消失 */}
      {delivery?.configured && delivery.failing && (
        <NoticeBanner role="alert">
          告警通知发送失败({delivery.failure_count} 次,最近 {delivery.last_failure_at}):
          {delivery.last_summary}
          {delivery.last_error ? ` · 错误归类 ${delivery.last_error}` : ""}
          。恢复后此提示自动消失;失败期间的告警不会补发。
        </NoticeBanner>
      )}
      <div className="grid gap-4 sm:grid-cols-3">
        <StatCard
          label="语义缓存条目"
          value={stats?.enabled ? formatNumber(stats.entries) : "未启用"}
        />
        <StatCard label="缓存累计命中" value={stats?.enabled ? formatNumber(stats.hits) : "—"} />
        {/* 相似度阈值是 0 到 1 的小数，不按数量格式化。 */}
        <StatCard label="缓存相似度阈值" value={stats?.enabled ? String(stats.threshold) : "—"} />
      </div>
      <Card>
        <CardHeader>
          <CardTitle>按日用量</CardTitle>
          <CardDescription>请求数与成本;成本 1 credit = 十亿分之一本币</CardDescription>
        </CardHeader>
        <CardContent>
          {/* usage 失败只作废图表区(对齐 Runtime 页口径:整页报废仅当主数据全缺):
              StatCard 行与投递横幅照常,通道故障自报的唯一可见点不因用量接口失败而消失。 */}
          {err ? (
            <ErrorAlert text={`按日用量加载失败:${err}`} />
          ) : !loaded ? (
            <Skeleton className="h-48 w-full sm:h-64" />
          ) : points.length === 0 ? (
            <EmptyState>暂无用量数据</EmptyState>
          ) : (
            <div className="h-48 sm:h-64">
              <ResponsiveContainer width="100%" height="100%">
                <BarChart data={points}>
                  <CartesianGrid strokeDasharray="3 3" stroke="var(--color-border)" />
                  <XAxis
                    dataKey="dim"
                    stroke="var(--color-border)"
                    tick={{ fill: "var(--color-muted-foreground)" }}
                  />
                  <YAxis
                    stroke="var(--color-border)"
                    tick={{ fill: "var(--color-muted-foreground)" }}
                    tickFormatter={(v) => fmtCredits(Number(v))}
                  />
                  <Tooltip
                    cursor={{ fill: "var(--color-accent)" }}
                    formatter={(v, name) =>
                      // 请求数使用千分位；成本使用 credit 缩写。
                      name === "请求数" ? formatNumber(Number(v)) : fmtCredits(Number(v))
                    }
                    contentStyle={{
                      backgroundColor: "var(--color-popover)",
                      border: "1px solid var(--color-border)",
                      borderRadius: 8,
                      color: "var(--color-foreground)",
                    }}
                    labelStyle={{ color: "var(--color-muted-foreground)" }}
                    itemStyle={{ color: "var(--color-foreground)" }}
                  />
                  <Bar dataKey="requests" name="请求数" fill="var(--color-primary)" />
                  <Bar
                    dataKey="cost_credits"
                    name="成本(credit)"
                    fill="var(--color-chart-series-2)"
                  />
                </BarChart>
              </ResponsiveContainer>
            </div>
          )}
        </CardContent>
      </Card>
    </div>
  );
}
