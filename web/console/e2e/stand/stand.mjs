#!/usr/bin/env node
// The console's local stand: a seeded brain-server on 127.0.0.1 with its own
// Postgres container. See web/console/e2e/README.md.

import { RefusalError, UsageError, parseStandArgs } from "./lib/config.mjs";
import { runCommand } from "./lib/commands.mjs";
import { Scrubber, createOutput } from "./lib/scrub.mjs";
import { createSystem } from "./lib/system.mjs";

const out = createOutput(new Scrubber());

async function main() {
  const args = parseStandArgs(process.argv.slice(2));
  await runCommand(args, { sys: createSystem(), out, env: process.env });
}

main().catch((error) => {
  if (error instanceof UsageError) {
    out.error(error.message);
    process.exitCode = 2;
    return;
  }
  out.error(error instanceof RefusalError ? `refused: ${error.message}` : `error: ${error.message ?? error}`);
  process.exitCode = 1;
});
