import { surfaceOf } from "@e2e-dev/web";
import { expect } from "e2e";
import { webEngine } from "./web-engine.ts";

type TestApp = {
  open(path?: string): Promise<void>;
};

export async function openExpectingOK(app: TestApp, route: string) {
  const surface = surfaceOf(webEngine);
  if (!surface) throw new Error("the e2e web engine surface is unavailable");
  const navigationResponse = surface.context().waitForEvent("response", {
    predicate: (response) => response.request().resourceType() === "document",
  });
  await app.open(route);
  expect((await navigationResponse).status()).toBe(200);
}
