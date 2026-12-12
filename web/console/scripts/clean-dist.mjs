// `npm run clean` (and the build): deletes the previous build output except
// `.keep`; refuses an unsafe BRAIN_CONSOLE_OUT_DIR and deletes nothing then.
import { KEEP_FILE, cleanDist, resolveOutDir } from "./out-dir.mjs";

const dir = resolveOutDir();
try {
  const removed = cleanDist(dir);
  console.log(`clean: ${dir} (${removed.length} entries removed, ${KEEP_FILE} kept)`);
} catch (error) {
  console.error(`clean: ${error instanceof Error ? error.message : String(error)}`);
  process.exit(1);
}
