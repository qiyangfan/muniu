import { expect, test } from "@playwright/test";

test("额度页在不同屏幕和主题下可读，重读只请求已保存总览", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.addInitScript(() => {
    sessionStorage.setItem("muniu-admin-token", "test-token");
    localStorage.setItem("muniu-theme", "light");
  });

  const adminRequests: { path: string; method: string }[] = [];
  await page.route("**/admin/**", async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname;
    adminRequests.push({ path, method: request.method() });
    if (path === "/admin/v1/auth/whoami") {
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          kind: "token",
          name: "test-admin",
          subject: "",
          scope: "GLOBAL",
          tenant_ids: [],
        }),
      });
    }
    if (path === "/admin/v1/quotas") {
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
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
                      observed_at: "2026-12-17T03:00:00Z",
                      source: "active",
                      stale: false,
                    },
                  ],
                },
              ],
            },
          ],
        }),
      });
    }
    return route.fulfill({
      status: 404,
      contentType: "application/json",
      body: JSON.stringify({ error: { message: "未找到" } }),
    });
  });

  await page.goto("/console/");
  await expect(page.getByRole("navigation", { name: "主导航" })).toBeVisible();

  for (const width of [375, 768, 1280]) {
    await page.setViewportSize({ width, height: 900 });
    const nav = page.getByRole("navigation", { name: "主导航" });
    const quotaTab = page.getByRole("button", {
      name: width >= 1024 ? "套餐额度" : "额度",
    });
    await quotaTab.click();
    await expect(page.getByRole("heading", { name: "套餐额度" })).toBeVisible();
    await expect(page.getByRole("heading", { name: "ark-main" })).toBeVisible();
    const remainingValue = page.getByText("63.5% 剩余");
    await expect(width === 375 ? remainingValue.last() : remainingValue.first()).toBeVisible();
    await expect(nav.getByRole("button")).toHaveCount(10);

    const rowTops = await nav
      .getByRole("button")
      .evaluateAll((buttons) =>
        buttons.map((button) => Math.round(button.getBoundingClientRect().top)),
      );
    expect(new Set(rowTops).size).toBe(1);

    if (width === 375) {
      await expect(page.locator('[data-slot="table"]')).toBeHidden();
      await expect(page.getByText("账户级").last()).toBeVisible();
    } else {
      await expect(page.locator('[data-slot="table"]')).toBeVisible();
    }

    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth > document.documentElement.clientWidth,
    );
    expect(overflow).toBe(false);

    await page.getByRole("button", { name: "切换到暗色主题" }).click();
    await expect(page.locator("html")).toHaveClass(/dark/);
    await expect(width === 375 ? remainingValue.last() : remainingValue.first()).toBeVisible();
    await page.getByRole("button", { name: "切换到亮色主题" }).click();
    await expect(page.locator("html")).not.toHaveClass(/dark/);
  }

  const requestCountBeforeReload = adminRequests.length;
  await page.getByRole("button", { name: "重新读取" }).click();
  await expect
    .poll(() => adminRequests.filter((request) => request.path === "/admin/v1/quotas").length)
    .toBe(2);
  expect(adminRequests.slice(requestCountBeforeReload)).toEqual([
    { path: "/admin/v1/quotas", method: "GET" },
  ]);
});
