// lib/utils 单源函数行为锁定:错误摘取与本地时间拼接。
import { describe, expect, it } from "vitest";

import { dateToLocalInput, errorMessage, rfc3339ToLocal } from "./utils";

describe("errorMessage", () => {
  it("Error 取 message", () => {
    expect(errorMessage(new Error("boom"))).toBe("boom");
  });

  it("非 Error 拒绝值转字符串,不得产生空串或丢失信息", () => {
    expect(errorMessage("网络断了")).toBe("网络断了");
    expect(errorMessage(42)).toBe("42");
    expect(errorMessage(undefined)).toBe("undefined");
  });
});

describe("dateToLocalInput", () => {
  it("按本地时区输出 YYYY-MM-DDTHH:mm(经本地分量构造,与运行时区无关)", () => {
    expect(dateToLocalInput(new Date(2026, 0, 2, 3, 4))).toBe("2026-01-02T03:04");
    expect(dateToLocalInput(new Date(2026, 10, 30, 23, 59))).toBe("2026-11-30T23:59");
  });

  it("rfc3339ToLocal 与 dateToLocalInput 同源同值;空串原样返回", () => {
    const iso = "2026-01-02T00:30:00Z";
    expect(rfc3339ToLocal(iso)).toBe(dateToLocalInput(new Date(iso)));
    expect(rfc3339ToLocal("")).toBe("");
  });
});
