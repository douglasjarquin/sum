import type { APIRoute } from "astro";
// The app embeds this same file for self-updates; the site only serves it.
import script from "../../../apps/sum/internal/update/install.sh?raw";

export const GET: APIRoute = () =>
  new Response(script, { headers: { "Content-Type": "text/x-shellscript; charset=utf-8" } });
