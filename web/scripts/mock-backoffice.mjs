// A fake backoffice for browser checks that must not need the Compose stack
// (a11y.mjs). It answers the UI's /v1 requests from fixed synthetic data and
// serves web/dist, all through Playwright route interception, so there is no
// server and no network. Each scenario names what one request does: answer,
// fail with a status, or never answer (a loading state).
import { readFile } from "node:fs/promises";
import path from "node:path";

export const ORIGIN = "http://casefile.test";
export const TOKEN_KEY = "casefile.dev-token"; // web/src/auth.ts
export const THEME_KEY = "casefile.theme"; // web/src/ui/theme.ts

const TYPES = {
  ".html": "text/html",
  ".js": "text/javascript",
  ".css": "text/css",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".ico": "image/x-icon",
  ".json": "application/json",
  ".woff": "font/woff",
  ".woff2": "font/woff2",
};

const ME = {
  analyst: { id: "analyst-1", display_name: "Test Analyst One", role: "analyst", kind: "human" },
  lead: { id: "lead-1", display_name: "Test Lead One", role: "lead", kind: "human" },
};
export const TOKENS = { analyst: "dev-token-analyst-1", lead: "dev-token-lead-1" };

const ACCOUNT = "acct_01HZX3K9M2QW7E5T8N4V";
const LONG_DEVICE = "device-9f8e7d6c-5b4a-3921-8076-a5b4c3d2e1f0-0123456789abcdef0123456789abcdef";
const t = (min) => new Date(Date.now() - min * 60_000).toISOString();

const CASES = [
  ["c-1", "card_testing", 95, "open", null, null, ACCOUNT, 4],
  ["c-2", "device_sharing", 82, "in_review", null, "analyst-1", "acct_01HZX3K9M2QW7E5T8N4W", 35],
  ["c-3", "velocity_burst", 74, "open", null, null, "acct_01HZX3K9M2QW7E5T8N4X", 190],
  ["c-4", "card_testing", 61, "closed", "legitimate", "analyst-2", "acct_01HZX3K9M2QW7E5T8N4Y", 2800],
].map(([id, rule, score, status, resolution, assignee, account_id, ago]) => ({
  id, tenant_id: "t", account_id, rule, score, status, resolution, assignee, created_at: t(ago), updated_at: t(ago),
}));

const EVENTS = [
  { id: 1, type: "created", actor: "scorer", payload: { rule: "card_testing", score: 95, account_id: ACCOUNT }, at: t(60) },
  { id: 2, type: "rule_hit", actor: "scorer", payload: { payment_event_ids: ["p-1", "p-2", "p-3"], window: "5m", count: 3 }, at: t(59) },
  { id: 3, type: "recommendation", actor: "triage-agent", payload: { verdict: "fraud", confidence: 0.86 }, at: t(40) },
  { id: 4, type: "assigned", actor: "analyst-1", payload: { assignee: "analyst-1" }, at: t(30) },
  { id: 5, type: "commented", actor: "analyst-1", payload: { text: "Three small payments in a minute from one device.\nChecking the linked accounts." }, at: t(20) },
];

const PAYMENTS = [
  ["p-1", 100, "EUR", LONG_DEVICE, 12],
  ["p-2", 199, "EUR", LONG_DEVICE, 11],
  ["p-3", 250, "EUR", null, 10],
].map(([event_id, amount_minor, currency, device_id, ago]) => ({
  event_id, amount_minor, currency, device_id, occurred_at: t(ago), ingested_at: t(ago),
}));

const accountOf = (status) => ({
  account_id: ACCOUNT,
  status,
  payments: PAYMENTS,
  devices: [{ device_id: LONG_DEVICE, first_seen: t(900), last_seen: t(10) }],
  linked_accounts: [{ account_id: "acct_01HZX3K9M2QW7E5T8N4W", shared_devices: [LONG_DEVICE] }],
});

const ACTIONS = [
  { id: "a-1", case_id: "c-1", account_id: ACCOUNT, kind: "freeze", state: "requested", requested_by: "analyst-1", decided_by: null, decision_reason: null, requested_at: t(15), decided_at: null, executed_at: null },
  { id: "a-2", case_id: "c-2", account_id: "acct_01HZX3K9M2QW7E5T8N4W", kind: "freeze", state: "executed", requested_by: "analyst-2", decided_by: "lead-1", decision_reason: "Matches the shared device ring.\nConfirmed with the card issuer.", requested_at: t(300), decided_at: t(290), executed_at: t(290) },
];

const ADVICE = {
  id: "r-1", case_id: "c-1", verdict: "fraud", confidence: 0.86,
  reasoning: "Three payments under five euros within two minutes from one device, then a larger one. The pattern matches card testing.",
  evidence_ids: ["timeline:2", "p-1", "p-3", "dev-123", ACCOUNT],
  model: "claude-sonnet-5-5", prompt_version: "v3", created_by: "triage-agent", created_at: t(40),
};

// What one scenario changes. Each value is a status code to fail with, "hang" to
// never answer, or (for data) the body to send.
export const DEFAULTS = {
  user: "analyst",
  cases: "ok", // "ok" | "empty" | "hang" | number
  case: "ok", // CASES[0] | number | "hang" | "closed"
  events: "ok",
  account: "ok", // "ok" | "frozen" | number | "hang"
  actions: "ok", // "ok" | "settled" (nothing waiting for a lead) | number | "hang"
  recommendation: "ok", // "ok" | "none" | number | "hang"
  approvals: "ok", // "ok" | "empty" | number | "hang"
  decide: "ok", // "ok" | number: the answer to approve/reject
  mutate: "ok", // "ok" | number: the answer to every other POST or PUT
};

function respond(route, body, status = 200) {
  return route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) });
}

// Answers one request from the scenario's setting for it.
async function answer(route, setting, ok) {
  if (setting === "hang") return new Promise(() => {}); // never answered: the loading state stays
  if (typeof setting === "number") return respond(route, { error: `mock failure ${setting}` }, setting);
  return respond(route, ok);
}

export async function mock(context, dist, overrides = {}) {
  const s = { ...DEFAULTS, ...overrides };
  await context.route(`${ORIGIN}/**`, async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const p = url.pathname;
    if (p.startsWith("/v1/")) {
      if (req.method() !== "GET") {
        if (/\/actions\/[^/]+\/(approve|reject)$/.test(p)) return answer(route, s.decide, {});
        return answer(route, s.mutate, {});
      }
      if (p === "/v1/me") return respond(route, ME[s.user]);
      if (p === "/v1/cases") return answer(route, s.cases, { cases: s.cases === "empty" ? [] : CASES });
      if (p === "/v1/actions") return answer(route, s.approvals, { actions: s.approvals === "empty" ? [] : [ACTIONS[0], { ...ACTIONS[0], id: "a-3", case_id: "c-2", requested_by: "lead-1" }] });
      const m = /^\/v1\/cases\/([^/]+)(?:\/(events|account|actions|recommendation))?$/.exec(p);
      if (m) {
        const closed = s.case === "closed";
        const one = { ...CASES[0], ...(closed ? { status: "closed", resolution: "fraud", assignee: "analyst-1" } : {}) };
        if (!m[2]) return answer(route, closed ? "ok" : s.case, one);
        if (m[2] === "events") return answer(route, s.events, { events: EVENTS });
        if (m[2] === "account") return answer(route, s.account, accountOf(s.account === "frozen" ? "frozen" : "active"));
        if (m[2] === "actions") return answer(route, s.actions, { actions: s.actions === "settled" ? ACTIONS.slice(1) : ACTIONS });
        return answer(route, s.recommendation, { recommendation: s.recommendation === "none" ? null : ADVICE });
      }
      return respond(route, { error: "not found" }, 404);
    }
    let file = path.join(dist, path.normalize(p));
    if (p === "/" || !file.startsWith(dist)) file = path.join(dist, "index.html");
    try {
      return route.fulfill({ body: await readFile(file), contentType: TYPES[path.extname(file)] ?? "application/octet-stream" });
    } catch {
      return route.fulfill({ status: 404, body: "not in web/dist" });
    }
  });
}
