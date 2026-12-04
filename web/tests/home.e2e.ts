import { test } from "@e2e-dev/web";
import { expect } from "e2e";
import { openExpectingOK } from "./browser-response.ts";
import { openWithoutJavaScript } from "./no-javascript.ts";
import { textContents } from "./dom-text.ts";

test("home route renders under the pages base", async ({ app, browser }) => {
  await openExpectingOK(app, "./");
  await expect(browser).toHaveTitle(/sum/);
});

test("home renders the hero, rail, features, quick start, and foot", async ({ app, browser }) => {
  await app.open("./");

  const h1 = browser.locator("h1");
  await expect(h1).toContainText("Many agents.");
  await expect(h1).toContainText("One finished task.");

  expect(await textContents(browser, ".hero .rail .lbl")).toEqual([
    "Your conversation",
    "Process owner",
    "Written checkpoint",
  ]);

  const features = browser.locator(".band .feature");
  await expect(features).toHaveCount(6);
  const sixth = features.nth(5);
  await expect(sixth.filter({ has: browser.locator(".n").filter({ hasText: /^06$/ }) })).toHaveCount(1);
  await expect(sixth.filter({ has: browser.locator(".t").filter({ hasText: /^Portable verification$/ }) })).toHaveCount(1);

  await expect(browser.locator(".codeblock")).toContainText("codex --no-daemon");
  await expect(browser.locator("main")).toContainText("Authenticated native acceptance remains unrun");
  await expect(browser.locator("main")).not.toContainText("bin/sumctl");

  const foot = browser.locator("footer.foot");
  await expect(foot).toContainText("Stands on");
  await expect(browser.locator('footer.foot a[href="/sum/llms.txt"]')).toHaveText("llms.txt");
});

test("agents can discover and read documentation without JavaScript", async ({ app, request }) => {
  const baseUrl = `${app.baseUrl}/`;
  const noJs = await openWithoutJavaScript(baseUrl);
  try {
    const page = noJs.page;
    expect(await page.locator("main").textContent()).toContain("Sum is free under the MIT license");
    expect(await page.locator("pre code.language-sh").textContent()).toContain("codex --no-daemon");
    expect(await page.locator('link[rel="canonical"]').getAttribute("href")).toBe("https://douglasjarquin.github.io/sum/");
    const metadataText = await page.locator('script[type="application/ld+json"]').textContent();
    expect(metadataText).not.toBeNull();
    const metadata = JSON.parse(metadataText ?? "") as Record<string, unknown>;
    expect(metadata.codeRepository).toBe("https://github.com/douglasjarquin/sum");
    expect(metadata.isAccessibleForFree).toBe(true);
  } finally {
    await noJs.context.close();
  }

  const index = await request.get("llms.txt");
  expect(index.status).toBe(200);
  expect(await index.text()).toContain("https://douglasjarquin.github.io/sum/install/");

  const sitemap = await request.get("sitemap-index.xml");
  expect(sitemap.status).toBe(200);
  const childURL = (await sitemap.text()).match(/<loc>([^<]+)<\/loc>/)?.[1];
  expect(childURL).toBe("https://douglasjarquin.github.io/sum/sitemap-0.xml");
  const routes = await request.get(new URL(childURL ?? "").pathname);
  expect(routes.status).toBe(200);
  const urls = [...(await routes.text()).matchAll(/<loc>([^<]+)<\/loc>/g)].map((match) => match[1]);
  expect(urls).toHaveLength(9);
  expect(urls).toContain("https://douglasjarquin.github.io/sum/install/");
  expect(urls.every((url) => url.startsWith("https://douglasjarquin.github.io/sum/"))).toBe(true);
  expect((await request.get("missing-agentready-audit/")).status).toBe(404);
});

test("every internal link on home resolves under the /sum/ base", async ({ app, browser }) => {
  await app.open("./");
  const hrefs = await browser.evaluate(() =>
    Array.from(document.querySelectorAll("a[href]"), (anchor) => anchor.getAttribute("href")),
  );
  const internal = hrefs.filter((href) => href?.startsWith("/"));
  expect(internal.length).toBeGreaterThan(0);
  for (const href of internal) {
    expect(href?.startsWith("/sum/")).toBe(true);
  }
});
