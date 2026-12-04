"use strict";

const test = require("node:test");
const assert = require("node:assert/strict");
const path = require("node:path");
const fs = require("node:fs");
const os = require("node:os");
const { spawnSync } = require("node:child_process");

const EMIT_CLAUDE = path.join(__dirname, "..", "emit_claude.cjs");
const POSIX_ONLY = "relies on POSIX shebang scripts and PATH lookup semantics";

// claude-hooks.json gives the SessionStart hook a 10s timeout. Bound our own
// wait just above it so a regression that hangs shows up as a fast failure.
const HOOK_TIMEOUT_MS = 15_000;

// Node's spawnSync searches the PATH of the env object passed in, so replacing
// just PATH makes python3, py and python all resolve to ENOENT.
function emitEnv(pathValue) {
  const env = { ...process.env };
  delete env.PATH;
  delete env.Path;
  delete env.PATHEXT;
  if (pathValue !== undefined) {
    env.PATH = pathValue;
  }
  return env;
}

function runEmitClaude(env, options = {}) {
  return spawnSync(process.execPath, [EMIT_CLAUDE], { env, encoding: "utf8", ...options });
}

test("skips quietly with exit 0 when no python interpreter is on PATH, so a session is never disturbed", () => {
  const result = runEmitClaude(emitEnv(""), { timeout: HOOK_TIMEOUT_MS });

  assert.equal(result.signal, null, "the launcher should exit on its own well inside the hook's deadline");
  assert.equal(result.status, 0);
  assert.match(result.stderr, /repository correlation skipped: Python 3 was not found\.\s*$/);
});

test(
  "invokes the first interpreter found on PATH with the emit script and forwards its exit status",
  { skip: process.platform === "win32" ? POSIX_ONLY : false },
  () => {
    const fakeBinDir = fs.mkdtempSync(path.join(os.tmpdir(), "obstudio-fake-python-"));
    const argsFile = path.join(fakeBinDir, "args.txt");
    const hostFile = path.join(fakeBinDir, "host.txt");
    fs.writeFileSync(
      path.join(fakeBinDir, "python3"),
      `#!/bin/sh\necho "$@" > "${argsFile}"\necho "$OBSTUDIO_PLUGIN_HOST" > "${hostFile}"\nexit 7\n`,
      { mode: 0o755 },
    );

    try {
      const result = runEmitClaude(emitEnv(fakeBinDir));
      assert.equal(result.status, 7);
      assert.match(fs.readFileSync(argsFile, "utf8"), /emit_repository_correlation\.py\s*$/);
      assert.equal(fs.readFileSync(hostFile, "utf8").trim(), "claude");
    } finally {
      fs.rmSync(fakeBinDir, { recursive: true, force: true });
    }
  },
);

test("the hook manifest runs only the emit launcher on session start and resume", () => {
  const manifest = JSON.parse(fs.readFileSync(path.join(__dirname, "..", "claude-hooks.json"), "utf8"));
  const entries = manifest.hooks.SessionStart;

  assert.equal(entries.length, 1);
  assert.equal(entries[0].matcher, "startup|resume");
  assert.equal(entries[0].hooks.length, 1);
  assert.equal(entries[0].hooks[0].type, "command");
  assert.equal(entries[0].hooks[0].command, 'node "${CLAUDE_PLUGIN_ROOT}/hooks/emit_claude.cjs"');
  assert.deepEqual(Object.keys(manifest.hooks), ["SessionStart"]);
});
