import react from "@vitejs/plugin-react";
import { loadEnv } from "vite";
import { defineConfig } from "vitest/config";

export default defineConfig(({ mode }) => ({
  plugins: [react()],
  // The server embeds this folder. Keep .gitkeep, so that Go builds without it.
  build: {
    outDir: "../internal/webui/dist",
    emptyOutDir: true,
    assetsInlineLimit: 0,
    // The first ones with light-dark(). For older ones the build replaces it by
    // rules that ignore what somebody chose.
    cssTarget: ["chrome123", "edge123", "firefox120", "safari17.5"],
  },
  server: { proxy: { "/api": loadEnv(mode, ".", "BGPX_")["BGPX_API"] ?? "http://127.0.0.1:8080" } },
  publicDir: "public",
  test: {
    environment: "jsdom",
    globals: true,
    // A test reads the stylesheet, which is empty otherwise.
    css: true,
    setupFiles: ["src/test/setup.ts"],
    coverage: {
      include: ["src/**/*.{ts,tsx}"],
      exclude: ["src/gen/**", "src/test/**", "src/main.tsx", "src/**/*.test.*"],
      reporter: ["text", "json-summary"],
      reportOnFailure: true,
      thresholds: { lines: 85, statements: 85, functions: 85, branches: 85 },
    },
  },
}));
