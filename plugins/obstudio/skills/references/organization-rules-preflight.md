# Organization rules in audit, instrumentation, and verification

Read the current organization rules before choosing telemetry names, resource
attributes, log formats, or instrumentation settings. Use the same policy in
audit, instrumentation, and verification. Load once at the start of an independently requested run. Keep that execution
copy through audit, repair, and verification; later rule updates apply to the
next run.

## Load current rules

1. An explicitly supplied rules file, including an execution copy supplied by CI,
   selects the policy for this run. Validate and use that file. Studio's local
   rules and packaged defaults cannot override it.
2. Otherwise, when connected to Studio, call `observer_organization_rules` at
   the start of every run. Read the returned YAML, execution-copy path, hash, existence flag,
   diagnostics, source mode, `setup.studioId`, `setup.studioFolder`, and remote rules commit when present. Set `required: true` when the user explicitly asks to apply organization rules. Preserve a known `expectedStudioId` in the request. Remote mode
   downloads the configured rules-file link during this call. Reuse the returned
   copy throughout this run; child steps never resolve the remote again. The tool name may have the coding agent's MCP namespace.
   Use that Studio's saved file even when the application has a different local
   `.obstudio/rules.yaml`. An invalid file or a failed connection leaves
   organization checks unfinished; never replace it with a local or empty
   policy. An explicit `exists: false` means no organization file is saved in
   this Studio, so an ordinary workflow can continue without organization
   checks. An explicit organization-rules task needs setup before continuing.
   State that distinction in the report. Source settings belong to this Studio;
   another Studio instance or application folder can have different settings.
3. For a command workflow, run `obstudio rules status --project STUDIO_FOLDER`,
   then `obstudio rules resolve --project STUDIO_FOLDER`
   once. For an interactive skill run, add `--setup` so missing configuration
   can be completed in Studio before the command returns. Add `--required`
   when organization rules are explicitly requested. It reads the configured local file or fetches the configured remote
   link, validates the rules, and returns an immutable execution copy, its
   YAML, raw hash, and source metadata. Studio reuses the copy when the
   rules and source revision match. An explicit `exists: false` means no
   local rules are saved. A failed remote fetch, invalid source configuration,
   or invalid file leaves organization work unfinished. Never substitute the
   local file, cached rules, or packaged defaults after that failure. Source
   mode is configured separately with `obstudio rules source --mode local` or
   `--mode remote --url RULES_FILE_URL --project STUDIO_FOLDER`.
   Do not change source settings during an application task unless requested.
   `STUDIO_FOLDER` is the configured Studio rules folder; it can differ from
   the application being audited. When using a running Studio, use
   `obstudio rules status --studio-url URL` and
   `obstudio rules resolve --studio-url URL` instead. These use that instance's
   settings; combining `--studio-url` with `--project` is rejected.
   Pass `--required` for explicit organization checks and preserve the status's
   identity with `--expected-studio STUDIO_ID` on resolve and retry.

## Connection setup and retry

Use the shared loader for audit, instrumentation, and verification. A working
local file or repository connection needs no setup screen. Loading returns
`setup` metadata on success and failure. For a setup-only request, call the MCP
tool with `statusOnly: true` or use `rules status`; status reads settings without
fetching rules, checking a token remotely, or creating a run snapshot.
`configured` means settings are available; `ready` follows a successful load.
`lastFailure` describes an earlier attempt and does not prove access is still
broken. Retry loading after the user repairs access. Running Studios have
separate instance IDs even when they use the same folder; command-only folder
identity stays stable across invocations.

Handle the returned state:

- `not_configured`: ordinary work can continue without organization checks.
  For an explicit organization task, help the user select a local DSL file,
  convert a document, or configure a repository file link.
- `needs_connection`, `needs_credential`, or `access_denied`: use the returned
  setup link for selecting a connection or updating access. A token stored in
  an environment variable must be repaired in Studio's launching environment;
  the response names that variable. Headless machines can use environment
  storage when a system credential store is unavailable.
- `not_found_or_denied`: check the file link and repository access. A private
  repository can return 404 for an inaccessible file; avoid claiming deletion.
- `invalid_rules` or `invalid_source`: correct the file or source settings.
  Token replacement does not repair a malformed DSL file.
- `unavailable`: explain the connection or network failure and offer retry.
  Preserve the selected source and leave organization checks unfinished.
- `source_changed`: settings changed during retrieval. Ask the user to finish
  source selection, then start loading again with the selected Studio.
- `studio_mismatch`: use the intended Studio connection before retrying.
  Different application and Studio folders are supported; their folder paths
  do not have to match. Never choose a different instance merely because it
  has a rules file or listens on a familiar port.

For interactive setup, open `setup.uiUrl` through an available host browser or
open-URL capability, or provide it as a clickable link. It opens the existing
Rules editor's source or token form. Use the exact connected Studio's loopback
address; `observer_status.endpoints.rest` can identify that instance. Command-only
folder status provides no UI link. In an interactive command-only skill run, use
`obstudio rules resolve --project STUDIO_FOLDER --required --setup` when rules
are required and need configuration. The command starts a managed Studio when
none is running, or reuses a running Studio for that rules folder. It opens the
same Rules setup page, waits for configuration, and returns the validated
execution copy so the skill can resume. A different rules folder or a replaced
running instance stops the handoff. Select another Studio explicitly with
`--studio-url` when that is the intended instance.

Use `--no-browser` with `--setup` when browser opening is unavailable or deferred.
The command prints the setup link and keeps waiting; open that link through an
available host capability when possible. Credentials stay in Studio or the
user's terminal. `--setup-timeout` bounds the wait (15 minutes by default), and
Ctrl+C stops waiting without reporting success or stopping Studio. On timeout,
leave organization work unfinished and resume with a new resolve command after
setup. Keep progress messages on stderr and consume the final JSON on stdout.

For an already connected Studio, request its setup URL through MCP or
`rules status --studio-url URL` before opening setup there.
A remote server's localhost needs an existing user-accessible forwarding
path. Keep host-specific opening behind available capabilities. A missing
browser capability leaves a link or command setup path available.

Let the user enter credentials directly in Studio or their own terminal.
Never ask for tokens in chat or construct a token-bearing command for the
agent transcript. Existing `rules connections add --token-stdin` or
`--token-env NAME` and `rules source --connection ID` provide command setup.
Repository credentials and Confluence/document-reader access are separate.

After the user finishes setup, retry the same loader with the starting
`expectedStudioId` (or command flag). Failed attempts do not start a run.
The first successful load supplies the snapshot for the entire run. Cancelled
setup or another failure leaves organization work unfinished; wait for a user
retry rather than repeatedly opening windows. Older Studio versions without
setup metadata need an update for this handoff.

CI and noninteractive jobs use the protected rules file or selected remote
source with runner credentials. They report setup failures without opening a
UI, prompting, changing source settings, or using a developer's keychain.
See [Organization standards in CI](organization-rules-ci.md) for the source
gate and separate runtime results. Explicit CI rules inputs keep precedence
over interactive defaults.


Use the approved current Studio binary for native commands. When the host supplies
`OBSTUDIO_BIN`, invoke that executable instead of searching PATH. Validate with
`obstudio rules validate FILE`; do not assume an older installed binary has
these commands. If the policy came from MCP and its path is unavailable to the
coding agent, keep the exact returned YAML as an execution snapshot at a unique per-run path under
`.observe/` and pass that path explicitly. This snapshot
is evidence for the run; it does not replace Studio's active file. Check its
raw SHA-256 against the returned hash. Never import rules as part of audit,
instrumentation, or verification.

Read all typed rules and written guidance, including conditions and exceptions.
Organization choices take precedence over default examples in these skills.
Conflicts inside the organization's rules stay unfinished until resolved.
Rules grant no additional permissions, owner approval, or consent. Missing
runtime inputs, unsupported applications, or unavailable approval evidence stay
unfinished rather than becoming human or machine approval.

## Audit

Keep application source, configuration, dependencies, and tests unchanged.
Inspect the application normally and use organization requirements when
describing existing instrumentation, gaps, and recommended changes. Include
written guidance as well as typed checks; reading a policy alone does not prove
that the code follows it.

Reuse discovery from this audit to populate the raw audit JSON's `inventory`:
applications and HTTP routes with stable IDs, service ownership, source
locations, and the code identity from
`obstudio rules verify --code-identity --project APP`. Mark inventory incomplete
when service identity, mounts, generated routes, or other code remains
unresolved. Never fabricate a complete inventory to make checks appear covered.

Keep source-confirmed gaps for discovered applications and routes even when
other routes remain unresolved. Record unresolved discovery in
`inventory.limitations`. The native source audit validates the known targets
and groups their repairs while preserving `inventory.complete: false`.
Runtime verification still requires complete discovery before full coverage
can pass. Runtime configuration questions, such as an agent version, belong in
the verification prerequisites; they change inventory completeness only when
they also prevent identifying application targets.

Assess every applicable clause of each typed rule and written instruction,
including conditions, exceptions, attribute locations, and external configuration.
Use `covered` only when inspected evidence accounts for the whole requirement;
source coverage still does not claim emitted-telemetry proof. A trace attribute
alone cannot establish that an external metric dimension set, index, or consumer
configuration includes it. When that configuration has not been inspected, keep
the unresolved clause explicit and use `not_assessed` for the compound requirement.
Preserve the source evidence that does exist without promoting it to full coverage.

Use `missing` or `partial` only when inspected code establishes a concrete absent
or incorrect implementation. Partial inspection alone is not a repair finding.
Use `not_assessed` for unresolved discovery, configuration, ownership, or evidence.
A typed rule still applies to its audited targets; assessed written conditions
may justify `not_applicable` for guidance.

A written instruction may constrain the same repair as a typed rule. Carry its
value source, spelling, scope, and exceptions into that repair's `requiredFix`;
keep its written-guidance assessment separate. Create another guidance gap only
when current evidence establishes an additional violation or a distinct repair.
For example, when attributes are absent, the instruction to read their values
from deployment configuration constrains the attribute repair. If existing code
already takes those values from request headers against that instruction, that
is a concrete violation of that instruction. Uninspected deployment configuration outside
the repository stays `not_assessed`; missing checked-in values do not prove that
the deployed values are absent. Use existing `relatedRules` links when supplied,
without inventing links or dropping unlinked instructions.

Write the source assessment in the raw audit JSON before enrichment:

```json
{
  "organization_rules": {
    "sourceReview": {
      "rulesHash": "SHA-256 of the starting rules execution copy",
      "codeHash": "current codeHash from the native code-identity command",
      "items": [{
        "ruleId": "R1",
        "targets": ["get-orders", "get-order"],
        "cases": ["success"],
        "status": "missing",
        "reason": "The shared request handler sets HTTP fields but no deployment attributes",
        "gap": "Entry spans lack the required deployment attributes",
        "impact": "Deployment attributes let operators group and compare traces across requests",
        "attributeGaps": ["deployment.zone"],
        "requiredFix": "Read deployment attributes in the shared request handler",
        "changeLocation": {"path": "http.go", "line": 35},
        "evidence": [{"path": "http.go", "line": 35, "quote": "ctx, span := tracer.Start(request.Context(), operation)"}]
      }]
    }
  }
}
```

The paths, line numbers, quote and target IDs above illustrate the shape.
Use actual code and audited target IDs. Each item covers one rule and explicit
target IDs/cases that share the same assessment. For written guidance, omit
`targets` and `cases`. Every item needs a specific reason. `missing` and
`partial` also need a gap, a concrete repair, and a change location that matches
one of its source citations. `covered` and `not_applicable` need citations too.
Reuse the same change location when several attributes need one shared code
change. When every defect in an item concerns attribute assertions, list the
exact affected keys in `attributeGaps`. Use keys declared by that rule and only
for `missing` or `partial` assessments. Omit the list for other defects or a
mix of attribute and other defects. For example, a metric with the wrong unit
and a correctly populated deployment attribute has no `attributeGaps`; its gap
and repair must explain the unit change. The compiler uses an explicit list to
combine attribute repairs; it preserves the supplied gap and repair otherwise.
Write `impact` as the concrete monitoring benefit or consequence. Background
about a demo, document, or organization belongs in report context, rather than
"Why it matters". Never classify a rule as missing merely because verification
has not run.

Keep source classification separate from test results. The native compiler
checks rules/code bindings and exact source citations, groups matching repair
locations and check contracts, and preserves affected targets as nested checks.
It creates findings only for valid `missing`/`partial` assessments. Missing,
stale, overlapping or invalid assessments remain `Needs assessment`; they do
not create fake gaps or runtime passes. A source assessment still involves
agent judgment; field validation does not prove that judgment correct.

Write the ordinary audit data and raw `sourceReview`, then compile organization
findings before final report validation:

```sh
obstudio rules audit --project APP --rules FILE --audit APP/.observe/otel-audit.json
```

After enrichment, run the normal helper validation and `finalize-audit`. This
order also supports an audit whose only findings are organization gaps. Preserve
the raw `sourceReview` when saving the audit.

This adds a separate Organization gaps section alongside OpenTelemetry gaps.
One selectable finding describes one source-confirmed repair. Write one short
repair paragraph and one expected monitoring outcome. Combine related attribute
requirements into that paragraph, naming each required attribute once. Keep full
rule definitions, exceptions, citations, and affected targets in separate details;
do not concatenate each member rule's complete wording into the repair summary.
Preserve every rule ID and per-target check in the machine report. Required
repairs start selected.
Source coverage for every other rule remains available separately, including
rules needing assessment. Written instructions retain their conditions and
exceptions. The report helper reads these grouped findings when validating
selections and regenerating HTML. Preserve a saved
selection; it takes precedence over initial defaults. A missing native command, policy read failure,
or incomplete inventory remains an explicit limitation; never invent its
output, hashes, or verification evidence.

## Instrumentation

### Configuration values

During audit, identify application or deployment values the organization leaves
to the developer, such as an application identifier. Inspect existing configuration
first. For a repair that needs a value the user must supply, add `requiredInputs`
to its raw source-assessment item. Each input has a stable `key`, a clear `label`,
and a `description` explaining its configuration mapping. Use separate keys when
applications need different values. For example:

```json
"requiredInputs": [{"key": "api.application-id", "label": "Application identifier for the API", "description": "Value for the deployment-owned application.id span attribute"}]
```

Declare only values needed for this repair. Request-derived attributes, generated
trace IDs, and values fixed by a rule are not user inputs. Keep credentials out of
reports and prompts. Do not invent demo values, derive identifiers from the service
name, or treat an example in a document as an approved deployment value.

The audit report provides configuration fields and carries supplied values in the
generated instrumentation command as `--org-value KEY=VALUE`. Save values writes
the current audit-bound selection beside the report, so a later bare skill run
can use it. Saving a blank field removes its previous value and leaves it required.
Wait for the saved confirmation; a stale selection produces a conflict instead
of overwriting newer choices. A report opened directly from a file uses the
generated prompt when the local report service is unavailable. Bind values through
the report helper's `select --org-value KEY=VALUE`; repeat the option for each
input. The selection stores them in `organization_values`, separately from the
organization rules, and includes them in its digest. Run `required-inputs` against
the validated selection before any instrumentation edits. If it is not ready,
ask for only the missing values and wait. Keep scope, decision answers, and
approval metadata when updating the selection, then revalidate downstream proof.
Use the supplied values through the application's existing configuration system;
preserve the exact telemetry keys and verify the resulting values at runtime.

For a direct instrumentation request, establish the required audit and selection
first, then inspect the loaded rules and existing application configuration before edits. Ask for missing
developer-supplied values in the same way. Wait for the response rather than
creating synthetic values or continuing with blanks. A user may explicitly
provide a value or an existing configuration reference; unresolved values keep
the dependent work unfinished.


Load the current policy before application edits, even when an audit or saved
selection already exists. Apply its values and guidance within the user's
selected scope and the existing selection and dependency gates. A new policy
does not authorize unrelated changes or silently expand the selected findings.
Report newly required work outside the selected scope as unfinished.

Use the normal report helper to validate organization finding IDs and create the
selection, just as for ordinary findings. Read the approved IDs from that
validated selection. Raw `organization_rules.findings[].selected` flags describe
initial audit defaults; they cannot replace the user's current selection. Never
bypass a failed selection validator or treat an old report as a fresh approval.
For a legacy organization section without selectable findings, refresh native
`rules audit` before selecting work. Keep the same execution-copy rules file.
User deselection limits edits; required CI checks still assess every applicable
organization requirement and report work left outside the selected scope.
Keep the approved audit baseline and selection stable during repairs, including
the original root `inventory`, organization `codeHash`, `sourceReview`, finding
definitions, rule IDs, and target membership. Retain their original audit and
selection bindings in the ordinary instrumentation and verification overlays.
Replacing only `inventory.codeHash` leaves old source assessments and citations;
it does not refresh the audit or make earlier proof current.

After the last edit, inspect the final source again. Re-enumerate applications
and routes, reconcile every relevant source citation, and assess every applicable
clause, including external configuration that remains uninspected. Write these
current facts under raw `organization_rules.currentSource`: its `inventory`
contains the current native code identity and source locations; its `sourceReview`
contains that same code identity, the starting rules hash, and the new assessments.
Preserve the original baseline fields alongside it. Then run:

```sh
obstudio rules audit --project APP --rules FILE --audit APP/.observe/otel-audit.json --current-source
```

Use the starting execution-copy rules file. The native refresh validates current
identities and exact citations, compiles current coverage separately, and keeps
the original repair groups and approval scope. Runtime verification uses the
current inventory and fresh code/full-report bindings; it does not rebind old
attempts. Do not copy current hashes into historical evidence. If application or
route IDs, service identity, method, or route patterns change, create a fresh
baseline and validate a new selection instead. Source line changes alone do not
change the selected repair identity. Current-source refresh records approved
repairs and does not authorize unselected work.

Use the existing instrumentation and repair loop. Implement a grouped finding's
shared repair once and account for every member rule, target and case. Preserve
the group's stable finding ID in audit, instrumentation and verification.
The native verifier still runs every individual rule × target × case; grouping
findings never replaces endpoint-level coverage. A group passes only when every
required member check has current passing proof. Source-covered instrumentation
may still need runtime verification, without becoming another instrumentation
gap solely for that reason. Record organization changes
and remaining gaps in the existing instrumentation report. Use
`obstudio rules review --project APP --rules FILE --agent AGENT` for independent
written-rule review when available and requested by the workflow. This is a
source review, not runtime verification. Missing owner approval stays
`not_assessed`; a code comment or the agent's own claim is not approval.
When using native `rules verify`, set `reviewAgent` in its verifier configuration
to the selected coding agent so the final report includes current runtime checks
and independent written-rule review. Resolve review concerns and rerun against
the final code. A successful runtime check alone leaves written rules unfinished.

## Verification and freshness

Verification stays read-only for application code unless the user separately
authorizes test changes. Use the same rules in the native organization verifier
and keep its rule/code bindings alongside the ordinary verification report.
Supply reviewed test inputs and runtime configuration; the current native
runtime supports Go/chi. Missing inputs or unsupported runtime features leave
the affected checks blocked. Successful syntax validation, an old report, or
passing unrelated skill checks cannot supply emitted-telemetry proof.

Keep using the starting execution copy until the run finishes. Do not call
`observer_organization_rules` or `rules resolve` at completion. Saving another
local file or updating the remote file during execution applies to the next
run. Record the starting rules hash and source commit in the reports. Check
that the execution copy's bytes still match that hash, and refresh application
code identity after edits. A new independently requested run or resumed job
resolves rules once again. An old report cannot satisfy new rules when its
recorded rules hash differs. Configuration, runtime inputs, code, and collected
evidence still need their usual consistency checks.


Render the normal instrumentation/verification HTML before the final native
organization enrichment or review, and repeat enrichment after a later render.
Report ordinary skill results, typed organization checks, and written-rule
reviews separately. When a canonical audit and selection are in use, finish the ordinary report
overlays and run `validate-flow` with selection, instrumentation, and verification
inputs. Native organization sections extend those reports; their status alone
cannot finish the canonical flow.
Every applicable required check needs current evidence;
unresolved policy loading, conflicts, missing inputs, and failed checks remain
visible when the ordinary workflow succeeds.
