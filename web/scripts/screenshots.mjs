// Screenshots of the analyst UI and the Grafana dashboard, for agents and
// reviewers who cannot open a browser: they read the PNGs instead. Run through
// `make screenshots`, which starts this inside the pinned Playwright image on
// the Compose network. Needs a running, seeded stack (`make demo` is enough).
//
// No web server: requests to the fake origin are answered from web/dist, and
// /v1 is forwarded to the backoffice, as the Vite dev server's proxy does.
// Uses the DEVELOPMENT ONLY dev tokens.
//
// Every UI screen is written twice, <name>-light.png and <name>-dark.png, with
// the theme set the way the app's own toggle does (localStorage, see
// web/src/ui/theme.ts), 1440px wide (900px high, or as tall as the page when it is longer). Relative times ("4 min
// ago") and the seeded ids depend on when the stack was seeded, so a rerun
// gives the same layout but not the same pixels.
import { chromium } from "playwright-core";
import { mkdir, readFile } from "node:fs/promises";
import path from "node:path";

const DIST = process.env.DIST ?? "/web/dist";
const OUT = process.env.OUT ?? "/out";
const API = process.env.BACKOFFICE_URL ?? "http://backoffice:8081";
const GRAFANA = process.env.GRAFANA_URL ?? "http://grafana:3000";
const ORIGIN = "http://casefile.test";
const TOKEN_KEY = "casefile.dev-token"; // web/src/auth.ts
const THEME_KEY = "casefile.theme"; // web/src/ui/theme.ts
const THEMES = ["light", "dark"];
const VIEWPORT = { width: 1440, height: 900 };
const GRAFANA_FROM = process.env.GRAFANA_FROM ?? "now-30m"; // e.g. now-5m right after make demo

const TYPES = {
  ".html": "text/html",
  ".js": "text/javascript",
  ".css": "text/css",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".ico": "image/x-icon",
  ".woff2": "font/woff2",
  ".woff": "font/woff",
  ".json": "application/json",
};

async function api(token, p) {
  const res = await fetch(API + p, { headers: { Authorization: `Bearer ${token}` } });
  if (!res.ok) throw new Error(`GET ${p}: ${res.status} ${await res.text()}`);
  return res.json();
}

async function newPage(browser, token, theme) {
  const context = await browser.newContext({ viewport: VIEWPORT, colorScheme: theme });
  await context.addInitScript(
    ([tk, t, hk, h]) => {
      if (t) sessionStorage.setItem(tk, t);
      localStorage.setItem(hk, h);
    },
    [TOKEN_KEY, token, THEME_KEY, theme],
  );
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
// waits until no loading indicator is left and every fade has finished (text
// is nearly transparent for the first 200 ms of a view).
async function shot(page, url, name, written, theme) {
  await page.goto(url);
  await page.waitForLoadState("networkidle");
  await page.waitForFunction(
    () => ![...document.querySelectorAll('[role="status"], [aria-label*="loading" i]')].some((e) => /loading/i.test(e.textContent + (e.getAttribute("aria-label") ?? ""))),
    undefined,
    { timeout: 30_000 },
  );
  await page.evaluate(() => Promise.all([document.fonts.ready, ...document.getAnimations().map((a) => a.finished.catch(() => {}))]));
  if (theme) {
    const themed = await page.evaluate(() => document.documentElement.dataset.theme);
    if (themed !== theme) throw new Error(`${name}: theme is ${themed}, not ${theme}`);
  }
  if (theme !== undefined) {
    // The rail and the case pane are viewport-high (sticky), so a fullPage
    // capture of a long page would leave them ending at 900px. Grow the
    // viewport to the page instead, then capture exactly the viewport.
    const height = await page.evaluate(() => document.documentElement.scrollHeight);
    if (height > VIEWPORT.height) {
      await page.setViewportSize({ width: VIEWPORT.width, height });
      await page.evaluate(() => Promise.all(document.getAnimations().map((a) => a.finished.catch(() => {}))));
    }
  }
  const file = path.join(OUT, name);
  await page.screenshot({ path: file, fullPage: theme === undefined });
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
  // A card-testing case whose account is frozen (what the README walks
  // through: advice, rule hit to executed freeze); else any card-testing case.
  const cardTesting = cases.filter((c) => c.rule === "card_testing");
  let pick;
  for (const c of cardTesting) {
    const account = await api("dev-token-analyst-1", `/v1/cases/${c.id}/account`);
    if (account.status === "frozen") {
      pick = c;
      break;
    }
  }
  pick ??= cardTesting[0] ?? cases[0];

  const browser = await chromium.launch();
  const written = [];
  try {
    for (const theme of THEMES) {
      await shot(await newPage(browser, null, theme), `${ORIGIN}/`, `ui-sign-in-${theme}.png`, written, theme);
      await shot(await newPage(browser, "dev-token-analyst-1", theme), `${ORIGIN}/#/`, `ui-queue-${theme}.png`, written, theme);
      await shot(await newPage(browser, "dev-token-analyst-1", theme), `${ORIGIN}/#/cases/${pick.id}`, `ui-case-${theme}.png`, written, theme);
      await shot(await newPage(browser, "dev-token-lead-1", theme), `${ORIGIN}/#/approvals`, `ui-approvals-${theme}.png`, written, theme);
    }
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
