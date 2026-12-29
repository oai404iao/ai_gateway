import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";

// Playwright intercepts /console/v1; neither server proxies to the Gateway.
const server = { host: "127.0.0.1", port: 5174, strictPort: true };

export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: {
    alias: {
      "@": `${import.meta.dirname}/src`,
    },
  },
  server,
  preview: server,
  build: {
    outDir: "node_modules/.vite-e2e",
    minify: false,
  },
});
