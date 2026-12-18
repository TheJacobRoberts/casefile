import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { CONTRAST_PAIRS, NON_TEXT_PAIRS } from "./contrastPairs";

// Read from disk: Vitest stubs CSS imports, so ?raw would be empty.
const css = readFileSync("src/ui/tokens.css", "utf8");

// --name: light-dark(<light>, <dark>);
const colours = new Map<string, { light: string; dark: string }>();
for (const m of css.matchAll(/(--[\w-]+):\s*light-dark\(\s*(#[0-9a-f]{6})\s*,\s*(#[0-9a-f]{6})\s*\)/gi)) {
  colours.set(m[1], { light: m[2], dark: m[3] });
}

function channel(v: number): number {
  const s = v / 255;
  return s <= 0.03928 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4;
}
function luminance(hex: string): number {
  const n = parseInt(hex.slice(1), 16);
  return 0.2126 * channel((n >> 16) & 255) + 0.7152 * channel((n >> 8) & 255) + 0.0722 * channel(n & 255);
}
export function contrast(a: string, b: string): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x);
  return (hi + 0.05) / (lo + 0.05);
}

describe("contrast", () => {
  it("computes known ratios", () => {
    expect(contrast("#000000", "#ffffff")).toBeCloseTo(21, 5);
    expect(contrast("#777777", "#777777")).toBeCloseTo(1, 5);
  });

  it("parses the tokens", () => {
    expect(colours.size).toBeGreaterThan(20);
  });

  const cases = CONTRAST_PAIRS.flatMap(([fg, bg]) =>
    (["light", "dark"] as const).map((theme) => ({ fg, bg, theme })),
  );
  it.each(cases)("$fg on $bg is at least 4.5:1 ($theme)", ({ fg, bg, theme }) => {
    const f = colours.get(fg);
    const b = colours.get(bg);
    expect(f, `${fg} is a colour token`).toBeDefined();
    expect(b, `${bg} is a colour token`).toBeDefined();
    expect(contrast(f![theme], b![theme])).toBeGreaterThanOrEqual(4.5);
  });

  const nonText = NON_TEXT_PAIRS.flatMap(([fg, bg]) =>
    (["light", "dark"] as const).map((theme) => ({ fg, bg, theme })),
  );
  it.each(nonText)("$fg on $bg is at least 3:1 ($theme)", ({ fg, bg, theme }) => {
    const f = colours.get(fg);
    const b = colours.get(bg);
    expect(f, `${fg} is a colour token`).toBeDefined();
    expect(b, `${bg} is a colour token`).toBeDefined();
    expect(contrast(f![theme], b![theme])).toBeGreaterThanOrEqual(3);
  });
});

describe("tokens.css behaviour", () => {
  it("pins color-scheme for the explicit themes", () => {
    expect(css).toMatch(/:root\[data-theme="light"\]\s*\{\s*color-scheme:\s*light;\s*\}/);
    expect(css).toMatch(/:root\[data-theme="dark"\]\s*\{\s*color-scheme:\s*dark;\s*\}/);
  });

  it("zeroes every duration token under prefers-reduced-motion", () => {
    const durations = [...css.matchAll(/^\s*(--dur[\w-]*):/gm)].map((m) => m[1]);
    expect(durations.length).toBeGreaterThan(0);
    const block = css.match(/@media \(prefers-reduced-motion: reduce\)\s*\{([\s\S]*?\})\s*\}/);
    expect(block, "reduced-motion block exists").not.toBeNull();
    for (const name of durations) {
      expect(block![1]).toMatch(new RegExp(`${name}:\\s*0ms`));
    }
  });
});

describe("button states", () => {
  const styles = readFileSync("src/styles.css", "utf8");
  it("has a disabled style that every variant's hover leaves alone", () => {
    expect(styles).toMatch(/\.btn:disabled\s*\{[^}]*background:[^}]*border-color:[^}]*text-decoration:\s*none/);
    const hovers = [...styles.matchAll(/^(\.btn[\w-]*:hover[^{]*)\{/gm)].map((m) => m[1].trim());
    expect(hovers.length).toBeGreaterThanOrEqual(3);
    for (const sel of hovers) expect(sel, "a hover must not apply to a disabled button").toContain(":not(:disabled)");
  });
});
