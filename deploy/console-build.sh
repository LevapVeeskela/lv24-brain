#!/bin/sh
# Builds the web console into internal/adapters/webconsole/dist/, the
# directory brain-server embeds, the way deploy/Dockerfile does. The release
# workflow and the release-check job of CI run it before GoReleaser, so the
# released brain-server binaries serve the console instead of the
# placeholder. The output directory is gitignored (except .keep), so the
# tree GoReleaser sees stays clean. Needs Node >= 22 (web/console engines).
set -eu
root="$(cd "$(dirname "$0")/.." && pwd)"
out="$root/internal/adapters/webconsole/dist"
cd "$root/web/console"
# Nothing here may download a browser or run an install script.
PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 npm ci --ignore-scripts --no-audit --no-fund
npm run build
test -f "$out/index.html" || { echo "console-build: no index.html in $out" >&2; exit 1; }
