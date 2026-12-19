// Accessibility scan of every screen of the analyst UI, in both themes and at
// the layouts that differ (two-page tablet, the 80rem split view). Runs axe-core
// in a real browser against web/dist with a mocked backoffice (mock-backoffice.mjs),
// so it needs neither the Compose stack nor a network. Fails on any serious or
// critical axe violation, and on horizontal page scroll at the widths where
// content must reflow (WCAG 1.4.10). Run through `make a11y`.
//
// axe cannot judge a tree that is still fading in (text at 10% opacity looks
// like a contrast failure), so each screen is scanned only after every running
// animation has finished.
import { chromium } from "playwright-core";
import { readFile } from "node:fs/promises";
import path from "node:path";
import { createRequire } from "node:module";
import { mock, ORIGIN, THEME_KEY, TOKEN_KEY, TOKENS } from "./mock-backoffice.mjs";

const DIST = process.env.DIST ?? path.resolve(import.meta.dirname, "../dist");
const require = createRequire(import.meta.url);
const AXE = await readFile(require.resolve("axe-core/axe.min.js"), "utf8");

// Viewports: tablet (two pages), 1024, 1280 (still two pages), 1440 (split view).
const WIDTHS = [768, 1024, 1280, 1440];
// Where nothing but a table may scroll sideways: 200% zoom of a 1280 window, and the WCAG 1.4.10 320px.
const REFLOW_WIDTHS = [320, 640];
const THEMES = ["light", "dark"];

const click = (name, role = "button") => (page) => page.getByRole(role, { name, exact: true }).first().click();
const sees = (text) => (page) => page.getByText(text, { exact: false }).first().waitFor();
const status = (name) => (page) => page.getByRole("status", { name }).waitFor();
const sel = (css) => (page) => page.locator(css).first().waitFor();
const all = (...fns) => async (page) => {
  for (const f of fns) await f(page);
};

// Each screen: where it is, what the mock answers, how to get it into its state and
// the positive signal that it got there (waited for before scanning).
const SCREENS = [
  { layout: true, name: "sign-in", user: null, hash: "#/", ready: (p) => p.getByRole("button", { name: "Sign in as analyst-1" }).waitFor() },
  { layout: true, name: "queue", hash: "#/", ready: sel(".queue-table tbody a") },
  { name: "queue, filtered", hash: "#/", ready: sel(".queue-table tbody a"), act: click("Closed") },
  { name: "queue, empty", mock: { cases: "empty" }, hash: "#/", ready: sees("No cases match these filters") },
  { name: "queue, clear", mock: { cases: "empty" }, hash: "#/", ready: sees("No cases match these filters"), act: all(click("All"), sees("The queue is clear")) },
  { name: "queue, error", mock: { cases: 500 }, hash: "#/", ready: sees("Could not load cases") },
  { name: "queue, loading", mock: { cases: "hang" }, hash: "#/", ready: sees("Loading cases") },
  { layout: true, name: "case", hash: "#/cases/c-1", ready: all(sel(".timeline li"), sel(".payments-table tbody tr"), sel(".advice")) },
  { name: "case, no recommendation", mock: { recommendation: "none" }, hash: "#/cases/c-1", ready: all(sel(".timeline li"), sees("No AI recommendation yet")) },
  { name: "case, loading", mock: { case: "hang", events: "hang", account: "hang", actions: "hang", recommendation: "hang" }, hash: "#/cases/c-1", ready: status("Loading timeline…") },
  { name: "case, sections failed", mock: { events: 500, account: 500, actions: 500, recommendation: 500 }, hash: "#/cases/c-1", ready: sees("Could not load timeline") },
  { name: "case, load failed", mock: { case: 404 }, hash: "#/cases/c-1", ready: sees("Could not load case") },
  { name: "case, closed", mock: { case: "closed" }, hash: "#/cases/c-1", ready: sees("Reopen case") },
  { name: "case, evidence highlighted", hash: "#/cases/c-1", ready: sel(".advice"), act: all(sel(".payments-table tbody tr"), click("Show p-1 in recent payments")) },
  { name: "case, lead controls", user: "lead", hash: "#/cases/c-1", ready: sees("Reassign to") },
  { name: "dialog, close", user: "lead", hash: "#/cases/c-1", ready: sees("Close case"), act: all(click("Close case"), sel("dialog[open]")) },
  { name: "dialog, close with error", user: "lead", mock: { mutate: 409 }, hash: "#/cases/c-1", ready: sees("Close case"), act: all(click("Close case"), async (p) => { await p.getByLabel("Resolution").selectOption("fraud"); await click("Confirm close")(p); await sees("mock failure 409")(p); }) },
  { name: "dialog, freeze", mock: { actions: "settled" }, hash: "#/cases/c-1", ready: sees("Request freeze"), act: all(click("Request freeze"), sel("dialog[open]")) },
  { name: "toast", mock: { actions: "settled" }, hash: "#/cases/c-1", ready: sees("Assign to me"), act: all(click("Assign to me"), sel(".toast")) },
  { name: "identity menu", hash: "#/", ready: sel(".queue-table tbody a"), act: all(click("Test Analyst One analyst"), sel(".identity-menu")) },
  { layout: true, name: "approvals", user: "lead", hash: "#/approvals", ready: sees("Approve") },
  { name: "approvals, empty", user: "lead", mock: { approvals: "empty" }, hash: "#/approvals", ready: sees("No pending approvals") },
  { name: "approvals, error", user: "lead", mock: { approvals: 500 }, hash: "#/approvals", ready: sees("Could not load pending requests") },
  { name: "approvals, loading", user: "lead", mock: { approvals: "hang" }, hash: "#/approvals", ready: status("Loading approvals…") },
  { name: "approvals, decision failed", user: "lead", mock: { decide: 409 }, hash: "#/approvals", ready: sees("Approve"), act: all(async (p) => { await p.getByLabel("Reason for freeze on acct_01HZX3K9M2QW7E5T8N4V").first().fill("looks fraudulent"); }, click("Reject"), sees("mock failure 409")) },
  { name: "approvals, toast", user: "lead", mock: { approvals: "ok" }, hash: "#/approvals", ready: sees("Approve"), act: all(async (p) => { await p.getByLabel("Reason for freeze on acct_01HZX3K9M2QW7E5T8N4V").first().fill("confirmed"); }, click("Reject"), sel(".toast")) },
  { name: "approvals, not a lead", hash: "#/approvals", ready: sees("Approvals are for leads") },
];

async function scan(browser, screen, theme, width) {
  const context = await browser.newContext({ viewport: { width, height: 900 } });
  try {
    const user = screen.user === undefined ? "analyst" : screen.user;
    await context.addInitScript(([tk, tv, hk, hv]) => {
      if (tv) sessionStorage.setItem(tk, tv);
      localStorage.setItem(hk, hv);
    }, [TOKEN_KEY, user ? TOKENS[user] : null, THEME_KEY, theme]);
    await mock(context, DIST, { user: user ?? "analyst", ...screen.mock });
    const page = await context.newPage();
    page.setDefaultTimeout(10_000);
    await page.goto(`${ORIGIN}/${screen.hash}`);
    await screen.ready(page);
    if (screen.act) await screen.act(page);
    // Fades and slides must be over: axe reads the opacity it finds.
    await page.evaluate(() => Promise.all(document.getAnimations().map((a) => a.finished.catch(() => {}))));
    const themed = await page.evaluate(() => document.documentElement.dataset.theme);
    if (themed !== theme) throw new Error(`theme is ${themed}, not ${theme}`);
    await page.evaluate(AXE);
    const result = await page.evaluate(() => axe.run(document, { runOnly: { type: "tag", values: ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa", "best-practice"] } }));
    // 1.4.10 reflow: at these widths the page itself must not scroll sideways (tables scroll in their own box).
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
    return { result, overflow };
  } finally {
    await context.close();
  }
}

function describeViolation(v) {
  const nodes = v.nodes.slice(0, 3).map((n) => `      ${n.target.join(" ")}\n        ${n.failureSummary?.split("\n").slice(0, 2).join(" | ")}`);
  return `    [${v.impact}] ${v.id}: ${v.help} (${v.nodes.length} node${v.nodes.length === 1 ? "" : "s"})\n${nodes.join("\n")}`;
}

async function main() {
  try {
    await readFile(path.join(DIST, "index.html"));
  } catch {
    throw new Error(`${DIST}/index.html missing: run make web-build`);
  }
  const only = process.env.ONLY; // substring of a screen name, to look at one screen
  const browser = await chromium.launch({ executablePath: process.env.CHROME_PATH || undefined });
  let failed = 0;
  let scans = 0;
  const minor = new Map();
  const unsure = new Map(); // what axe could not decide (e.g. text over an image or an overlapping box)
  try {
    for (const screen of SCREENS) {
      if (only && !screen.name.includes(only)) continue;
      for (const theme of THEMES) {
        // The pages with a layout of their own are scanned at every width; the states of them
        // (empty, failed, dialogs, ...) at the tablet width, the split view and the two reflow widths.
        const widths = screen.layout ? [...WIDTHS, ...REFLOW_WIDTHS] : [768, 1440, ...REFLOW_WIDTHS];
        for (const width of widths) {
          scans++;
          const label = `${screen.name} | ${theme} | ${width}px`;
          let outcome;
          try {
            outcome = await scan(browser, screen, theme, width);
          } catch (err) {
            failed++;
            console.log(`FAIL ${label}: ${err.message.split("\n")[0]}`);
            continue;
          }
          const bad = outcome.result.violations.filter((v) => v.impact === "serious" || v.impact === "critical");
          const wide = outcome.overflow > 0;
          for (const v of outcome.result.incomplete) unsure.set(v.id, (unsure.get(v.id) ?? 0) + v.nodes.length);
          for (const v of outcome.result.violations) if (!bad.includes(v)) minor.set(`${v.impact} ${v.id}`, (minor.get(`${v.impact} ${v.id}`) ?? 0) + 1);
          if (bad.length || wide) {
            failed++;
            console.log(`FAIL ${label}`);
            for (const v of bad) console.log(describeViolation(v));
            if (wide) console.log(`    page scrolls sideways by ${outcome.overflow}px`);
          }
        }
      }
    }
  } finally {
    await browser.close();
  }
  for (const [k, n] of minor) console.log(`note: ${k} reported in ${n} scans (not serious or critical, not failing)`);
  for (const [k, n] of unsure) console.log(`note: axe could not decide ${k} for ${n} nodes in all (needs a person)`);
  console.log(`${scans} scans, ${failed} failing`);
  if (failed) process.exit(1);
}

main().catch((err) => {
  console.error(`a11y: ${err.message}`);
  process.exit(1);
});
