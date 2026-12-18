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
    },
  };
});
