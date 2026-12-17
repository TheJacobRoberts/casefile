// Screenshots of the analyst UI and the Grafana dashboard, for agents and
// reviewers who cannot open a browser: they read the PNGs instead. Run through
// `make screenshots`, which starts this inside the pinned Playwright image on
// the Compose network. Needs a running, seeded stack (`make demo` is enough).
//
// No web server: requests to the fake origin are answered from web/dist, and
// /v1 is forwarded to the backoffice, as the Vite dev server's proxy does.
// Uses the DEVELOPMENT ONLY dev tokens.
import { chromium } from "playwright-core";
import { mkdir, readFile } from "node:fs/promises";
import path from "node:path";

const DIST = process.env.DIST ?? "/web/dist";
const OUT = process.env.OUT ?? "/out";
const API = process.env.BACKOFFICE_URL ?? "http://backoffice:8081";
const GRAFANA = process.env.GRAFANA_URL ?? "http://grafana:3000";
const ORIGIN = "http://casefile.test";
const TOKEN_KEY = "casefile.dev-token"; // web/src/auth.ts
const VIEWPORT = { width: 1440, height: 900 };
const GRAFANA_FROM = process.env.GRAFANA_FROM ?? "now-30m"; // e.g. now-5m right after make demo

const TYPES = {
  ".html": "text/html",
  ".js": "text/javascript",
  ".css": "text/css",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".ico": "image/x-icon",
  ".json": "application/json",
};

async function api(token, p) {
  const res = await fetch(API + p, { headers: { Authorization: `Bearer ${token}` } });
  if (!res.ok) throw new Error(`GET ${p}: ${res.status} ${await res.text()}`);
  return res.json();
}

async function newPage(browser, token) {
  const context = await browser.newContext({ viewport: VIEWPORT });
  if (token) {
    await context.addInitScript(([k, t]) => sessionStorage.setItem(k, t), [TOKEN_KEY, token]);
  }
  await context.route(`${ORIGIN}/**`, async (route) => {
    const url = new URL(route.request().url());
    if (url.pathname.startsWith("/v1/")) {
      const response = await route.fetch({ url: API + url.pathname + url.search });
      return route.fulfill({ response });
    }
    let file = path.join(DIST, path.normalize(url.pathname));
    if (url.pathname === "/" || !file.startsWith(DIST)) file = path.join(DIST, "index.html");
    try {
      const body = await readFile(file);
      return route.fulfill({ body, contentType: TYPES[path.extname(file)] ?? "application/octet-stream" });
    } catch {
      return route.fulfill({ status: 404, body: "not in web/dist" });
    }
  });
  return context.newPage();
}

// shot loads url in a fresh page (a hash change on a reused page is not a
// navigation, so the wait below would return before the view loaded) and
// waits until no loading indicator is left.
async function shot(page, url, name, written) {
  await page.goto(url);
  await page.waitForLoadState("networkidle");
  await page.waitForFunction(
    () => ![...document.querySelectorAll('[role="status"], [aria-label*="loading" i]')].some((e) => /loading/i.test(e.textContent + (e.getAttribute("aria-label") ?? ""))),
    undefined,
    { timeout: 30_000 },
  );
  const file = path.join(OUT, name);
  await page.screenshot({ path: file, fullPage: true });
  written.push(file);
}

async function main() {
  await mkdir(OUT, { recursive: true });
  try {
    await readFile(path.join(DIST, "index.html"));
  } catch {
    throw new Error(`${DIST}/index.html missing: run make web-build`);
  }
  const all = await api("dev-token-analyst-1", "/v1/cases?status=&limit=500");
  const cases = all.cases ?? [];
  if (cases.length === 0) throw new Error("no cases: seed the stack first (make demo, or make seed-card-testing)");
  const pick = cases.find((c) => c.rule === "card_testing") ?? cases[0];

  const browser = await chromium.launch();
  const written = [];
  try {
    await shot(await newPage(browser, null), `${ORIGIN}/`, "ui-sign-in.png", written);
    await shot(await newPage(browser, "dev-token-analyst-1"), `${ORIGIN}/#/`, "ui-queue.png", written);
    await shot(await newPage(browser, "dev-token-analyst-1"), `${ORIGIN}/#/cases/${pick.id}`, "ui-case.png", written);
    await shot(await newPage(browser, "dev-token-lead-1"), `${ORIGIN}/#/approvals`, "ui-approvals.png", written);
    // Grafana renders a panel only once it is in view, so the viewport is
    // taller than the dashboard; fullPage then trims nothing it drew.
    const grafana = await browser.newPage({ viewport: { width: 1600, height: 4600 } });
    await shot(grafana, `${GRAFANA}/d/casefile-overview?orgId=1&kiosk&from=${GRAFANA_FROM}&to=now&refresh=`, "grafana-overview.png", written);
  } finally {
    await browser.close();
  }
  console.log(`case shown: ${pick.id} (${pick.rule})`);
  for (const f of written) console.log(`wrote ${f}`);
}

main().catch((err) => {
  console.error(`screenshots: ${err.message}`);
  process.exit(1);
});
