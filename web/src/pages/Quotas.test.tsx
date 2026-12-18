import { StrictMode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";

import Quotas from "./Quotas";
import { api, type QuotasResponse } from "../lib/api";
import { formatDateTime } from "../lib/datetime";

vi.mock("../lib/api", () => ({
  api: {
    quotas: vi.fn(),
  },
}));

beforeEach(() => {
  vi.resetAllMocks();
});

const overview = (): QuotasResponse => ({
  providers: [
    {
      name: "ark-main",
      kind: "volc-ark",
      members: [
        {
          member_id: "__account__",
          windows: [
            {
              kind: "daily",
              remaining_percent: 63.5,
              reset_at: "2026-12-18T00:00:00Z",
              observed_at: "2020-01-02T03:04:05Z",
              source: "active",
              stale: false,
            },
            {
              kind: "new-window",
              remaining_percent: 0,
              observed_at: "2020-01-02T03:04:05Z",
              source: "vendor-push",
              stale: true,
            },
          ],
        },
      ],
    },
  ],
});

function renderPage(response: QuotasResponse) {
  vi.mocked(api.quotas).mockResolvedValue(response);
  render(<Quotas />);
}

describe("套餐额度页", () => {
  it("关联渠道、成员和窗口并显示剩余值、时间与采集方式", async () => {
    renderPage(overview());
    await screen.findByRole("heading", { name: /ark-main/ });

    expect(screen.getAllByText("账户级").length).toBeGreaterThan(0);
    expect(screen.getAllByText("日额度").length).toBeGreaterThan(0);
    expect(screen.getAllByText("63.5% 剩余").length).toBeGreaterThan(0);
    expect(screen.getAllByText(formatDateTime("2026-12-18T00:00:00Z")).length).toBeGreaterThan(0);
    expect(screen.getAllByText(formatDateTime("2020-01-02T03:04:05Z")).length).toBeGreaterThan(0);
    expect(screen.getAllByText("主动查询").length).toBeGreaterThan(0);
    expect(screen.getAllByText("不可用").length).toBeGreaterThan(0);
  });

  it("账户级、未知枚举和陈旧状态保留原值且不重算", async () => {
    renderPage(overview());
    await screen.findByRole("heading", { name: /ark-main/ });

    expect(screen.getAllByText(/额度源：火山方舟 Ark/).length).toBeGreaterThan(0);
    expect(screen.getAllByText("new-window").length).toBeGreaterThan(0);
    expect(screen.getAllByText("vendor-push").length).toBeGreaterThan(0);
    expect(screen.getAllByText("0% 剩余").length).toBeGreaterThan(0);
    expect(screen.getAllByText("有效").length).toBeGreaterThan(0);
    expect(screen.getAllByText("陈旧").length).toBeGreaterThan(0);
  });

  it("没有声明额度来源时显示专属空态", async () => {
    renderPage({ providers: [] });
    expect(await screen.findByText("尚未声明套餐额度来源")).toBeTruthy();
  });

  it("已声明来源但没有窗口观测时保留渠道并说明尚无观测", async () => {
    renderPage({ providers: [{ name: "glm", kind: "glm-plan", members: [] }] });
    await screen.findByRole("heading", { name: /glm/ });
    expect(screen.getAllByText("该渠道尚无已保存的额度观测").length).toBeGreaterThan(0);
  });

  it("首次读取期间显示加载状态", async () => {
    let finish!: (response: QuotasResponse) => void;
    vi.mocked(api.quotas).mockImplementation(
      () =>
        new Promise((resolve) => {
          finish = resolve;
        }),
    );
    render(<Quotas />);

    expect(screen.getByRole("status", { name: "正在读取套餐额度" })).toBeTruthy();
    finish({ providers: [] });
    expect(await screen.findByText("尚未声明套餐额度来源")).toBeTruthy();
  });

  it("StrictMode 重复挂载检查仍只读取一次总览", async () => {
    vi.mocked(api.quotas).mockResolvedValue({ providers: [] });
    render(
      <StrictMode>
        <Quotas />
      </StrictMode>,
    );

    expect(await screen.findByText("尚未声明套餐额度来源")).toBeTruthy();
    expect(api.quotas).toHaveBeenCalledTimes(1);
  });

  it("首次读取失败时显示错误和重试入口", async () => {
    vi.mocked(api.quotas)
      .mockRejectedValueOnce(new Error("读取失败"))
      .mockResolvedValueOnce({ providers: [] });
    render(<Quotas />);

    expect((await screen.findByRole("alert")).textContent).toContain("读取失败");
    fireEvent.click(screen.getByRole("button", { name: "重试" }));
    expect(await screen.findByText("尚未声明套餐额度来源")).toBeTruthy();
    expect(api.quotas).toHaveBeenCalledTimes(2);
  });

  it("重新读取只重取总览，失败时保留上次成功数据", async () => {
    vi.mocked(api.quotas)
      .mockResolvedValueOnce(overview())
      .mockRejectedValueOnce(new Error("重新读取失败"));
    render(<Quotas />);

    await screen.findByRole("heading", { name: /ark-main/ });
    fireEvent.click(screen.getByRole("button", { name: "重新读取" }));
    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("重新读取失败"));
    expect(screen.getAllByText("63.5% 剩余").length).toBeGreaterThan(0);
    expect(api.quotas).toHaveBeenCalledTimes(2);
  });
});
