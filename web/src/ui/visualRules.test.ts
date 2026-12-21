import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

// The design rules a machine can check (docs/design/ui.md, Design): colours come from tokens, and
// none of the looks the design rules out (gradients, blur, emoji). Durations and easings are
// policed in motion.test.ts. Read from disk: Vitest stubs CSS imports.
const strip = (css: string) => css.replace(/\/\*[\s\S]*?\*\//g, "");
const tokens = strip(readFileSync("src/ui/tokens.css", "utf8"));
const styles = strip(readFileSync("src/styles.css", "utf8"));

const COLOUR_FUNCTIONS = /\b(rgb|rgba|hsl|hsla|hwb|lab|lch|oklab|oklch|color-mix|color)\(/;

// What is wrong with the declarations in one stylesheet, as "property: reason" lines. Colours are
// only a rule outside tokens.css, which is where they are defined.
export function problems(css: string, opts: { colours: boolean }): string[] {
  const out: string[] = [];
  for (const m of css.matchAll(/(?:^|[;{\s])([a-z-]+)\s*:\s*([^;{}]+)/g)) {
    const [prop, value] = [m[1], m[2].trim()];
    if (/gradient\(/.test(value)) out.push(`${prop}: gradient`);
    if (prop === "backdrop-filter" || /\bblur\(/.test(value)) out.push(`${prop}: blur`);
    if (!opts.colours) continue;
    if (/#[0-9a-f]{3,8}\b/i.test(value)) out.push(`${prop}: hex colour ${value}`);
    if (COLOUR_FUNCTIONS.test(value)) out.push(`${prop}: colour function ${value}`);
  }
  return out;
}

// Source files that ship in the bundle: not the tests, which may hold any string. (Vitest stubs
// CSS imports, so the two stylesheets are read from disk above.)
const sources = import.meta.glob(["./**/*.{ts,tsx}", "../**/*.{ts,tsx}", "!./**/*.test.*", "!../**/*.test.*", "!**/*.d.ts"], {
  query: "?raw",
  import: "default",
  eager: true,
}) as Record<string, string>;

describe("design rules in the stylesheets", () => {
  it("reads the stylesheets it is meant to police", () => {
    expect(styles).toContain(".rail");
    expect(tokens).toContain("--accent");
  });

  it("takes every colour in styles.css from a token, and has no gradient or blur anywhere", () => {
    expect(problems(styles, { colours: true })).toEqual([]);
    expect(problems(tokens, { colours: false })).toEqual([]);
  });

  it("catches each look the design rules out (the checker works)", () => {
    const bad = (decl: string) => problems(`.x { ${decl} }`, { colours: true });
    expect(bad("color: #0b5f66")).toHaveLength(1);
    expect(bad("background: #fff")).toHaveLength(1);
    expect(bad("border-color: rgb(0 0 0 / 50%)")).toHaveLength(1);
    expect(bad("color: oklch(60% 0.1 200)")).toHaveLength(1);
    expect(bad("background: color-mix(in srgb, red, blue)")).toHaveLength(1);
    expect(bad("background: linear-gradient(red, blue)")).toHaveLength(1);
    expect(bad("background-image: radial-gradient(red, blue)")).toHaveLength(1);
    expect(bad("backdrop-filter: blur(8px)")).toHaveLength(1);
    expect(bad("backdrop-filter: none")).toHaveLength(1);
    expect(bad("filter: blur(2px)")).toHaveLength(1);
    // Tokens, system colours (forced colours) and ordinary values are fine.
    expect(bad("color: var(--ink); border-color: CanvasText; background: transparent; outline: 2px solid Highlight")).toEqual([]);
    expect(problems(".x { --accent: #0b5f66 }", { colours: false })).toEqual([]);
  });
});

describe("no emoji in the interface source", () => {
  it("has no pictographs in any shipped source file (icons are Lucide)", () => {
    const files = Object.entries({ ...sources, "styles.css": styles, "tokens.css": tokens });
    expect(files.length).toBeGreaterThan(10);
    const found = files.filter(([, text]) => /\p{Extended_Pictographic}/u.test(text)).map(([name]) => name);
    expect(found).toEqual([]);
  });
});
