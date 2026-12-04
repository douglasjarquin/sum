import type { Browser } from "@e2e-dev/web";

export function textContents(browser: Browser, selector: string): Promise<string[]> {
  return browser.evaluate(
    (selector) => Array.from(
      document.querySelectorAll(selector),
      (element) => (element.textContent ?? "").replace(/\s+/g, " ").trim(),
    ),
    selector,
  );
}

export async function textContent(browser: Browser, selector: string): Promise<string> {
  return (await textContents(browser, selector))[0] ?? "";
}
