import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import Pricing from "./Pricing";
import { api, type PricingEntry } from "../lib/api";

vi.mock("../lib/api", () => ({
  api: {
    listPricing: vi.fn(),
    putPricing: vi.fn(),
    deletePricing: vi.fn(),
    runtimeStatus: vi.fn(),
  },
}));
vi.mock("./ImagePricing", () => ({ default: () => null }));

afterEach(cleanup);

beforeEach(() => {
  vi.mocked(api.runtimeStatus).mockResolvedValue({
    mode: "standalone",
    managed: false,
  } as Awaited<ReturnType<typeof api.runtimeStatus>>);
});

it("编辑并保存视觉输入价", async () => {
  const entry: PricingEntry = {
    alias: "qwen-vl",
    source: "yaml",
    currency: "CNY",
    input: "1",
    cached_input: "",
    output: "2",
    timezone: "UTC",
    time_windows: [],
  };
  vi.mocked(api.listPricing).mockResolvedValue({ pricing: [entry] });
  vi.mocked(api.putPricing).mockResolvedValue({ ok: true });

  render(<Pricing />);
  fireEvent.click((await screen.findAllByRole("button", { name: "编辑" }))[0]);
  fireEvent.change(screen.getByLabelText(/视觉输入价/), { target: { value: "3.5" } });
  fireEvent.click(screen.getByRole("button", { name: "保存并生效" }));

  expect(api.putPricing).toHaveBeenCalledWith(
    "qwen-vl",
    expect.objectContaining({ vision_input: "3.5" }),
  );
});

it("managed 模式隐藏本地写入口并提示只读", async () => {
  vi.mocked(api.runtimeStatus).mockResolvedValue({
    mode: "managed",
    managed: true,
  } as Awaited<ReturnType<typeof api.runtimeStatus>>);
  vi.mocked(api.listPricing).mockResolvedValue({ pricing: [] });
  render(<Pricing />);
  await screen.findByText(/managed 模式下价目由锦官统一下发/);
  expect(screen.queryByRole("button", { name: "新增价目" })).toBeNull();
});

it("managed 判定只认 managed 布尔字段,与 mode 字段解耦", async () => {
  // 判定同源回归:布尔字段为真即只读,纵使 mode 字段取值不同也不回退写入口。
  vi.mocked(api.runtimeStatus).mockResolvedValue({
    mode: "standalone",
    managed: true,
  } as Awaited<ReturnType<typeof api.runtimeStatus>>);
  vi.mocked(api.listPricing).mockResolvedValue({ pricing: [] });
  render(<Pricing />);
  await screen.findByText(/managed 模式下价目由锦官统一下发/);
  expect(screen.queryByRole("button", { name: "新增价目" })).toBeNull();
});

it("首屏加载中不闪「暂无价目」空态", () => {
  // 请求挂起时 DataList 须以骨架呈现(loading 显式传递);去掉 loading 传递本用例即红。
  vi.mocked(api.listPricing).mockImplementation(() => new Promise(() => {}));
  render(<Pricing />);
  expect(screen.queryByText("暂无价目")).toBeNull();
});
