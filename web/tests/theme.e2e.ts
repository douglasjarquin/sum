import { test } from "@e2e-dev/web";
import { expect } from "e2e";
import { openWithoutJavaScript } from "./no-javascript.ts";
import { textContent } from "./dom-text.ts";

const htmlBg = async (browser: { evaluate<T>(fn: () => T): Promise<T> }) =>
  browser.evaluate(() => getComputedStyle(document.documentElement).backgroundColor);

test("follows the OS palette with no override", async ({ app, browser }) => {
  await browser.emulateMedia({ colorScheme: "dark" });
  await app.open("./");
  await expect(browser.locator("html")).not.toHaveAttribute("data-theme", /.*/);
  expect(await htmlBg(browser)).toBe("rgb(19, 20, 21)");
  const toggle = browser.locator("#theme-toggle");
  expect(await textContent(browser, "#theme-toggle")).toBe("light");
  await expect(toggle).toHaveAttribute("title", "Following system theme");
});

test("toggle writes an override that persists across reloads", async ({ app, browser }) => {
  await browser.emulateMedia({ colorScheme: "dark" });
  await app.open("./");
  const toggle = browser.locator("#theme-toggle");
  await toggle.click();
  await expect(browser.locator("html")).toHaveAttribute("data-theme", "light");
  expect(await textContent(browser, "#theme-toggle")).toBe("dark");
  await expect(toggle).toHaveAttribute("title", "Theme override on; following light");
  expect(await htmlBg(browser)).toBe("rgb(244, 241, 234)");
  await browser.reload();
  await expect(browser.locator("html")).toHaveAttribute("data-theme", "light");
});

test("a light-OS toggle pins the dark palette and survives reload", async ({ app, browser }) => {
  await browser.emulateMedia({ colorScheme: "light" });
  await app.open("./");
  const toggle = browser.locator("#theme-toggle");
  await toggle.click();
  await expect(browser.locator("html")).toHaveAttribute("data-theme", "dark");
  expect(await textContent(browser, "#theme-toggle")).toBe("light");
  await expect(toggle).toHaveAttribute("title", "Theme override on; following dark");
  expect(await htmlBg(browser)).toBe("rgb(19, 20, 21)");
  await browser.reload();
  await expect(browser.locator("html")).toHaveAttribute("data-theme", "dark");
  expect(await htmlBg(browser)).toBe("rgb(19, 20, 21)");
});

test("without JavaScript content renders and the toggle stays hidden", async ({ app }) => {
  const noJs = await openWithoutJavaScript(`${app.baseUrl}/`, "dark");
  try {
    expect(noJs.response?.status()).toBe(200);
    expect(await noJs.page.locator("#theme-toggle").isHidden()).toBe(true);
    expect(await noJs.page.evaluate(() => getComputedStyle(document.documentElement).backgroundColor)).toBe("rgb(19, 20, 21)");
    expect(await noJs.page.locator(".topbar .brand").textContent()).toContain("sum");
  } finally {
    await noJs.context.close();
  }
});

test("favicon, touch icon, and og image resolve under the base", async ({ app, browser, request }) => {
  await app.open("./");
  const hrefs = await browser.evaluate(() =>
    Array.from(
      document.querySelectorAll('link[rel="icon"], link[rel="apple-touch-icon"]'),
      (el) => el.getAttribute("href"),
    ),
  );
  expect(hrefs).toEqual([
    "/sum/favicon-32.png",
    "/sum/apple-touch-icon-180.png",
  ]);
  for (const href of hrefs) {
    expect(href).not.toBeNull();
    const response = await request.get(href ?? "");
    expect(response.status).toBe(200);
  }
});

test("og:image is an absolute douglasjarquin.github.io URL", async ({ app, browser }) => {
  await app.open("./");
  const og = await browser.locator('meta[property="og:image"]').getAttribute("content");
  expect(og).toBe("https://douglasjarquin.github.io/sum/og-1200x630.png");
});
