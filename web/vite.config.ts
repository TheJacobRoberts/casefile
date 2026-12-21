import { loadEnv } from "vite";
import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";

// The dev server proxies /v1 to the backoffice so the backend needs no CORS.
// Override the target with CASEFILE_API (default: the Compose backoffice).
export default defineConfig(({ mode }) => {
  const api = loadEnv(mode, ".", "CASEFILE_").CASEFILE_API ?? "http://localhost:8081";
  return {
    plugins: [react()],
    server: { port: 5173, proxy: { "/v1": api } },
    test: {
      environment: "jsdom",
      globals: true,
      setupFiles: ["./src/test-setup.ts"],
      // The 5s default is too tight when Docker, the Go tests or Chrome share the machine (make
      // verify, a review run): a slow test then times out although nothing is wrong. A hung test
      // still fails, 10s later.
      testTimeout: 15_000,
      hookTimeout: 15_000,
    },
  };
});
