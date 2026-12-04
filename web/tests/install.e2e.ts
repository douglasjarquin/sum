import { test } from "@e2e-dev/web";
import { expect } from "e2e";

const pages = [
  { route: "install/", h1: "Start" },
  { route: "update/", h1: "Adoption & updates" },
];

for (const { route, h1 } of pages) {
  test(`${route} renders its heading`, async ({ app, browser, request }) => {
    const response = await request.get(route);
    expect(response.status).toBe(200);
    await app.open(route);
    await expect(browser.locator("h1")).toHaveText(h1);
  });

  test(`${route} marks its own sidebar entry active`, async ({ app, browser }) => {
    await app.open(route);
    const active = browser.locator(".side a.active");
    await expect(active).toHaveCount(1);
    await expect(active).toHaveAttribute("href", `/sum/${route}`);
    await expect(active).toHaveAttribute("aria-current", "page");
  });

  test(`${route} keeps internal links under the /sum/ base`, async ({ app, browser }) => {
    await app.open(route);
    const hrefs = await browser.evaluate(() =>
      Array.from(document.querySelectorAll('a[href^="/"]'), (el) => el.getAttribute("href")),
    );
    for (const href of hrefs) {
      expect(href).toMatch(/^\/sum\//);
    }
  });
}

test("install gives the copy, launch command, prerequisites, and source links", async ({ app, browser }) => {
  await app.open("install/");
  await expect(browser.locator("main .lede")).toContainText("Open an existing HC-backed Herdr terminal");
  await expect(browser.locator("h2")).toHaveText([
    "Open and launch",
    "Before delegation",
    "Give the task",
    "Qualification remains open",
  ]);
  const code = browser.locator('pre code.language-sh');
  await expect(code).toContainText("git clone https://github.com/douglasjarquin/sum.git");
  await expect(code).toContainText("cd /path/to/sum");
  await expect(code).toContainText("codex --no-daemon");
  await expect(browser.locator("main")).toContainText("Sum has no executable, build, setup, initialization, or service.");
  await expect(browser.locator("main")).toContainText("Confirm a real, nonempty HC_TERMINAL_ID");
  await expect(browser.locator("blockquote")).toContainText("Fix the failing login test");
  await expect(browser.locator('a[href="https://github.com/douglasjarquin/sum/blob/main/docs/native-hc.md"]')).toContainText("Native prerequisites");
  await expect(browser.locator('a[href="https://github.com/douglasjarquin/sum/blob/main/docs/ACCEPTANCE.md"]')).toContainText("Native acceptance matrix");
});

test("update explains independent adoption, preservation, and the legacy boundary", async ({ app, browser }) => {
  await app.open("update/");
  await expect(browser.locator("main .lede")).toContainText("Adopt the instruction distribution in a separate checkout");
  await expect(browser.locator("h2")).toHaveText([
    "Independent adoption",
    "Between-session updates",
    "Manual return and legacy lane",
  ]);
  await expect(browser.locator("main")).toContainText("Preserve any serving legacy installation");
  await expect(browser.locator("main")).toContainText("Clone the new instructions into a different path");
  await expect(browser.locator("main")).toContainText("update the instruction checkout with ordinary Git between sessions");
  await expect(browser.locator("main")).toContainText("There is no automatic rollback, importer, live cutover, or permanent dual-runtime mode.");
  await expect(browser.locator('a[href="https://github.com/douglasjarquin/sum/blob/main/docs/update.md"]')).toContainText("Independent adoption guide");
  await expect(browser.locator('a[href="https://github.com/douglasjarquin/sum/blob/main/docs/legacy.md"]')).toContainText("Legacy product boundary");
});
