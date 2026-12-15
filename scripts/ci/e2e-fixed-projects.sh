#!/usr/bin/env bash
# Prints `--project=<name>` for every Playwright project except `default`
# (ut-docs#8082). The `default` project (about 2100 tests) is sharded across
# several CI jobs; every other project owns a fixed server or a fixed file
# order (e2e/playwright.config.ts) and must stay in ONE job, so CI runs them
# together in `playwright (fixed-server)`. Reading the names from the config
# means a new project lands in that job automatically instead of being dropped.
set -euo pipefail
cd "$(dirname "$0")/../../e2e"
CI=1 npx playwright test --list --reporter=json | node -e '
let s = "";
process.stdin.on("data", d => (s += d)).on("end", () => {
  const names = JSON.parse(s).config.projects.map(p => p.name).filter(n => n !== "default");
  if (names.length === 0) { console.error("no non-default Playwright projects found"); process.exit(1); }
  console.log(names.map(n => "--project=" + n).join(" "));
});'
