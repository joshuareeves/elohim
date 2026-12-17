import tailwindcss from "@tailwindcss/vite";
import vue from "@vitejs/plugin-vue";
import { defineConfig } from "vitest/config";

export default defineConfig({
  plugins: [vue(), tailwindcss()],
  server: {
    // The repo lives on the Windows drive (/mnt/e) and file-change events
    // don't cross into WSL, so the dev server has to poll to hot-reload.
    watch: { usePolling: true },
  },
  test: {
    environment: "jsdom",
  },
});
