import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";
import tailwind from "@tailwindcss/vite";
import { writeFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

const outDir = fileURLToPath(
  new URL("../internal/webui/public", import.meta.url),
);

// The build goes straight into the Go embed directory.
export default defineConfig({
  plugins: [
    react(),
    tailwind(),
    {
      // go:embed needs a tracked file when the dashboard is not built.
      name: "keep-embed-dir",
      closeBundle: () => writeFileSync(outDir + "/.keep", ""),
    },
  ],
  build: {
    outDir,
    emptyOutDir: true,
    sourcemap: false,
    rolldownOptions: {
      output: {
        codeSplitting: {
          groups: [
            { name: "react", test: /node_modules[\\/]react(-dom)?[\\/]/ },
          ],
        },
      },
    },
  },
  test: {
    environment: "jsdom",
    include: ["tests/**/*.test.ts?(x)"],
    setupFiles: ["tests/setup.ts"],
  },
  server: { proxy: { "/api": "http://127.0.0.1:8080" } },
});
