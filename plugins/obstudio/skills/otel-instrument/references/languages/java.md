# Java OpenTelemetry Guide

The canonical guide is now shared by audit, instrumentation and verification.
Read [the java guide](../../../references/languages/java.md); for a logging-only
task, start at its **Logging Readiness Checks** section and follow its ownership
references. Preserve the calling skill's scope and read-only boundaries.

## Asynchronous HTTP Context

When enriching an agent-owned HTTP server span, identify the context available
where the framework dispatches the request. Body decoding, streaming, event-loop
callbacks, and reactive subscriptions can run after the agent's original scope
closes. Application code that creates a fallback when `Span.current()` is invalid
can add a second span beside the agent's server span. Inspect received span IDs, kinds, parents, scopes, and
resources before choosing a repair; different SDK versions are a diagnostic
lead, not proof that one provider should be removed.

Carry the existing context through the affected framework callback using its
supported hooks. Keep stored context isolated to the request or stream, restore
the previous scope after each callback, and clear state on completion or failure.
Preserve independent providers and business behavior. Creating another request
span, copying only resource attributes, or changing the receiver's stored data
does not enrich the existing server span.

Test representative bodyless and streamed/body-bearing requests through the real
agent startup. Check success and error paths, repeated or concurrent requests,
and distinct upstream parents where the application supports them. Assert the
required values on the exact server span with no duplicate fallback, wrong
parent, or context leaked from another request. A mocked active span or a
passing shared helper is not proof for a different dispatch path. Keep a failed
selected requirement in the repair loop even when the cause overlaps another
audit finding. Temporary fixture bindings prove only that fixture; record the
remaining ordinary-startup limitation separately.
