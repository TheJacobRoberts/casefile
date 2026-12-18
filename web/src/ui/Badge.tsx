import type { ReactNode } from "react";

export type Tone = "open" | "review" | "closed" | "low" | "med" | "high" | "warn" | "danger";

// The badge tone for each case status.
export const STATUS_TONE: Record<string, Tone> = { open: "open", in_review: "review", closed: "closed" };

// A state label. Colour is never the only signal: the text always says it.
export function Badge({ tone, children }: { tone: Tone; children: ReactNode }) {
  return <span className={`badge badge-${tone}`}>{children}</span>;
}
