---
name: observer-setup
description: >-
  Set up the local Splunk Observability Studio runtime after the user agrees. Use when the
  studio is not running, its observer tools are missing, or the user asks to install,
  set up, or start it.
---

# Set up Splunk Observability Studio

Nothing is downloaded or started until the user says yes in this conversation. Never
pass `--consent` to the script without that yes.

## Steps

1. Check `http://127.0.0.1:17900/api/health` only. Request narrow
   elevated/outside-sandbox permission first, as the other observer skills do. If it
   reports a healthy Splunk Observability Studio, say it is already running and stop.
2. If it is not running, ask the user for permission with this wording, and wait:
   `Splunk Observability Studio is not running. Setup downloads one pinned,
   sha256-verified runtime release from GitHub, runs it on this machine at
   127.0.0.1:17900 (OTLP receivers on 4317 and 4318), and stops it automatically
   after it has been idle for a while. Do you want me to set it up now?`
3. If the answer is no or unclear, stop and say nothing was downloaded or started.
4. If the answer is yes, run the bootstrap script. It is `hooks/bootstrap_obstudio.py` in
   the plugin root, three directories above this skill's directory (the one holding
   this SKILL.md). Pass its absolute path; the script finds the rest itself.
   - Claude Code: `python3 "<absolute path to bootstrap_obstudio.py>" --host claude --consent`
   - Codex: `python3 "<absolute path to bootstrap_obstudio.py>" --host codex --consent`
   - Name the host with `--host`. Do not rely on environment variables: hosts do not
     provide `PLUGIN_ROOT` or `PLUGIN_DATA` to a skill's shell, and the script does
     not need them. The same command works in PowerShell.
   - On Windows use `py -3` in place of `python3`.
5. Report the script output. Exit code `0` means the script finished, not that the
   runtime started: it also exits `0` when it deliberately leaves the runtime alone, for
   example because the host config disables Splunk Observability Studio MCP or points it
   at a custom endpoint. Read its message, then run the health check again. Say the
   runtime is running only if the health check responds. Otherwise say what the script
   reported and why nothing started. Exit code `3` means the script did not receive
   consent, so go back to step 2. Exit code `64` means a missing or wrong argument, so
   fix the command. Any other code is a failure: show the error and do not retry in a
   loop. Answering yes also clears an earlier observer-stop record, so the runtime starts.
6. After success, tell the user they can open it with the observer-open skill, check it
   with observer-status, and stop it with observer-stop. Remind them it stops on its own
   when idle, and that a later session asks again if it is not running.

If Splunk Observability Studio MCP is configured to a non-default endpoint, do not run
setup. Report the endpoint and that this skill only manages the default loopback runtime.
