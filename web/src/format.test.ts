import { describe, expect, it } from "vitest";
import { initials, relativeTime, statusLabel } from "./format";

const NOW = Date.parse("2026-03-10T12:00:00Z");
const ago = (ms: number) => new Date(NOW - ms).toISOString();
const S = 1000;
const MIN = 60 * S;
const H = 60 * MIN;
const D = 24 * H;

describe("relativeTime", () => {
  it.each([
    ["0 seconds", "just now", 0],
    ["44 seconds", "just now", 44 * S],
    ["45 seconds", "1 min ago", 45 * S],
    ["59 seconds", "1 min ago", 59 * S],
    ["1 minute", "1 min ago", MIN],
    ["4 minutes 59 seconds", "4 min ago", 4 * MIN + 59 * S],
    ["59 minutes", "59 min ago", 59 * MIN],
    ["60 minutes", "1 h ago", H],
    ["23 hours 59 minutes", "23 h ago", 23 * H + 59 * MIN],
    ["24 hours", "1 d ago", D],
    ["6 days 23 hours", "6 d ago", 6 * D + 23 * H],
  ])("%s ago reads %s", (_age, want, ms) => {
    expect(relativeTime(ago(ms), NOW)).toBe(want);
  });

  it("falls back to a date from a week on", () => {
    const iso = ago(7 * D);
    expect(relativeTime(iso, NOW)).toBe(new Date(iso).toLocaleDateString());
  });

  it("treats a time in the future as just now", () => {
    expect(relativeTime(ago(-5 * MIN), NOW)).toBe("just now");
  });

  it.each([
    [null, ""],
    [undefined, ""],
    ["", ""],
    ["not a date", "not a date"],
  ])("handles %j", (input, want) => {
    expect(relativeTime(input, NOW)).toBe(want);
  });
});

describe("initials", () => {
  it.each([
    ["analyst-1", "AN1"],
    ["admin-1", "AD1"],
    ["lead-1", "LE1"],
    ["someone", "SO"],
    ["x", "X"],
    ["", ""],
  ])("%j is %j", (id, want) => {
    expect(initials(id)).toBe(want);
  });
});

describe("statusLabel", () => {
  it.each([
    ["open", null, "open"],
    ["in_review", null, "in review"],
    ["closed", "fraud", "closed (fraud)"],
  ])("%s with %j is %j", (status, resolution, want) => {
    expect(statusLabel(status, resolution)).toBe(want);
  });
});
