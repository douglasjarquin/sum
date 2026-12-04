import type { E2EConfig } from "e2e";
import astroConfig from "./astro.config.mjs";
import { webEngine } from "./tests/web-engine.ts";

export default {
  targets: [
    {
      name: "web",
      engine: webEngine,
      app: {
        url: `http://127.0.0.1:0${astroConfig.base}/`,
        readyUrl: `http://127.0.0.1:{port}${astroConfig.base}/`,
        command: {
          executable: process.execPath,
          args: ["scripts/e2e-app.ts", "{port}"],
          env: { ASTRO_PREVIEW_BACKGROUND: "0" },
          inheritEnv: ["CI"],
          log: ".e2e/logs/app.log",
        },
      },
    },
  ],
} satisfies E2EConfig;
