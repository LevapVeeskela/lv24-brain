// Regenerates the API types into a temporary file and fails when the
// committed src/shared/api/generated/schema.d.ts differs. Independent of git.
import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("..", import.meta.url));
const spec = join(root, "../../internal/adapters/httpapi/openapi.json");
const committed = join(root, "src/shared/api/generated/schema.d.ts");
const scratch = mkdtempSync(join(tmpdir(), "brain-console-api-"));
const fresh = join(scratch, "schema.d.ts");
const cli = join(root, "node_modules/openapi-typescript/bin/cli.js");

/** @param {string} text */
const normalize = (text) => text.replace(/\r\n/g, "\n");

try {
  execFileSync(process.execPath, [cli, spec, "-o", fresh], { cwd: root, stdio: ["ignore", "ignore", "inherit"] });
  let current = "";
  try {
    current = readFileSync(committed, "utf8");
  } catch {
    console.error(`api:check: ${committed} is missing; run npm run api:generate`);
    process.exit(1);
  }
  if (normalize(current) !== normalize(readFileSync(fresh, "utf8"))) {
    console.error("api:check: generated API types are stale; run npm run api:generate and commit the result");
    process.exit(1);
  }
  console.log("api:check: generated API types are current");
} finally {
  rmSync(scratch, { recursive: true, force: true });
}
