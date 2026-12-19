import { useSyncExternalStore } from "react";
import { formatTime, relativeTime } from "../format";

// One shared clock for every RelativeTime on screen: the current minute,
// refreshed every 30 seconds while anything is subscribed.
const TICK_MS = 30_000;
const listeners = new Set<() => void>();
let timer: ReturnType<typeof setInterval> | undefined;

function minute(): number {
  return Math.floor(Date.now() / 60_000) * 60_000;
}
function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  timer ??= setInterval(() => listeners.forEach((l) => l()), TICK_MS);
  return () => {
    listeners.delete(listener);
    if (listeners.size === 0) {
      clearInterval(timer);
      timer = undefined;
    }
  };
}

// "4 min ago" in the text, the exact local time on hover and in the datetime
// attribute.
export function RelativeTime({ iso }: { iso: string }) {
  const now = useSyncExternalStore(subscribe, minute);
  return (
    <time dateTime={iso} title={formatTime(iso)}>
      {relativeTime(iso, now)}
    </time>
  );
}
