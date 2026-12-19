// DEVELOPMENT ONLY. The token lives in sessionStorage (cleared when the tab
// closes) and in a tiny store so components re-render on sign-in or sign-out.

const KEY = "casefile.dev-token";
const listeners = new Set<() => void>();

// Hardcoded copy of internal/platform/devusers (the Go source of truth); the
// backoffice has no users endpoint. Used for sign-in and assignee choices.
export const DEV_USERS = [
  { id: "analyst-1", name: "Test Analyst One", role: "analyst", token: "dev-token-analyst-1" },
  { id: "analyst-2", name: "Test Analyst Two", role: "analyst", token: "dev-token-analyst-2" },
  { id: "lead-1", name: "Test Lead One", role: "lead", token: "dev-token-lead-1" },
  { id: "admin-1", name: "Test Admin One", role: "admin", token: "dev-token-admin-1" },
];

export function getToken(): string | null {
  return sessionStorage.getItem(KEY);
}

export function setToken(token: string | null): void {
  if (token) sessionStorage.setItem(KEY, token);
  else sessionStorage.removeItem(KEY);
  listeners.forEach((l) => l());
}

export function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}
