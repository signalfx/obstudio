#!/usr/bin/env node
"use strict";

// The SessionStart hook only reports which repository a Claude Code session
// belongs to, and only for users who opted in with `obstudio token-telemetry
// enable`. It never downloads or starts anything. Python's executable name
// differs between Unix and Windows, so keep that portability boundary here.
// The event is best effort: a missing interpreter must never disturb a session.
const { spawnSync } = require("node:child_process");
const path = require("node:path");

const emitScript = path.join(__dirname, "emit_repository_correlation.py");
const candidates = [
  ["python3", []],
  ["py", ["-3"]],
  ["python", []],
];

for (const [command, prefix] of candidates) {
  const result = spawnSync(command, [...prefix, emitScript], {
    env: { ...process.env, OBSTUDIO_PLUGIN_HOST: "claude" },
    stdio: "inherit",
  });
  if (result.error && result.error.code === "ENOENT") {
    continue;
  }
  if (result.error) {
    process.stderr.write(`could not start ${command}: ${result.error.message}\n`);
    process.exit(0);
  }
  process.exit(result.status === null ? 0 : result.status);
}

process.stderr.write("Splunk Observability Studio repository correlation skipped: Python 3 was not found.\n");
process.exit(0);
