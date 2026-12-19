import { useSyncExternalStore } from "react";

// Follows a CSS media query. Without matchMedia (jsdom) it is false, so the
// narrow layout is the default.
export function useMediaQuery(query: string): boolean {
  return useSyncExternalStore(
    (onChange) => {
      const mq = window.matchMedia?.(query);
      mq?.addEventListener("change", onChange);
      return () => mq?.removeEventListener("change", onChange);
    },
    () => window.matchMedia?.(query).matches ?? false,
  );
}
