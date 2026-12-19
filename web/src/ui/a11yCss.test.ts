import { readFileSync } from "node:fs";
import { createElement as h } from "react";
import { render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { App } from "../App";
import { setToken } from "../auth";
import { json, kase, session, stub, USERS, type Handler } from "../test-helpers";

// Read from disk: Vitest stubs CSS imports. These are static checks of rules that need a real
// browser to see (layout, forced colours, zoom); scripts/a11y.mjs looks at the result in Chrome.
const strip = (css: string) => css.replace(/\/\*[\s\S]*?\*\//g, "");
const styles = strip(readFileSync("src/styles.css", "utf8"));
const tokens = strip(readFileSync("src/ui/tokens.css", "utf8"));

// The body of the first "@media (query) { ... }" block, braces balanced.
function media(query: string): string {
  const at = styles.indexOf(`@media (${query})`);
  expect(at, `@media (${query}) exists`).toBeGreaterThanOrEqual(0);
  let depth = 0;
  for (let i = styles.indexOf("{", at); i < styles.length; i++) {
    if (styles[i] === "{") depth++;
    if (styles[i] === "}" && --depth === 0) return styles.slice(styles.indexOf("{", at) + 1, i);
  }
  throw new Error("unbalanced");
}
const rule = (selector: string) => {
  const m = styles.match(new RegExp(`(?:^|\\n)${selector.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}\\s*\\{([^}]*)\\}`));
  expect(m, `rule ${selector}`).not.toBeNull();
  return m![1];
};

// A small cascade: enough to say which rule sets a property on a fixture element. Selectors here
// are simple (no nesting, no :is/:where); dynamic pseudo-classes are assumed to match, the worst case.
type Rule = { selectors: string[]; decls: { prop: string; value: string }[]; context: string[]; order: number };
function parseCss(css: string): Rule[] {
  const out: Rule[] = [];
  const walk = (text: string, context: string[]) => {
    let i = 0;
    while (i < text.length) {
      const open = text.indexOf("{", i);
      if (open < 0) break;
      let depth = 0;
      let close = open;
      for (; close < text.length; close++) {
        if (text[close] === "{") depth++;
        if (text[close] === "}" && --depth === 0) break;
      }
      const head = text.slice(i, open).trim();
      const body = text.slice(open + 1, close);
      if (head.startsWith("@")) walk(body, [...context, head.replace(/^@/, "")]);
      else if (!/^(from|to|\d+%)/.test(head)) {
        const decls = body.split(";").map((d) => d.trim()).filter(Boolean).map((d) => ({ prop: d.slice(0, d.indexOf(":")).trim(), value: d.slice(d.indexOf(":") + 1).trim() }));
        out.push({ selectors: head.split(/,(?![^(]*\))/).map((s) => s.trim()), decls, context, order: out.length });
      }
      i = close + 1;
    }
  };
  walk(css, []);
  return out;
}
const DYNAMIC = /:(hover|active|focus-visible|focus|focus-within)\b/g;
function splitSelector(selector: string) {
  const pseudo = selector.match(/::[a-z-]+/)?.[0] ?? "";
  return { pseudo, matchable: selector.replace(/::[a-z-]+/, "").replace(/:not\(:(?:hover|active|focus-visible|focus|focus-within)\)/g, "").replace(DYNAMIC, "") || "*" };
}
function specificity(selector: string): number {
  const s = selector.replace(/:not\(([^)]*)\)/g, " $1 ").replace(/"[^"]*"/g, '""');
  const ids = (s.match(/#[\w-]+/g) ?? []).length;
  const classes = (s.match(/\.[\w-]+|\[[^\]]*\]|:(?!:)[\w-]+/g) ?? []).length;
  const types = (s.match(/(?:^|[\s>+~])[a-z][\w-]*/gi) ?? []).length + (s.match(/::[\w-]+/g) ?? []).length;
  return ids * 1e6 + classes * 1e3 + types;
}
// Longhands and the shorthands that set them are one key: every border side and its colour, and
// outline and its colour, are the colour that gets painted.
function cascadeKey(prop: string): string[] {
  if (prop === "background" || prop === "background-color") return ["background"];
  if (/^border(-(top|right|bottom|left))?(-color)?$/.test(prop)) return ["border-color"];
  if (prop === "outline" || prop === "outline-color") return ["outline-color"];
  return [prop];
}
// Rules that can apply: the forced-colours block, container rules (the queue's width is unknown,
// so the worst case), and the narrow-bar media query when asked for (or its complement, the wide rail).
const applies = (context: string[], narrow: boolean) =>
  context.every((c) => c.includes("forced-colors: active") || c.startsWith("container") || (narrow && c.includes("max-width: 40rem")) || (!narrow && c.includes("min-width: 40.01rem")));
// The dynamic states a selector asks for, and the states in which a rule applies when the element is in `state`.
const STATES = ["rest", "hover", "active", "focus-visible"] as const;
type State = (typeof STATES)[number];
const inState = (selector: string, state: State | "any") => {
  if (state === "any") return true;
  const asked = [...selector.replace(/:not\(:[a-z-]+\)/g, "").matchAll(/:(hover|active|focus-visible|focus-within|focus)\b/g)].map((m) => m[1]);
  return asked.every((a) => a === state || (state === "focus-visible" && (a === "focus" || a === "focus-within")));
};
function winner(rules: Rule[], el: Element, pseudo: string, prop: string, narrow: boolean, state: State | "any" = "any"): Rule | undefined {
  let best: Rule | undefined;
  let bestSpec = -1;
  for (const r of rules) {
    if (!applies(r.context, narrow) || !r.decls.some((d) => cascadeKey(d.prop).includes(prop))) continue;
    for (const sel of r.selectors) {
      const split = splitSelector(sel);
      if (split.pseudo !== pseudo || !inState(sel, state)) continue;
      try { if (!el.matches(split.matchable)) continue; } catch { throw new Error(`bad selector: ${sel} -> ${split.matchable}`); }
      const spec = specificity(sel);
      if (spec >= bestSpec) {
        best = r;
        bestSpec = spec;
      }
    }
  }
  return best;
}
// The pages the forced-colours block restyles, rendered by the real App against a stubbed backend
// (the queue, a case with a timeline of each actor kind, approvals), so every selector meets the
// ancestors it has in the app and a rule that names one of them cannot slip past. What a page only
// shows in some state (a pressed chip, the cursor row, an evidence hit) is set on a clone of the
// real markup, below. The clones are in the fixture twice over: unpressed as rendered, pressed as cloned.
const events = [
  { id: 1, type: "created", actor: "scorer", payload: { rule: "card_testing" }, at: "2026-01-02T10:00:00Z" },
  { id: 2, type: "comment", actor: "triage-agent", payload: { text: "looked" }, at: "2026-01-02T10:01:00Z" },
  { id: 3, type: "comment", actor: "analyst-1", payload: { text: "seen" }, at: "2026-01-02T10:02:00Z" },
];
const requestedAction = {
  id: "a1", case_id: "c1", account_id: "acct-9", kind: "freeze", state: "requested", requested_by: "analyst-1",
  decided_by: null, decision_reason: null, requested_at: "2026-01-02T10:06:00Z", decided_at: null, executed_at: null,
};
const backend: Handler = (url) => {
  switch (url.pathname) {
    case "/v1/cases":
      return json({ cases: [{ ...kase, id: "c1", score: 90 }, { ...kase, id: "c2", score: 50, status: "closed", resolution: "fraud" }, { ...kase, id: "c3", score: 10, assignee: "analyst-1" }] });
    case "/v1/actions":
    case "/v1/cases/c1/actions":
      return json({ actions: [requestedAction] });
    case "/v1/cases/c1":
      return json(kase);
    case "/v1/cases/c1/events":
      return json({ events });
    case "/v1/cases/c1/account":
      return json({ account_id: "acct-9", status: "active", devices: [], payments: [{ event_id: "e1", amount_minor: 100, currency: "EUR", device_id: "dev-1", occurred_at: "2026-01-02T09:59:00Z", ingested_at: "2026-01-02T09:59:00Z" }], linked_accounts: [] });
    case "/v1/cases/c1/recommendation":
      return json({ recommendation: null });
  }
  return json({ error: "not found" }, 404);
};

async function fixture(): Promise<HTMLElement> {
  setToken("dev-token-lead-1");
  session.me = USERS.lead;
  stub(backend);
  const root = document.createElement("div");
  for (const [hash, ready] of [
    ["#/", () => screen.findAllByRole("link", { name: "card testing" })],
    ["#/cases/c1", () => waitFor(() => expect(document.querySelectorAll(".timeline li, .payments-table tbody tr")).toHaveLength(4))],
    ["#/approvals", () => screen.findByRole("button", { name: "Approve" })],
  ] as const) {
    window.location.hash = hash;
    const { container, unmount } = render(h(App));
    await ready();
    await waitFor(() => expect(container.querySelector('[role="status"][aria-label^="Loading"]')).toBeNull());
    const page = document.createElement("div");
    page.innerHTML = container.innerHTML;
    root.append(page);
    unmount();
  }
  const [queue, kase_] = [root.children[0], root.children[1]];
  // The states: every segmented option and chip pressed (any of them can be the pressed one, and
  // the dividers belong to the later ones), the cursor and open rows, an evidence hit.
  const states = queue.cloneNode(true) as HTMLElement;
  states.querySelectorAll(".segmented button, .chip").forEach((b) => b.setAttribute("aria-pressed", "true"));
  const rows = states.querySelectorAll(".queue-table tbody tr");
  rows[0].setAttribute("data-cursor", "true");
  rows[1].classList.add("row-open");
  const hits = kase_.cloneNode(true) as HTMLElement;
  hits.querySelectorAll(".timeline li, .payments-table tbody tr").forEach((r) => r.setAttribute("data-hit", "true"));
  root.append(states, hits);
  return root;
}

// An element is unadjusted (the browser leaves its colours as the page set them) when it, or any
// ancestor, wins forced-color-adjust: none from the forced block, since the property is inherited;
// its pseudo-elements and descendants are unadjusted with it.
function unadjusted(rules: Rule[], el: Element, pseudo: string, narrow: boolean): boolean {
  const inBlock = (r: Rule | undefined) => !!r?.context.some((c) => c.includes("forced-colors: active"));
  if (pseudo && inBlock(winner(rules, el, pseudo, "forced-color-adjust", narrow))) return true;
  for (let n: Element | null = el; n; n = n.parentElement) if (inBlock(winner(rules, n, "", "forced-color-adjust", narrow))) return true;
  return false;
}

afterEach(() => vi.unstubAllGlobals());

describe("forced colours", () => {
  const block = media("forced-colors: active");

  it("restores the markers that colour, backgrounds and shadows carry, with system colours only", () => {
    expect(block).toMatch(/\.badge\s*\{[^}]*outline:/);
    expect(block).toMatch(/\.meter-on\s*\{[^}]*background:\s*CanvasText/);
    expect(block).toMatch(/\.tl-node:not\(\[data-kind="system"\]\)\s*\{[^}]*background:\s*CanvasText/);
    expect(block).toMatch(/aria-pressed="true"\][^{]*\{[^}]*background:\s*Highlight;[^}]*color:\s*HighlightText/);
    expect(block).toMatch(/\.rail-link\[aria-current="page"\][^{]*\{[^}]*background:\s*Highlight/);
    expect(block).toMatch(/data-cursor="true"\][^{]*\{[^}]*outline:/);
    // The rail's marker is drawn over the Highlight fill (HighlightText). On the wide rail it is moved
    // from left of the link, where it would sit over Canvas and under the focus ring, to inside it.
    expect(block).toMatch(/\.rail-link\[aria-current="page"\]::before\s*\{[^}]*background:\s*HighlightText/);
    expect(block).toMatch(/@media \(min-width: 40\.01rem\)\s*\{\s*\.rail-link\[aria-current="page"\]::before\s*\{[^}]*left:\s*0\b/);
    // The colours are the browser's, so no hex, rgb() or token colour is written inside the block.
    expect(block).not.toMatch(/#[0-9a-f]{3,8}\b|rgb\(|hsl\(|var\(--(?!border|focus-width)/i);
  });

  it("is not outranked: every declaration in it wins the cascade on the elements it targets", { timeout: 60_000 }, async () => {
    const fx = await fixture();
    const rules = parseCss(styles);
    const forced = rules.filter((r) => r.context.some((c) => c.includes("forced-colors: active")));
    expect(forced.length).toBeGreaterThan(5);
    for (const narrow of [false, true]) {
      for (const rule of forced) {
        if (!applies(rule.context, narrow)) continue; // a wide-only rule is not in play in the top bar
        for (const selector of rule.selectors) {
          const { pseudo, matchable } = splitSelector(selector);
          const targets = [...fx.querySelectorAll("*")].filter((el) => el.matches(matchable));
          expect(targets.length, `the fixture has an element for ${selector}`).toBeGreaterThan(0);
          for (const el of targets) {
            for (const prop of new Set(rule.decls.map((d) => cascadeKey(d.prop)).flat())) {
              const won = winner(rules, el, pseudo, prop, narrow);
              expect(won?.context.some((c) => c.includes("forced-colors: active")), `${selector} { ${prop} } wins on <${el.outerHTML.slice(0, 70)}>, but ${won?.selectors.join(", ")} (${won?.context.join(" ")}) outranks it`).toBe(true);
            }
          }
        }
      }
    }
  });

  it("leaks no theme colour: wherever the browser's colours are switched off, every colour the base rules paint is replaced", { timeout: 60_000 }, async () => {
    const fx = await fixture();
    const rules = parseCss(styles);
    const inBlock = (r: Rule | undefined) => !!r?.context.some((c) => c.includes("forced-colors: active"));
    // The colour a declaration paints, if it names one (a token, a literal or a keyword), not a size or none.
    const paints = (r: Rule | undefined, key: string) => {
      const decls = r?.decls.filter((d) => cascadeKey(d.prop).includes(key)) ?? [];
      return decls.some((d) => {
        const v = d.value.replace(/var\(--(?:border|focus-width|focus-offset|space-\d+|control-height)\)/g, "");
        if (key === "box-shadow") return v !== "none";
        if (key === "background") return !/^(none|transparent)$/.test(v) && /var\(--|#|rgb|hsl|[A-Za-z]/.test(v);
        if (key === "color") return true;
        return /var\(--|#[0-9a-f]|rgb|hsl|\b(Highlight|HighlightText|Canvas|CanvasText)\b/i.test(v);
      });
    };
    const keys = ["outline-color", "border-color", "box-shadow", "background", "color"];
    let checked = 0;
    for (const narrow of [false, true]) {
      for (const el of fx.querySelectorAll("*")) {
        for (const pseudo of ["", "::before", "::after"]) {
          if (!unadjusted(rules, el, pseudo, narrow)) continue;
          for (const key of keys) {
            for (const state of STATES) {
              if (state === "focus-visible" && !el.matches("a[href], button, input, select, textarea, [tabindex]")) continue;
              const won = winner(rules, el, pseudo, key, narrow, state);
              if (!paints(won, key)) continue;
              checked++;
              expect(inBlock(won), `${el.tagName.toLowerCase()}${el.className ? "." + String(el.className).split(" ").join(".") : ""}${pseudo} (forced-color-adjust: none, ${state}${narrow ? ", narrow" : ""}): ${key} comes from ${won?.selectors.join(", ")}, a theme colour the forced-colours block does not replace`).toBe(true);
            }
          }
        }
      }
    }
    expect(checked, "the check saw the pressed buttons, the chip and the rail link").toBeGreaterThan(20);
  });

  it("lets the filled and hollow marks keep the system colours written for them", () => {
    expect(block).toMatch(/\.meter-seg, \.tl-node\s*\{[^}]*forced-color-adjust:\s*none/);
    expect(block).toMatch(/aria-pressed="true"\][^{]*\{[^}]*forced-color-adjust:\s*none/);
  });
});

describe("narrow screens", () => {
  it("turns the rail into a top bar at 40rem and below", () => {
    const block = media("max-width: 40rem");
    expect(block).toMatch(/\.shell\s*\{[^}]*flex-direction:\s*column/);
    expect(block).toMatch(/\.rail\s*\{[^}]*flex-direction:\s*row/);
    expect(block).toMatch(/\.rail\s*\{[^}]*position:\s*static/);
  });

  it("leaves the account column out once the queue is narrower than 40rem, and keeps the rail's links whole", () => {
    expect(styles).toMatch(/\.queue\s*\{[^}]*container-type:\s*inline-size/);
    expect(styles).toMatch(/@container \(max-width: 40rem\)\s*\{\s*\.queue-table \.col-account\s*\{\s*display:\s*none/);
    const bar = media("max-width: 40rem");
    expect(bar).toMatch(/\.rail-link\s*\{[^}]*overflow-wrap:\s*normal/);
    expect(bar).toMatch(/\.rail-nav\s*\{[^}]*flex:\s*1 1 100%/);
  });

  it("keeps the page as wide as the screen, and scrolls the queue table inside its own box", () => {
    expect(rule("main")).toMatch(/width:\s*100%/);
    expect(rule(".table-scroll")).toMatch(/overflow-x:\s*auto/);
    // Visually hidden text in the table is positioned; without this it escapes the box and widens the page.
    expect(rule(".table-scroll")).toMatch(/position:\s*relative/);
    expect(rule(".queue-table")).toMatch(/min-width:\s*var\(--width-queue-table\)/);
    expect(tokens).toMatch(/--width-queue-table:\s*35rem/);
  });
});

describe("text spacing", () => {
  it("cuts only the account id short; every other queue cell wraps", () => {
    expect(rule(".queue-table .col-account")).toMatch(/white-space:\s*nowrap/);
    expect(rule(".queue-table th, .queue-table td")).not.toMatch(/nowrap|overflow:\s*hidden|text-overflow/);
    expect(rule(".queue-table .badge")).not.toMatch(/overflow|text-overflow/);
  });

  it("lets the rail's words break rather than clip", () => {
    expect(rule(".rail .rail-brand")).toMatch(/overflow-wrap:\s*anywhere/);
    expect(rule(".rail-link")).toMatch(/overflow-wrap:\s*anywhere/);
  });
});

describe("targets", () => {
  it("holds the minimum target at 24px (WCAG 2.5.8) and uses it for the small controls", () => {
    expect(tokens).toMatch(/--target-min:\s*1\.5rem/);
    for (const sel of [".copy", ".evidence-chip", ".queue-table td > a"]) {
      expect(rule(sel), sel).toMatch(/min-height:\s*var\(--target-min\)/);
    }
    expect(rule(".link-target")).toMatch(/padding-block:\s*var\(--space-1\)/);
    // The other controls are --control-height (2rem), above the minimum.
    expect(tokens).toMatch(/--control-height:\s*2rem/);
  });
});

describe("skip link", () => {
  it("is visually hidden until it has focus, and has a visible box when it does", () => {
    expect(rule(".skip-link:not(:focus)")).toMatch(/clip-path:\s*inset\(50%\)/);
    expect(rule(".skip-link")).toMatch(/background:\s*var\(--panel\)/);
    expect(rule(".skip-link")).toMatch(/border:\s*var\(--border\) solid var\(--hairline-strong\)/);
  });
});
