import type { CaseEvent, Payment } from "./types";

// The page anchors an evidence chip can jump to. The Account section's payment
// rows carry paymentAnchor(event_id) as their DOM id and the timeline items
// carry eventAnchor(id); keep both when the account section is restyled.
export const eventAnchor = (id: number): string => `timeline-event-${id}`;
export const paymentAnchor = (eventId: string): string => `payment-${eventId}`;

export interface EvidenceTarget {
  anchor: string;
  // Where the target is, for the chip's accessible name.
  where: "timeline" | "recent payments";
}

// Finds the payment or timeline event an evidence ID from the triage agent
// names, among what the page has loaded. The agent cites timeline events as
// "timeline:<event id>" and payments by their event_id (internal/triage/tools.go);
// any other evidence (case, account, device, linked or similar case) has no
// anchor, so it returns null and the caller shows the ID as plain text.
export function resolveEvidence(
  id: string,
  events: CaseEvent[] | undefined,
  payments: Payment[] | undefined,
): EvidenceTarget | null {
  const m = /^timeline:(\d+)$/.exec(id);
  if (m && events?.some((e) => e.id === Number(m[1]))) return { anchor: eventAnchor(Number(m[1])), where: "timeline" };
  if (payments?.some((p) => p.event_id === id)) return { anchor: paymentAnchor(id), where: "recent payments" };
  return null;
}
