// PostToolUse hook: formats a Go file after Claude edits it. A file that
// doesn't parse is reported back to Claude (exit 2) instead.
import { spawnSync } from "node:child_process";
import { readFileSync } from "node:fs";

const file = JSON.parse(readFileSync(0, "utf8")).tool_input?.file_path ?? "";
if (file.endsWith(".go")) {
  const run = spawnSync("gofmt", ["-w", file], { encoding: "utf8" });
  if (run.status) {
    console.error(`gofmt: ${run.stderr}`);
    process.exit(2);
  }
}
