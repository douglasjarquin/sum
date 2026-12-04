import { test } from "@e2e-dev/web";
import { expect } from "e2e";
import { textContent, textContents } from "./dom-text.ts";

const pages = [
  { route: "docs/", h1: "Documentation" },
  { route: "architecture/", h1: "Architecture" },
  { route: "verification/", h1: "Verification" },
  { route: "skills/", h1: "Skills" },
  { route: "configuration/", h1: "Configuration" },
  { route: "herdr/", h1: "HC terminal runtime" },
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

test("docs index links the seven sections and the docs/*.md sources", async ({ app, browser, request }) => {
  const response = await request.get("docs/");
  expect(response.status).toBe(200);
  await app.open("docs/");
  const cards = browser.locator(".cells a");
  await expect(cards).toHaveCount(7);
  expect(await cards.all().then((links) => Promise.all(links.map((link) => link.getAttribute("href"))))).toEqual([
    "/sum/install/",
    "/sum/architecture/",
    "/sum/verification/",
    "/sum/skills/",
    "/sum/configuration/",
    "/sum/herdr/",
    "/sum/update/",
  ]);
  const docHrefs = await browser.evaluate(() =>
    Array.from(
      document.querySelectorAll('.kv a[href*="github.com/douglasjarquin/sum/blob/main/docs/"]'),
      (el) => el.getAttribute("href"),
    ),
  );
  expect(docHrefs).toEqual([
    "https://github.com/douglasjarquin/sum/blob/main/docs/native-hc.md",
    "https://github.com/douglasjarquin/sum/blob/main/docs/ACCEPTANCE.md",
    "https://github.com/douglasjarquin/sum/blob/main/docs/legacy.md",
  ]);
});

test("skills lists the four procedures under their canonical names", async ({ app, browser }) => {
  await app.open("skills/");
  await expect(browser.locator(".kv .k")).toHaveText([
    "/sum-work",
    "/sum-review",
    "/sum-finish",
    "/sum-resume",
  ]);
  await expect(browser.locator('a[href$="/skills/sum-develop/SKILL.md"]')).toHaveText("sum-develop");
  await expect(browser.locator('a[href$="/skills/sum-project-factory/SKILL.md"]')).toHaveText("sum-project-factory");
  await expect(browser.locator("main")).toContainText("HC identity is required only for actual HC operations and native acceptance");
});

test("topbar shows the tagline and the nav links", async ({ app, browser }) => {
  await app.open("docs/");
  expect(await textContent(browser, ".topbar")).toContain("Herdr-native agent distro");
  const hrefs = await browser.evaluate(() =>
    Array.from(document.querySelectorAll(".topbar a"), (el) => el.getAttribute("href")),
  );
  expect(hrefs).toContain("/sum/");
  expect(hrefs).toContain("/sum/docs/");
  expect(hrefs).toContain("/sum/install/");
  expect(hrefs).toContain("https://github.com/douglasjarquin/sum");
});

test("docs sidebar at 1280px renders two labeled groups and marks the active entry", async ({ app, browser }) => {
  await browser.setViewport({ width: 1280, height: 800 });
  await app.open("install/");
  const labels = browser.locator(".side .lbl");
  await expect(labels).toHaveCount(2);
  expect(await textContents(browser, ".side .lbl")).toEqual(["sum", "source"]);
  const active = browser.locator(".side a.active");
  await expect(active).toHaveCount(1);
  await expect(active).toHaveText("Start");
  await expect(active).toHaveAttribute("aria-current", "page");
});

test("docs sidebar at 390px collapses to horizontal chips", async ({ app, browser }) => {
  await browser.setViewport({ width: 390, height: 800 });
  await app.open("install/");
  expect(await browser.evaluate(() => getComputedStyle(document.querySelector(".side")!).flexDirection)).toBe("row");
  expect(await browser.evaluate(() => getComputedStyle(document.querySelector(".side a")!).borderTopStyle)).toBe("solid");
  const active = browser.locator(".side a.active");
  await expect(active).toHaveCount(1);
  await expect(active).toHaveAttribute("aria-current", "page");
});
