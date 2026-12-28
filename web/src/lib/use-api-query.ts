// 单资源读取 hook 单源:加载/错误/数据/重取四件套 + 请求序号守卫。
// 动机:吊销/启停等操作连发时,慢的旧响应会晚于新响应返回,无守卫时旧数据覆盖新数据;
// 序号过期即丢弃。cancelled 兜住卸载与 StrictMode 双挂载(开发期 effect 双跑)。
// fetcher 须经调用方 useCallback 稳定:其闭包依赖变化即触发重取,本 hook 不做引用追踪。
import { useCallback, useEffect, useRef, useState } from "react";

import { api } from "./api";
import { errorMessage } from "./utils";

type ApiQuery<T> = {
  data: T | null;
  err: string;
  loaded: boolean;
  reload: () => void;
};

export function useApiQuery<T>(fetcher: () => Promise<T>): ApiQuery<T> {
  const [data, setData] = useState<T | null>(null);
  const [err, setErr] = useState("");
  const [loaded, setLoaded] = useState(false);
  const [tick, setTick] = useState(0);
  const seqRef = useRef(0);

  useEffect(() => {
    const seq = ++seqRef.current;
    let cancelled = false;
    fetcher()
      .then((d) => {
        if (cancelled || seq !== seqRef.current) return;
        setData(d);
        setErr("");
        setLoaded(true);
      })
      .catch((e: unknown) => {
        if (cancelled || seq !== seqRef.current) return;
        setErr(errorMessage(e));
        setLoaded(true);
      });
    return () => {
      cancelled = true;
    };
  }, [fetcher, tick]);

  const reload = useCallback(() => setTick((n) => n + 1), []);

  return { data, err, loaded, reload };
}

/** managed 判定单源:只认 RuntimeStatusResponse.managed 布尔字段,禁止再拿同响应的 mode
 *  字段做二次判定(两字段并行比较是双源漂移隐患);读取失败按非 managed 处理。 */
export function useManaged(): boolean {
  const fetcher = useCallback(() => api.runtimeStatus().then((s) => s.managed), []);
  const { data } = useApiQuery(fetcher);
  return data ?? false;
}
