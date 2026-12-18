# Organization standards in CI

The merge gate checks source instrumentation against the approved rules.
Runtime verification appears separately. A local audit or verification still
uses its usual report, selection, and instrumentation handoff.

## Source audit

In `basic` mode, submit `.observe/otel-audit.json` with the application and
route inventory and organization rule assessments for the current code and
approved rules. Use exact source citations. Include every applicable target
and case. Mark unresolved discovery or missing evidence explicitly.

In `agent` mode, the agent uses Studio's read and search tools to assess the
current source on every run. The tools expose the candidate as `project` and
the approved policy as `rules`. Studio computes the inputs' hashes and writes
the fresh assessment. An unfinished assessment keeps the gate blocked.

A configured `skillCommand` receives an `obstudio.ci-skill/v2` request on
stdin. For source assessment, return one JSON response on stdout containing:

- `report`: Markdown describing the source assessment and its gaps.
- `inventory`: applications and routes with stable IDs, source locations,
  matching ownership, `complete`, `limitations`, and the request's `codeHash`.
- `sourceReview`: the request's `codeHash`, `sourceRulesHash` as `rulesHash`,
  and `items` giving rule, target, case, status, reason, and exact citations.
  Report written guidance with empty targets and cases. Cite the location and
  describe the required fix for partial or missing instrumentation.

## Runtime evidence

An application test job can start the application and upload its telemetry
capture for Studio to evaluate in either mode. Studio can also run a supported
Linux container application when agent mode has approved test inputs. Report
an unavailable or incomplete capture as unfinished. A passing source audit
establishes instrumentation coverage. A passing runtime check proves only
what the application emitted for the tested case.
