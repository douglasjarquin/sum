import { surfaceOf } from "@e2e-dev/web";
import { webEngine } from "./web-engine.ts";

export async function openWithoutJavaScript(url: string, colorScheme?: "light" | "dark") {
  const surface = surfaceOf(webEngine);
  if (!surface) throw new Error("the e2e web engine surface is unavailable");
  const browser = surface.context().browser();
  if (!browser) throw new Error("the e2e browser is unavailable");
  const context = await browser.newContext({ javaScriptEnabled: false, colorScheme });
  const page = await context.newPage();
  const response = await page.goto(url);
  return { context, page, response };
}
