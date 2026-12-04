import { spawn } from "node:child_process";
import path from "node:path";
import process from "node:process";

const port = process.argv[2];
if (!port) {
  throw new Error("e2e-app requires the runner-assigned port");
}

const astro = path.join(process.cwd(), "node_modules", ".bin", "astro");
const env = { ...process.env, ASTRO_PREVIEW_BACKGROUND: "0" };

function run(command: string, args: string[]): Promise<void> {
  return new Promise((resolve, reject) => {
    const child = spawn(command, args, { stdio: "inherit", env });
    child.once("error", reject);
    child.once("exit", (code, signal) => {
      if (code === 0) resolve();
      else reject(new Error(`${command} ${args.join(" ")} exited with ${signal ?? code}`));
    });
  });
}

if (!process.env.CI) {
  await run(astro, ["build"]);
}

const preview = spawn(
  astro,
  ["preview", "--host", "127.0.0.1", "--port", port, "--ignore-lock"],
  { stdio: "inherit", env },
);

for (const signal of ["SIGINT", "SIGTERM"] as const) {
  process.once(signal, () => preview.kill(signal));
}

preview.once("error", (error) => {
  console.error(error);
  process.exitCode = 1;
});
preview.once("exit", (code, signal) => {
  process.exitCode = signal ? 128 + (signal === "SIGTERM" ? 15 : 2) : (code ?? 1);
});
