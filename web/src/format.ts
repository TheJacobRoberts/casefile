export function formatTime(iso: string | null | undefined): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString();
}

export function formatAmount(minor: number, currency: string): string {
  try {
    return new Intl.NumberFormat("en-US", { style: "currency", currency }).format(minor / 100);
  } catch {
    return `${(minor / 100).toFixed(2)} ${currency}`;
  }
}

export function ruleLabel(rule: string): string {
  return rule.replace(/_/g, " ");
}

// Age as the queue shows it: "just now", "4 min ago", "3 h ago", "2 d ago",
// then a date once it is a week old. now is passed in so the result is
// testable; a time in the future (clock skew) reads as "just now". Anything
// that is not a date is returned unchanged, like formatTime.
export function relativeTime(iso: string | null | undefined, now: number): string {
  if (!iso) return "";
  const t = new Date(iso).getTime();
  if (Number.isNaN(t)) return iso;
  const seconds = Math.floor((now - t) / 1000);
  if (seconds < 45) return "just now";
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${Math.max(minutes, 1)} min ago`;
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours} h ago`;
  const days = Math.floor(hours / 24);
  if (days < 7) return `${days} d ago`;
  return new Date(t).toLocaleDateString();
}

// Short initials for an assignee id such as "analyst-1": two letters of the
// first part and the first character of each other part ("AN1"), so analyst-1
// and admin-1 stay apart.
export function initials(id: string): string {
  const [first = "", ...rest] = id.split(/[-_\s]+/).filter(Boolean);
  return (first.slice(0, 2) + rest.map((p) => p[0]).join("")).toUpperCase();
}

// A case's status as people say it: "in review", "closed (fraud)".
export function statusLabel(status: string, resolution: string | null): string {
  return status.replace(/_/g, " ") + (resolution ? ` (${resolution})` : "");
}
