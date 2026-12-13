import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import type { Plugin } from "vite";
import { assertSafeOutDir, resolveOutDir, writeBuildMarker } from "./scripts/out-dir.mjs";

// The API the dev server proxies to; same-origin from the browser's view.
const apiTarget = process.env.BRAIN_CONSOLE_API ?? "http://127.0.0.1:8080";
const proxied = ["/v1", "/health", "/ready", "/version", "/openapi.json"];
const outDir = resolveOutDir();
const routerBuild = (file: string): string =>
  fileURLToPath(new URL(`./node_modules/react-router/dist/development/${file}`, import.meta.url));

/**
 * Build only: refuses an unsafe output directory before anything is written,
 * and writes the build marker after a successful write (never on a failure).
 */
function outputGuard(dir: string): Plugin {
  return {
    name: "brain-console-output-guard",
    apply: "build",
    buildStart: () => assertSafeOutDir(dir),
    writeBundle: () => writeBuildMarker(dir),
  };
}

/** Source of the theme boot script; the build emits it as assets/theme-boot-<hash>.js. */
const THEME_BOOT = fileURLToPath(new URL("./src/app/boot/theme-boot.js", import.meta.url));
const THEME_BOOT_PREFIX = "assets/theme-boot-";

/**
 * The only classic script: put first in <head>, it sets data-theme from the
 * stored choice before the first paint (no inline script under the CSP).
 * Build: a hashed asset of this origin (scripts/scan-build.mjs keeps it the
 * only classic script and small). Dev: the source file as is.
 */
function themeBoot(): Plugin {
  let building = false;
  return {
    name: "brain-console-theme-boot",
    configResolved(config) {
      building = config.command === "build";
    },
    buildStart() {
      // Dev and vitest serve the source file; only a build has assets to emit.
      if (!building || this.meta.watchMode) return;
      this.emitFile({ type: "asset", name: "theme-boot.js", source: readFileSync(THEME_BOOT, "utf8") });
    },
    transformIndexHtml(html, ctx) {
      const emitted = ctx.bundle ? Object.keys(ctx.bundle).find((name) => name.startsWith(THEME_BOOT_PREFIX)) : undefined;
      if (ctx.bundle && !emitted) throw new Error("theme boot script was not emitted");
      const tag = `<script src="${emitted ? `/${emitted}` : "/src/app/boot/theme-boot.js"}"></script>`;
      const charset = '<meta charset="UTF-8" />';
      if (!html.includes(charset)) throw new Error("index.html lost its charset meta");
      return html.replace(charset, `${charset}\n    ${tag}`);
    },
  };
}

export default defineConfig({
  plugins: [react(), outputGuard(outDir), themeBoot()],
  base: "/",
  clearScreen: false,
  resolve: {
    alias: {
      "@": fileURLToPath(new URL("./src", import.meta.url)),
    },
  },
  server: {
    host: "127.0.0.1",
    proxy: Object.fromEntries(
      proxied.map((path) => [path, { target: apiTarget, changeOrigin: false, ws: false }]),
    ),
  },
  preview: {
    host: "127.0.0.1",
  },
  build: {
    target: "es2022",
    sourcemap: false,
    outDir,
    // The Go side commits dist/.keep; scripts/clean-dist.mjs empties the rest.
    emptyOutDir: false,
    assetsDir: "assets",
    // CSP: no data: script or style URLs, no inline snippets in index.html.
    assetsInlineLimit: 0,
    modulePreload: { polyfill: false },
    cssCodeSplit: true,
    rolldownOptions: {
      // Third-party code in its own chunk, so the build scan can hold our chunks to stricter rules.
      // The graph renderer libraries and the graph widget get chunks of their own (loaded only by the
      // graph pages), named so the build scan can scope its allowances to them; earlier groups win.
      output: {
        codeSplitting: {
          groups: [
            // saveBlob alone: the only chunk of ours the build scan allows a blob: URL in (scripts/scan-build.mjs).
            { name: "download", test: /[\\/]src[\\/]shared[\\/]lib[\\/]download\.ts$/ },
            { name: "vendor-graph", test: /[\\/]node_modules[\\/](?:sigma|graphology[^\\/]*|events|mnemonist|pandemonium|obliterator)[\\/]/ },
            { name: "graph", test: /[\\/]src[\\/]widgets[\\/]graph[\\/](?!renderer[\\/])/, includeDependenciesRecursively: false },
            { name: "vendor", test: /[\\/]node_modules[\\/]/ },
          ],
        },
      },
    },
  },
  test: {
    environment: "node",
    // Tests only: pin both entry points to the ES build. Otherwise one resolves to the
    // CommonJS build and the other to the ES build, giving two router contexts.
    alias: [
      { find: /^react-router$/, replacement: routerBuild("index.mjs") },
      { find: /^react-router\/dom$/, replacement: routerBuild("dom-export.mjs") },
    ],
    include: ["src/**/*.test.ts", "src/**/*.test.tsx", "scripts/**/*.test.ts"],
  },
});
