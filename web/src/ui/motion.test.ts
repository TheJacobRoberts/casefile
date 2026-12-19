import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

// Read from disk: Vitest stubs CSS imports.
const strip = (css: string) => css.replace(/\/\*[\s\S]*?\*\//g, "");
const tokens = strip(readFileSync("src/ui/tokens.css", "utf8"));
const styles = strip(readFileSync("src/styles.css", "utf8"));

// Every transition or animation declaration (shorthand or longhand) with its value.
export function motionDeclarations(css: string): { prop: string; value: string }[] {
  return [...css.matchAll(/(?:^|[;{\s])((?:transition|animation)(?:-[a-z-]+)?)\s*:\s*([^;}]+)/g)].map((m) => ({
    prop: m[1],
    value: m[2].trim(),
  }));
}

const reduced = tokens.match(/@media \(prefers-reduced-motion: reduce\)\s*\{([\s\S]*?\})\s*\}/)![1];
const durationTokens = [...tokens.matchAll(/^\s*(--dur[\w-]*):\s*(\d+)ms/gm)].map((m) => ({ name: m[1], ms: Number(m[2]) }));

// What is wrong with one declaration, as short reasons; empty when it is fine.
export function problems(prop: string, value: string): string[] {
  const out: string[] = [];
  const bare = value.replace(/var\([^)]*\)/g, "");
  if (/\d*\.?\d+m?s\b/.test(bare)) out.push("literal duration or delay");
  if (/cubic-bezier|\bease|\blinear\b|steps\(/.test(bare)) out.push("literal easing");
  if (/infinite/.test(value)) out.push("loops");
  if (/(^|\s)\d+(\s|$)/.test(bare)) out.push("iteration count");
  if (/duration$|^(transition|animation)$/.test(prop) && value !== "none" && !/var\(--dur(-[a-z]+)?\)/.test(value)) {
    out.push("no duration token");
  }
  if (prop.startsWith("transition") && /\ball\b|color|background|border|outline|shadow|fill|stroke|filter/.test(value)) {
    out.push("transitions a theme colour (or everything)");
  }
  return out;
}

describe("motion in CSS", () => {
  const decls = motionDeclarations(styles).concat(motionDeclarations(tokens));

  it("finds the declarations it is meant to police", () => {
    expect(decls.some((d) => d.prop === "animation")).toBe(true);
  });

  it.each(decls)("$prop: $value takes its time and easing from tokens, does not loop and leaves theme colours alone", ({ prop, value }) => {
    expect(problems(prop, value)).toEqual([]);
  });

  it("uses only duration tokens that exist, are at most about 200ms, and are zero under reduced motion", () => {
    const used = new Set([...(styles + tokens).matchAll(/var\((--dur[\w-]*)\)/g)].map((m) => m[1]));
    expect(used.size).toBeGreaterThan(0);
    for (const name of used) {
      const t = durationTokens.find((d) => d.name === name);
      expect(t, `${name} is defined`).toBeDefined();
      expect(t!.ms).toBeLessThanOrEqual(200);
      expect(reduced, `${name} is zeroed`).toMatch(new RegExp(`${name}:\\s*0ms`));
    }
  });

  it("does not turn on smooth scrolling in CSS (the page scrolls smoothly from script, and not under reduced motion)", () => {
    expect(styles + tokens).not.toMatch(/scroll-behavior/);
  });

  it("has no view transition anywhere: it caught the pointer for its whole run, so views fade in with CSS instead", () => {
    const sources = ["src/App.tsx", "src/styles.css", "src/ui/tokens.css"].map((f) => readFileSync(f, "utf8")).join("\n");
    expect(sources).not.toMatch(/view-transition|startViewTransition/i);
  });

  it("fades each view in once on mount, from tokens, and the fade is zeroed under reduced motion", () => {
    const rule = styles.match(/(?:^|\n)\s*([^{}\n]*\.case-view[^{}]*)\{([^}]*)\}/);
    expect(rule, "a rule styles the case view").not.toBeNull();
    expect(rule![1]).toMatch(/\.queue/);
    expect(rule![1]).toMatch(/\.approvals/);
    expect(rule![2].trim()).toBe("animation: fade-in var(--dur) var(--ease);");
    expect(styles).toMatch(/@keyframes fade-in\s*\{\s*from\s*\{\s*opacity:\s*0;?\s*\}\s*\}/);
    expect(reduced).toMatch(/--dur:\s*0ms/);
    // The classes the rule names are on the views themselves.
    expect(readFileSync("src/CaseDetail.tsx", "utf8")).toMatch(/<article className="case-view">/);
    expect(readFileSync("src/Queue.tsx", "utf8")).toMatch(/<section className="queue">/);
    expect(readFileSync("src/Approvals.tsx", "utf8")).toMatch(/<div className="approvals">/);
  });

  it("gives every animation shorthand and every animation-name an explicit token duration", () => {
    const rules = [...styles.matchAll(/\{([^{}]*)\}/g)].map((m) => m[1]).filter((b) => /animation(-name)?\s*:/.test(b));
    expect(rules.length).toBeGreaterThan(0);
    for (const body of rules) {
      const withDuration = /animation\s*:[^;]*var\(--dur(-fast)?\)/.test(body) || /animation-duration\s*:\s*var\(--dur(-fast)?\)/.test(body);
      expect(withDuration, `no token duration in { ${body.trim()} }`).toBe(true);
    }
  });
});

describe("the policing itself", () => {
  it.each([
    ["animation", "x 150ms var(--ease)", "literal duration or delay"],
    ["animation", "x var(--dur) ease-out", "literal easing"],
    ["animation", "x var(--dur) var(--ease) infinite", "loops"],
    ["animation", "x var(--dur) var(--ease) 3", "iteration count"],
    ["animation", "x 1s", "no duration token"],
    ["animation-duration", "0.2s", "literal duration or delay"],
    ["transition", "background-color var(--dur-fast) var(--ease)", "transitions a theme colour (or everything)"],
    ["transition", "all var(--dur) var(--ease)", "transitions a theme colour (or everything)"],
  ])("flags %s: %s", (prop, value, reason) => {
    expect(problems(prop, value)).toContain(reason);
  });

  it("passes a token-based one-shot fade", () => {
    expect(problems("animation", "fade-in var(--dur) var(--ease)")).toEqual([]);
    expect(problems("transition", "opacity var(--dur) var(--ease)")).toEqual([]);
  });

  it("reads shorthand and longhand declarations out of CSS", () => {
    expect(motionDeclarations(".a{animation: x 1s}.b{transition-duration: 2s; color: red}").map((d) => d.prop)).toEqual([
      "animation",
      "transition-duration",
    ]);
  });
});
