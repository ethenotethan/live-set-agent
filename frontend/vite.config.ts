import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

// In development the page is served by Vite and the API by the Go server on 8770,
// which on your own machine serves the admin API too.
export default defineConfig({
  plugins: [react()],
  server: { proxy: { "/api": "http://127.0.0.1:8770", "/admin-api": "http://127.0.0.1:8770" } },
});
