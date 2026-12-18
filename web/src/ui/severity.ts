export type Severity = "low" | "med" | "high";

// Scores run 0 to 100 (internal/platform/rules); every rule starts at 60.
// Three steps: below 70 is low, 70 to 79 medium, 80 and up high.
export function severity(score: number): Severity {
  if (score >= 80) return "high";
  if (score >= 70) return "med";
  return "low";
}

export const SEVERITY_LABEL: Record<Severity, string> = { low: "Low", med: "Medium", high: "High" };
// Bar segments filled per step: shape and count carry the severity as well as colour.
export const SEVERITY_FILLED: Record<Severity, number> = { low: 1, med: 2, high: 3 };
