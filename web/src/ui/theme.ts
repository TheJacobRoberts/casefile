// Theme preference: "system" follows prefers-color-scheme; "light" and "dark"
// are a manual override kept in localStorage. The choice reaches CSS as a
// data-theme attribute on <html> (see tokens.css); "system" removes it.
import { useSyncExternalStore } from "react";

export type Theme = "system" | "light" | "dark";

const KEY = "casefile.theme";
const listeners = new Set<() => void>();

export function getTheme(): Theme {
  const v = localStorage.getItem(KEY);
  return v === "light" || v === "dark" ? v : "system";
}

function apply(theme: Theme): void {
  if (theme === "system") delete document.documentElement.dataset.theme;
  else document.documentElement.dataset.theme = theme;
}

export function setTheme(theme: Theme): void {
  if (theme === "system") localStorage.removeItem(KEY);
  else localStorage.setItem(KEY, theme);
  apply(theme);
  listeners.forEach((l) => l());
}

/** Applies the stored preference; call once before the first render. */
export function initTheme(): void {
  apply(getTheme());
}

export function useTheme(): Theme {
  return useSyncExternalStore((l) => {
    listeners.add(l);
    return () => listeners.delete(l);
  }, getTheme);
}
