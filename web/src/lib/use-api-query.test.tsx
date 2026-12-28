// useApiQuery 守卫语义:正常/错误/重取/过期响应丢弃/StrictMode 双挂载。
import { StrictMode } from "react";
import { act, cleanup, render, renderHook, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { useApiQuery } from "./use-api-query";

afterEach(cleanup);

function deferred<T>() {
  let resolve!: (v: T) => void;
  const promise = new Promise<T>((res) => {
    resolve = res;
  });
  return { promise, resolve };
}

describe("useApiQuery", () => {
  it("正常加载:data 与 loaded 落位,错误为空", async () => {
    const fetcher = vi.fn().mockResolvedValue("payload");
    const { result } = renderHook(() => useApiQuery(fetcher));
    expect(result.current.loaded).toBe(false);
    await waitFor(() => expect(result.current.loaded).toBe(true));
    expect(result.current.data).toBe("payload");
    expect(result.current.err).toBe("");
  });

  it("加载失败:err 承载文案,data 保持 null,loaded 落位", async () => {
    const fetcher = vi.fn().mockRejectedValue(new Error("boom"));
    const { result } = renderHook(() => useApiQuery(fetcher));
    await waitFor(() => expect(result.current.loaded).toBe(true));
    expect(result.current.data).toBeNull();
    expect(result.current.err).toBe("boom");
  });

  it("reload 触发重取并更新数据", async () => {
    const fetcher = vi.fn().mockResolvedValueOnce("first").mockResolvedValueOnce("second");
    const { result } = renderHook(() => useApiQuery(fetcher));
    await waitFor(() => expect(result.current.data).toBe("first"));
    act(() => {
      result.current.reload();
    });
    await waitFor(() => expect(result.current.data).toBe("second"));
    expect(fetcher).toHaveBeenCalledTimes(2);
  });

  it("过期响应不覆盖新数据:reload 后仍挂着的旧请求晚到即丢弃", async () => {
    // 对应真实场景:吊销/启停连发后,慢的旧列表响应不得回写覆盖新数据。
    const slow = deferred<string>();
    const fast = deferred<string>();
    const fetcher = vi
      .fn()
      .mockImplementationOnce(() => slow.promise)
      .mockImplementationOnce(() => fast.promise);
    const { result } = renderHook(() => useApiQuery(fetcher));
    act(() => {
      result.current.reload();
    });
    // 新请求先落地
    act(() => {
      fast.resolve("new");
    });
    await waitFor(() => expect(result.current.data).toBe("new"));
    // 旧请求迟到:序号已过期,不得回写
    await act(async () => {
      slow.resolve("stale");
      await Promise.resolve();
    });
    expect(result.current.data).toBe("new");
    expect(result.current.err).toBe("");
  });

  it("StrictMode 双挂载不炸:effect 双跑的首次请求被守卫丢弃,最终状态唯一", async () => {
    let calls = 0;
    const fetcher = vi.fn<() => Promise<string>>().mockImplementation(() => {
      calls += 1;
      return Promise.resolve(`v${calls}`);
    });
    // renderHook 不触发 StrictMode 重挂载,须以真实 render + StrictMode 边界复现双挂载形态。
    function Harness() {
      const q = useApiQuery(fetcher);
      return <div>{`${q.loaded}|${q.data ?? "null"}|${q.err}`}</div>;
    }
    render(
      <StrictMode>
        <Harness />
      </StrictMode>,
    );
    // 开发期 StrictMode 下 effect 双跑(请求发两次是已知代价);守卫保证只认第二次的结果。
    await waitFor(() => expect(screen.getByText("true|v2|")).toBeTruthy());
    expect(fetcher).toHaveBeenCalledTimes(2);
  });
});
