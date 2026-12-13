import { getToken, setToken } from "./auth";

export class ApiError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

async function request<T>(method: string, path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
  const token = getToken();
  const headers: Record<string, string> = token ? { Authorization: `Bearer ${token}` } : {};
  const init: RequestInit = { headers, signal };
  if (method !== "GET") {
    init.method = method;
    if (body !== undefined) {
      headers["Content-Type"] = "application/json";
      init.body = JSON.stringify(body);
    }
  }
  const res = await fetch(path, init);
  if (res.status === 401) {
    setToken(null);
    throw new ApiError(401, "Not signed in");
  }
  if (!res.ok) {
    let message = `Request failed (${res.status})`;
    try {
      const parsed = await res.json();
      if (parsed && typeof parsed.error === "string") message = parsed.error;
    } catch {
      /* keep the generic message */
    }
    throw new ApiError(res.status, message);
  }
  const text = await res.text();
  return (text ? JSON.parse(text) : undefined) as T;
}

// Every request carries the signed-in token. A 401 drops the token, which
// sends the user back to sign-in.
export function api<T>(path: string, signal?: AbortSignal): Promise<T> {
  return request<T>("GET", path, undefined, signal);
}

// send makes a mutating request. A non-2xx answer throws an ApiError whose
// message is the server's own error text.
export function send<T = unknown>(method: "POST" | "PUT", path: string, body?: unknown): Promise<T> {
  return request<T>(method, path, body);
}
