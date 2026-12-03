# Node.js OpenTelemetry Guide

Language-specific instrumentation guidance for Node.js and TypeScript services.

For a logging path, first resolve the effective configuration and collection
owner using [the shared logging reference](../logging-readiness.md#source-and-applicability).
The environment-based setup recipes below apply only after that check; they
do not supersede an active supported declarative loader, an intentional SDK
opt-out, or an established operator-owned forwarding route.

For logging setup review, use the
[selected-branch checks](#review-the-selected-setup-branches).

---

## Auto-Instrumentation Library Map

Install auto-instrumentation packages matching the frameworks and clients
detected in the codebase. Only install what the project actually uses.

| Dependency in package.json | Auto-instrumentation Package | What It Covers |
|----------------------------|------------------------------|----------------|
| `express` | `@opentelemetry/instrumentation-express` | Express middleware/router/handler spans and route enrichment; HTTP instrumentation owns SERVER spans |
| `fastify` | `@opentelemetry/instrumentation-fastify` | HTTP server spans with route, method, status code |
| `koa` | `@opentelemetry/instrumentation-koa` | HTTP server spans with route, method, status code |
| `@nestjs/core` | `@opentelemetry/instrumentation-nestjs-core` | NestJS handler and interceptor spans |
| `http` / `https` (stdlib) | `@opentelemetry/instrumentation-http` | Inbound and outbound HTTP spans |
| `pg` | `@opentelemetry/instrumentation-pg` | SQL query spans with `db.statement` |
| `mysql2` | `@opentelemetry/instrumentation-mysql2` | SQL query spans |
| `mongodb` | `@opentelemetry/instrumentation-mongodb` | MongoDB command spans |
| `ioredis` | `@opentelemetry/instrumentation-ioredis` | Redis command spans |
| `redis` (matching client API) | `@opentelemetry/instrumentation-redis-4` | Redis command spans; check the bridge's supported client APIs |
| `@grpc/grpc-js` | `@opentelemetry/instrumentation-grpc` | gRPC client/server spans |
| `kafkajs` | `@opentelemetry/instrumentation-kafkajs` | Producer/consumer spans with topic |
| `graphql` | `@opentelemetry/instrumentation-graphql` | GraphQL resolve spans |
| `aws-sdk` / `@aws-sdk/*` | `@opentelemetry/instrumentation-aws-sdk` | AWS service call spans |
| `console.*` | `@opentelemetry/instrumentation-console` | Application LogRecords while preserving console output; check the resolved package's runtime engines and API peers |
| `pino` | `@opentelemetry/instrumentation-pino` | Log sending plus trace/span correlation |
| `winston` | `@opentelemetry/instrumentation-winston` + `@opentelemetry/winston-transport` | Log sending plus trace/span correlation |

**Registration order matters**: `@opentelemetry/instrumentation-http` must be
registered before framework-specific instrumentations (Express, Fastify, etc.)
because the framework instrumentations depend on HTTP spans being created first.

**Note**: `http.server.active_requests` is experimental in the Node.js OTel SDK
and may not be emitted by all versions. Do not treat its presence as a hard
requirement when assessing instrumentation coverage.

---

## Dependencies

Resolve the latest compatible published packages at task time, respecting the
project-selected Node runtime, package-manager constraints, and lockfile. Check
the resolved packages' `engines`, `peerDependencies`, SDK/API/bridge dependency
graph, and exporter protocol together before installation. Use `npm view` to
inspect current registry metadata, then inspect the installed documented APIs
and run a bounded compatibility probe. Do not use a floating latest tag as
compatibility proof or force an application/runtime upgrade to copy a snippet.
If neither root `engines.node` nor checked-in runtime configuration establishes
the supported range, inspect the installed dependencies' combined `engines`
constraints and keep any remaining uncertainty explicit. One dependency's range
is not a complete application support policy, and the developer shell's version
does not authorize narrowing it. A proposed set that raises the supported
minimum needs a `manual decision` with the exact change, rather than default
work, even when the narrowing is disclosed. Use package metadata and existing
tools; do not add a version parser or require a runtime upgrade.
Record exact resolved releases, metadata/source receipts, and probe results in
run evidence; keep skill guidance independent of a particular release.

Apply the exact candidate specs checked during preflight, or the already
resolved lockfile. Do not resolve a mutable registry tag again at installation.
Replace each release placeholder below with its task-time resolved value before
running the command; respect existing manifest constraints and verify the
resulting installed graph/APIs. Preserve the resulting lockfile.

```bash
npm install '@opentelemetry/sdk-node@<resolved-node-sdk-release>' \
  '@opentelemetry/api@<resolved-api-release>' \
  '@opentelemetry/core@<resolved-core-release>' \
  '@opentelemetry/exporter-logs-otlp-proto@<resolved-log-exporter-release>' \
  '@opentelemetry/sdk-logs@<resolved-log-sdk-release>' \
  '@opentelemetry/instrumentation-http@<resolved-http-bridge-release>' \
  '@opentelemetry/resources@<resolved-resources-release>' \
  '@opentelemetry/semantic-conventions@<resolved-semconv-release>'
```

Add detected framework/client packages explicitly. For Express, also install:

```bash
npm install '@opentelemetry/instrumentation-express@<resolved-express-bridge-release>'
```

Do not rely on `@opentelemetry/auto-instrumentations-node` alone when the
project uses a known framework such as Express, Fastify, Koa, NestJS, or a
known client library. The manifest should name the matching instrumentation
packages directly.

Install only the detected logging bridge. For detected `console.*` calls,
resolve the latest published `@opentelemetry/instrumentation-console` release
compatible with the selected Node runtime and constrained OTel APIs. Inspect
its `engines`, `peerDependencies`, log-sending API, and duplicate-ownership
behavior before adding it:

```bash
npm install '@opentelemetry/instrumentation-console@<resolved-console-bridge-release>'
```

Install the exact resolved compatible bridge candidate, then preserve the
resolved lockfile and inspect the installed API. If no supported release fits,
do not force an application/toolchain upgrade; report `unsupported-stack` with the inspected
runtime/API prerequisite and leave the original console sink active.

For Pino install `@opentelemetry/instrumentation-pino`. For Winston install
both `@opentelemetry/instrumentation-winston` and
`@opentelemetry/winston-transport` because the instrumentation uses that
transport for log sending. Install each with its own preflight-resolved exact
release spec, preserving existing constraints; do not use an unversioned or
`@latest` command after checking another candidate.

---

## SDK Initialization

Create a separate file for OTel setup. This file must be loaded before any
application code runs.

The normal generated profile and launch command enable `OTEL_LOGS_EXPORTER=otlp`
and route application logs to the resolved local Studio receiver. Persist
`none` only for an explicit user opt-out, preserving its provenance. A
logs-only compatibility or configuration failure remains an incomplete log
path with its diagnostic and original sink; do not silently make `none` the
normal configuration to obtain a passing trace check.

Treat the local log path as optional. A logs-only endpoint, header, or protocol
conflict must not make trace/metric startup throw: preserve the application's
existing trace/metric exporter configuration and skip only the added local log
pipeline. In particular, do not reject a generic OTLP protocol solely because
it is incompatible with the local logs exporter; choose the trace/metric
exporters appropriate to the operator's protocol independently. Keep the
log-enabled `new NodeSDK(...)` inside the guarded branch below, including in
JavaScript translations; a single unguarded SDK constructor loses the
log-option-construction fallback. Do not change `OTEL_LOGS_EXPORTER`, the logs
endpoint, or the logs protocol while building the optional exporter, processor,
or bridge. A late constructor failure must leave the operator's original
environment untouched. The explicit local exporter URL needs no environment
mutation.

Classify `OTEL_LOGS_EXPORTER` with the selected SDK's public list reader, not
whole-string equality or case conversion. The example uses its empty-list
default, deduplication and whole-`none` behavior. Any `otlp` member, including
`otlp,otlp` or `otlp,console`, must pass the same local guard. Recheck the
installed SDK's supported exporter names before adapting its public factories.

**File**: `instrumentation.ts` (or `instrumentation.js`)

```typescript
import { NodeSDK } from '@opentelemetry/sdk-node';
import { diag } from '@opentelemetry/api';
import { getNumberFromEnv, getStringFromEnv, getStringListFromEnv } from '@opentelemetry/core';
import { OTLPLogExporter } from '@opentelemetry/exporter-logs-otlp-proto';
import {
  BatchLogRecordProcessor, ConsoleLogRecordExporter, SimpleLogRecordProcessor,
  type LogRecordProcessor,
} from '@opentelemetry/sdk-logs';
import { resourceFromAttributes } from '@opentelemetry/resources';
import { HttpInstrumentation } from '@opentelemetry/instrumentation-http';
import { ExpressInstrumentation } from '@opentelemetry/instrumentation-express';
import { ConsoleInstrumentation } from '@opentelemetry/instrumentation-console';
// ... add other detected framework/client instrumentations here

// Embed the exact local logs URL resolved during instrumentation preflight.
// Use this literal only when preflight approved the conventional fallback.
const PREFLIGHT_APPROVED_LOCAL_LOGS_ENDPOINT = 'http://127.0.0.1:4318/v1/logs';

function reportLocalLogSkip() {
  // Never include endpoint, headers, credentials, or exception details here.
  process.stderr.write(
    'OTel local log pipeline skipped; trace and metric startup continues.\n',
  );
}

// Match the selected NodeSDK's positive BLRP environment reader. The public
// processor constructor owns defaults and the batch-size/queue-size clamp.
function positiveSdkNumberFromEnv(name: string): number | undefined {
  const value = getNumberFromEnv(name);
  if (value !== undefined && value <= 0) {
    diag.warn(name + ' must be greater than zero; using the SDK default.');
    return undefined;
  }
  return value;
}

function defaultLocalLogConfiguration() {
  const exporters = Array.from(new Set(getStringListFromEnv('OTEL_LOGS_EXPORTER') ?? []));
  if (exporters.length === 0) exporters.push('otlp');
  if (exporters.includes('none') || !exporters.includes('otlp')) {
    // Preserve the native whole-none and non-OTLP paths and their bridge owner.
    return {
      logRecordProcessors: undefined,
      logInstrumentations: [],
      suppressAutoLogs: false,
      fallbackLogsExporter: undefined,
    };
  }
  const remainingExporters = exporters.filter(exporter => exporter !== 'otlp');
  const fallbackLogsExporter = remainingExporters.join(',') || 'none';

  try {
    const protocol = (
      getStringFromEnv('OTEL_EXPORTER_OTLP_LOGS_PROTOCOL') ??
      getStringFromEnv('OTEL_EXPORTER_OTLP_PROTOCOL')
    )?.trim() || 'http/protobuf';
    if (protocol !== 'http/protobuf') {
      throw new Error('unsupported local logs protocol');
    }

    const explicitLogsEndpoint = process.env.OTEL_EXPORTER_OTLP_LOGS_ENDPOINT?.trim();
    if (explicitLogsEndpoint &&
        explicitLogsEndpoint !== PREFLIGHT_APPROVED_LOCAL_LOGS_ENDPOINT) {
      throw new Error('logs endpoint differs from preflight-approved receiver');
    }

    // Reject generic credentials while preserving signal-specific local log
    // headers for official SDK parsing without an empty headers override.
    if (process.env.OTEL_EXPORTER_OTLP_HEADERS?.trim()) {
      throw new Error('OTLP headers conflict with local logs');
    }

    // Never derive this destination from OTEL_EXPORTER_OTLP_ENDPOINT at runtime.
    const logRecordProcessors: LogRecordProcessor[] = [];
    for (const exporter of exporters) {
      if (exporter === 'otlp') {
        logRecordProcessors.push(new BatchLogRecordProcessor({
          exporter: new OTLPLogExporter({ url: PREFLIGHT_APPROVED_LOCAL_LOGS_ENDPOINT }),
          maxQueueSize: positiveSdkNumberFromEnv('OTEL_BLRP_MAX_QUEUE_SIZE'),
          maxExportBatchSize: positiveSdkNumberFromEnv('OTEL_BLRP_MAX_EXPORT_BATCH_SIZE'),
          scheduledDelayMillis: positiveSdkNumberFromEnv('OTEL_BLRP_SCHEDULE_DELAY'),
          exportTimeoutMillis: positiveSdkNumberFromEnv('OTEL_BLRP_EXPORT_TIMEOUT'),
        }));
      } else if (exporter === 'console') {
        logRecordProcessors.push(new SimpleLogRecordProcessor({
          exporter: new ConsoleLogRecordExporter(),
        }));
      } else {
        diag.warn('Unsupported OTEL_LOGS_EXPORTER member; ignoring it.');
      }
    }
    const sdkConsoleExporterSelected = [
      exporters,
      getStringListFromEnv('OTEL_TRACES_EXPORTER') ?? [],
      getStringListFromEnv('OTEL_METRICS_EXPORTER') ?? [],
    ].some(selected => selected.includes('console') && !selected.includes('none'));
    if (sdkConsoleExporterSelected) {
      process.stderr.write(
        'OTel application console bridge omitted; an SDK console exporter is active.\n',
      );
    }
    return {
      logRecordProcessors,
      // Keep SDK console output outside the application console bridge.
      logInstrumentations: sdkConsoleExporterSelected ? [] : [new ConsoleInstrumentation()],
      suppressAutoLogs: false,
      fallbackLogsExporter,
    };
  } catch {
    reportLocalLogSkip();
    return {
      logRecordProcessors: undefined,
      logInstrumentations: [],
      suppressAutoLogs: true,
      fallbackLogsExporter,
    };
  }
}

// Capture this before any optional log construction. The helper must not
// mutate it, and a late constructor failure must restore this exact value.
const originalLogsExporter = process.env.OTEL_LOGS_EXPORTER;
const { logRecordProcessors, logInstrumentations, fallbackLogsExporter,
  suppressAutoLogs: skipLocalLogs } =
  defaultLocalLogConfiguration();

function baseSdkOptions() {
  return {
    resource: resourceFromAttributes({
      'service.name': process.env.OTEL_SERVICE_NAME || 'my-service',
    }),
    instrumentations: [
      new HttpInstrumentation(),
      new ExpressInstrumentation(),
      // ... add other detected instrumentations here
    ],
  };
}

const base = baseSdkOptions();
let sdk: NodeSDK;
let suppressAutoLogs = skipLocalLogs;
// Empty or absent processors mean no local log owner: omit the NodeSDK option.
// Passing logRecordProcessors: [] still changes ownership for explicit exporters.
// Keep the skip guard active for SDKs that read log settings in either phase.
if (suppressAutoLogs) process.env.OTEL_LOGS_EXPORTER = fallbackLogsExporter ?? 'none';
try {
  if (logRecordProcessors?.length) {
    try {
      sdk = new NodeSDK({
        ...base,
        logRecordProcessors,
        // Preflight must prove this bridge is supported and no other owns it.
        instrumentations: [...base.instrumentations, ...logInstrumentations],
      });
    } catch {
      // The optional log integration must not stop trace and metric startup.
      // Instrumentation constructors can already have patched native sinks.
      for (const instrumentation of logInstrumentations) instrumentation.disable();
      reportLocalLogSkip();
      suppressAutoLogs = true;
      process.env.OTEL_LOGS_EXPORTER = fallbackLogsExporter ?? 'none';
      sdk = new NodeSDK(base);
    }
  } else {
    sdk = new NodeSDK(base);
  }
  sdk.start();
} catch (error) {
  for (const instrumentation of logInstrumentations) instrumentation.disable();
  throw error;
} finally {
  if (suppressAutoLogs) {
    if (originalLogsExporter === undefined) delete process.env.OTEL_LOGS_EXPORTER;
    else process.env.OTEL_LOGS_EXPORTER = originalLogsExporter;
  }
}

let shutdownPromise: Promise<void> | undefined;

export function shutdownOnce(): Promise<void> {
  // Integrate this function into an existing graceful shutdown path after the
  // server/worker stops accepting work and emits its final application logs.
  shutdownPromise ??= sdk.shutdown();
  return shutdownPromise;
}

type StopAndDrain = () => void | Promise<void>;
let signalHandlersInstalled = false;

export function installGracefulSignalHandlers(
  stopAndDrain: StopAndDrain,
): void {
  if (signalHandlersInstalled) {
    throw new Error('graceful signal handlers are already installed');
  }
  signalHandlersInstalled = true;
  let signalShutdownStarted = false;
  const handleSignal = (forcedExitCode: number): void => {
    if (signalShutdownStarted) {
      return;
    }
    signalShutdownStarted = true;
    const forcedExit = setTimeout(() => process.exit(forcedExitCode), 10_000);
    void (async () => {
      let failed = false;
      try {
        // This must stop intake, drain in-flight work, and emit final logs.
        await stopAndDrain();
      } catch (error: unknown) {
        failed = true;
        console.error('Application drain failed', error);
      }
      try {
        await shutdownOnce();
      } catch (error: unknown) {
        failed = true;
        console.error('OpenTelemetry shutdown failed', error);
      }
      clearTimeout(forcedExit);
      process.exit(failed ? 1 : 0);
    })();
  };

  process.on('SIGTERM', () => handleSignal(143));
  process.on('SIGINT', () => handleSignal(130));
}
```

This complete example assumes the detected application logs use `console.*`,
preflight found no existing bridge, and
that the selected Node runtime satisfies the console instrumentation's
version range. The instrumentation emits one OTel LogRecord and still calls the
original console method, so console output remains. If `console.*` is the only
stack on an older Node runtime, do not change the toolchain or invent a bridge;
report `unsupported-stack` with the required Node version. Integrate
`shutdownOnce()` into the app's existing graceful shutdown sequence after it
stops accepting work and emits final application logs, then let that owner
terminate the process. Preserve that owner's stop budget and repeated-signal
policy; telemetry does not authorize a different exit policy.
`process.exitCode` alone cannot stop a hung drain or exporter when bounded
termination is required. Do not install another signal owner in that case.
When the application has no graceful owner,
use the complete `installGracefulSignalHandlers` implementation above with its
actual stop-and-drain primitive after creating the server or worker:

```typescript
import { installGracefulSignalHandlers } from './instrumentation';

const server = app.listen(port);
installGracefulSignalHandlers(
  () => new Promise<void>((resolve, reject) => {
    server.close((error?: Error) => error ? reject(error) : resolve());
  }),
);
```

Adapt the callback to drain every detected queue/worker as well as the HTTP
server. The handler always attempts telemetry shutdown after that callback
settles, even when draining reports an error. Its bounded timeout prevents a
stalled drain or exporter from leaving the process alive indefinitely; a
completed drain and resolved SDK shutdown exit `0`; a drain failure or rejected
SDK shutdown exits `1`. A timeout uses the conventional nonzero signal exit code.
An unchanged SDK may report an exporter failure or export timeout through its
diagnostics and still resolve shutdown; do not add a wrapper or global error
handler only to convert that into an exit code. A resolved shutdown or exit `0`
does not prove delivery. Repeated signals share
the pending shutdown without interrupting final logs, starting another drain or
resetting its budget. The shown ten-second budget is an example; use the
application's selected budget. If operator policy instead requires a forced
second-stop exit, implement and test that explicit policy in its lifecycle owner.
Do not replace the ordered drain and `shutdownOnce()` calls with a bare
`server.close` callback.

During instrumentation preflight, resolve the complete local `/v1/logs` URL and
replace `PREFLIGHT_APPROVED_LOCAL_LOGS_ENDPOINT` with that exact value,
including any non-default port, service name, or base path. Classify an explicit
signal-specific logs endpoint as local/collector-owned only if it equals that
approved value; report a source-proven non-local value as an operator-owned
boundary conflict. If a generic receiver supplied the local URL during
preflight, embed the resolved value above; do not derive it from
`OTEL_EXPORTER_OTLP_ENDPOINT` at application startup or add an Obstudio
endpoint lookup. The exporter always uses the embedded value, including when
an explicit signal-specific endpoint matches it.
If log-only configuration conflicts or construction of the log exporter,
processor, bridge, or NodeSDK log options fails before startup, the example
emits one value-free diagnostic and starts tracing and metrics without the
added log pipeline. Keep all three constructors inside the guarded log helper
and the optional NodeSDK integration inside its guarded branch. On a skipped
local path, temporarily remove only the `otlp` member before fallback
`NodeSDK` construction and keep that filtered value through `start()`; use
`none` only when no exporter members remain. The SDK constructs the remaining
operator exporters itself. Inspect the resolved `NodeSDK` source/API before
copying the pattern to establish whether omitted
log options otherwise create an automatic OTLP exporter. The temporary guard
is failure isolation, not a generated profile or a verified log path. Restore
the original value in `finally`, even if construction or startup throws. Preserve an explicit non-OTLP
operator exporter, and do not retry `start()` after partial global registration.
Never turn a log-only protocol conflict into a process-wide exception or move
the optional log-enabled `new NodeSDK(...)` outside its pre-start `try`/`catch`.
Do not set log exporter, endpoint, or protocol environment variables during
optional log construction: if a later constructor throws, those writes would
survive the skip path and could re-enable NodeSDK's default OTLP logs.
The original console/file sink stays active. Nonempty generic OTLP headers
conflict with this local path; move generic OTLP headers to trace/metric signal
variables and remove the generic setting only as an explicitly authorized
operator preflight change. Application startup must preserve those settings
and skip the added OTLP member while the conflict remains. Preserve operator-owned signal-specific local log
headers for official SDK parsing. For a different logs protocol, select the official exporter matching
that protocol during instrumentation preflight.

With any native `none` member, both the added processor and bridge are omitted.
For a list without `otlp`, such as `console`, leave provider, exporter, and
bridge ownership entirely to the proven operator-owned setup; this helper adds
none of them. In both cases, omit the `logRecordProcessors` property from
`new NodeSDK(...)` entirely; an empty array is not an equivalent opt-out.
Verify that setup already owns exactly one detected application
bridge. If ownership cannot be proven, report `Not configured`; an environment
value alone is not evidence of a working pipeline. Adding
`ConsoleInstrumentation` here would duplicate console output when NodeSDK owns
the console exporter.

For the shown native environment setup, the helper adds no console bridge when
an active logs, traces or metrics exporter selects `console`. It preserves the
operator's SDK exporters and native output. A value-free diagnostic names the
omitted application console bridge; processors and independent records emitted
through the OTel Logs API remain enabled. Recheck the selected SDK's list and
`none` behavior, and any programmatic exporter owner, before adapting this guard.
Reuse an existing application producer only after proving it does not recapture SDK console output,
including deferred Resource resolution and direct SDK emission where selected.
Some supported SDK/bridge pairs turn that output into extra LogRecords despite
a synchronous recursion guard. If no compatible producer is established, keep
the console-to-OTLP path `Not configured` or unsupported; processor construction
does not establish delivery. Do not remove the operator's console member to
hide the incompatibility. When no SDK console exporter is active, the normal OTLP path still needs
exactly one supported detected application bridge, reusing an existing owner
when present.

Both processor constructors above use an options object containing
`{ exporter }`. Check each resolved `@opentelemetry/sdk-logs` public constructor
before copying it; if the constrained API accepts the exporter directly,
use that processor's documented signature instead.
Verify batching, resource/context ownership, and protocol compatibility with
the resolved Node SDK and exporter. Do not change dependencies solely to copy
the example signature.

For Pino or Winston, replace `ConsoleInstrumentation` with exactly one detected
bridge:

```typescript
// Use only when the resolved Pino bridge supports log sending; preserve sinks.
new PinoInstrumentation({
  disableLogSending: false,
  disableLogCorrelation: false,
})

// Use only when the resolved Winston bridge supports log sending; preserve sinks.
new WinstonInstrumentation({
  disableLogSending: false,
  disableLogCorrelation: false,
})
```

Import the matching class from `@opentelemetry/instrumentation-pino` or
`@opentelemetry/instrumentation-winston`. Winston's instrumentation-managed
sending already installs the OTel transport. Do not also add
`OpenTelemetryTransportV3`; doing both exports each record twice. Similarly,
do not combine Pino instrumentation sending with
`pino-opentelemetry-transport`, which owns an independent provider. If the app
already uses one of those transports, keep it as the single owner and do not
add instrumentation log sending.

Leave trace exporters and metric readers to the selected `NodeSDK` environment
configuration unless an existing supported integration owns them. This preserves
exporter selection, signal/generic protocol precedence, and SDK timing parsing,
fallbacks and timeout clamping. The short-run profile below supplies timing
defaults only when absent; these are application launch policy, not SDK defaults.
When this native path owns metrics, set `OTEL_METRICS_EXPORTER=otlp` only if
absent before SDK construction. Some compatible releases create no metric
reader without that setting. Preserve explicit values, including `none` and
empty text, and verify the selected SDK actually registers the expected reader.

The explicit local-log processor is needed to isolate logs-only constructor
failures and bind the approved local URL. Verify its public options and the
selected SDK's BLRP reader before using the small adapter above. Use this mapping
only when native logger setup uses the public numeric getter plus positive-value
validation for all four BLRP fields, and the processor constructor itself does
not read the environment. The adapter preserves fractions and SDK fallback
behavior without importing internal helpers.
Unsupported exporter spellings remain unchanged for the native SDK to handle.
Protocol selection uses the public SDK string reader and its signal/generic
precedence, preserving case and trimming the selected protocol. The added local
branch accepts only `http/protobuf`; unsupported spellings skip that branch with
its diagnostic, even if the native SDK would warn and choose a fallback.

### Loading the SDK

**CommonJS** (`require`):
```
node --require ./instrumentation.js app.js
```

**ESM** (`import`):
```
node --import ./instrumentation.js app.js
```

If the project uses `ts-node` or `tsx`, load via:
```
node --require ./instrumentation.ts -r ts-node/register app.ts
```

Alternatively, import the instrumentation file as the first line of the
application entry point:
```typescript
import './instrumentation';
// ... rest of app
```

If the repo already uses `npm run start`, `npm run dev`, `tsx`, `ts-node`, or `nodemon`, add the preload there instead of creating a separate observability-only command path.

If the project already runs in Docker:
```dockerfile
ENV OTEL_EXPORTER_OTLP_ENDPOINT=http://otel-collector:4318
ENV OTEL_METRICS_EXPORTER=otlp
ENV OTEL_LOGS_EXPORTER=otlp
ENV OTEL_EXPORTER_OTLP_LOGS_ENDPOINT=http://otel-collector:4318/v1/logs
CMD ["node", "--require", "./instrumentation.js", "app.js"]
```

---

## Custom Spans

Use `tracer.startActiveSpan()` for operations that represent a diagnostic
boundary. Always end the span in a `finally` block.

```typescript
import { trace, SpanStatusCode } from '@opentelemetry/api';

const tracer = trace.getTracer('my-service/orders');

async function processOrder(orderId: string): Promise<Order> {
  return tracer.startActiveSpan('orders.process', async (span) => {
    span.setAttribute('order.id', orderId);
    try {
      const order = await db.getOrder(orderId);
      span.setAttribute('order.total', order.total);
      await chargePayment(order);
      return order;
    } catch (err) {
      span.recordException(err as Error);
      span.setStatus({ code: SpanStatusCode.ERROR, message: String(err) });
      throw err;
    } finally {
      span.end();
    }
  });
}
```

---

## Custom Metrics

Before adding a custom counter or histogram for an outcome that happens
inside a request `@opentelemetry/instrumentation-http` already covers,
check whether it belongs as an attribute on `http.server.request.duration`
instead. When implementing a change, also follow the loaded instrumentation
skill's Implementation Rules and Node.js Language-Specific Musts. The instrumentation
already sets `http.response.status_code` on that metric from the response
for every request with no extra code, but it does not set `error.type` from
a failing status: that attribute is reserved there for a lower-level
request/response transport error, not an ordinary 4xx/5xx completion.
Define a new instrument when the signal does not correlate 1:1 with a single
request (a queue-depth gauge or background job outcome), or cannot be
represented by `http.response.status_code` alone -- `@opentelemetry/instrumentation-http`
has no per-call metric-attribute hook for adding a finer-grained reason
dimension the way Go's `Labeler` can.

```typescript
import { metrics } from '@opentelemetry/api';

const meter = metrics.getMeter('my-service');

// Counter -- monotonically increasing count
const ordersProcessed = meter.createCounter('orders.processed.count', {
  description: 'Total orders processed',
  unit: '{orders}',
});

// Histogram -- duration or size distribution
const orderDuration = meter.createHistogram('orders.process.duration', {
  description: 'Order processing duration',
  unit: 's',
});

// Gauge -- point-in-time value via observable callback
meter.createObservableGauge('orders.queue.depth', {
  description: 'Current order queue depth',
  unit: '{orders}',
}).addCallback((result) => {
  result.observe(getQueueDepth());
});

// Usage in application code
ordersProcessed.add(1, { 'order.type': 'standard' });

const start = performance.now();
await processOrder(orderId);
orderDuration.record((performance.now() - start) / 1000, { 'order.type': 'standard' });
```

---

## Error Handling

APM backends identify errors by `otel.status_code = ERROR`. Always set error status:

```typescript
import { SpanStatusCode } from '@opentelemetry/api';

span.setStatus({ code: SpanStatusCode.ERROR, message: 'Payment failed' });
span.recordException(error);
```

Express/Fastify auto-instrumentation automatically sets ERROR on 5xx responses.

---

## OTLP Export Configuration

Use environment variables for operator-owned configuration. Resolve the local
receiver before launch and write its actual endpoints into the standard OTel
variables. Endpoint literals below are conventional no-discovery fallbacks,
not fixed-port equality checks.

| Variable | Default | Purpose |
|----------|---------|---------|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | resolved local receiver; fallback `http://127.0.0.1:4318` | OTLP HTTP endpoint; preserve a configured non-default port |
| `OTEL_EXPORTER_OTLP_HEADERS` | unset | Nonempty generic headers skip the added local OTLP member, even when logs headers are set; retain the original setting for traces and metrics |
| `OTEL_LOGS_EXPORTER` | `otlp` only when the logs endpoint is absent or preflight-classified local | Any native `none` member disables logs; every OTLP member is guarded, and other members remain operator-owned |
| `OTEL_EXPORTER_OTLP_LOGS_ENDPOINT` | resolved local receiver; fallback `http://127.0.0.1:4318/v1/logs` | Signal-specific local application-log destination |
| `OTEL_EXPORTER_OTLP_LOGS_PROTOCOL` | `http/protobuf` for the shown local baseline | Select a matching official exporter for another explicit protocol |
| `OTEL_EXPORTER_OTLP_LOGS_HEADERS` | unset | Preserve supplied signal-specific local log headers for official SDK parsing; they do not waive the generic-header conflict |
| `OTEL_SERVICE_NAME` | unset | Optional service-name override; preserve identity supplied through resource attributes or the active resource configuration |
| `OTEL_METRICS_EXPORTER` | `otlp` only when absent in the native-reader launch profile | Explicit values remain operator-owned |
| `OTEL_METRIC_EXPORT_INTERVAL` | `60000` | Metric export interval (ms) |
| `OTEL_METRIC_EXPORT_TIMEOUT` | `30000` | Metric export timeout (ms) |
| `OTEL_BSP_SCHEDULE_DELAY` | `5000` | Span batch export delay (ms) |

For local development with Splunk Observability Studio, replace the conventional
fallback port below with the resolved receiver port when it differs:

    export OTEL_EXPORTER_OTLP_ENDPOINT="${OTEL_EXPORTER_OTLP_ENDPOINT-http://127.0.0.1:4318}"
    export OTEL_METRICS_EXPORTER="${OTEL_METRICS_EXPORTER-otlp}"
    export OTEL_LOGS_EXPORTER="${OTEL_LOGS_EXPORTER-otlp}"
    export OTEL_EXPORTER_OTLP_LOGS_ENDPOINT="${OTEL_EXPORTER_OTLP_LOGS_ENDPOINT-http://127.0.0.1:4318/v1/logs}"
    export OTEL_METRIC_EXPORT_INTERVAL="${OTEL_METRIC_EXPORT_INTERVAL-1000}"
    export OTEL_METRIC_EXPORT_TIMEOUT="${OTEL_METRIC_EXPORT_TIMEOUT-500}"
    export OTEL_BSP_SCHEDULE_DELAY="${OTEL_BSP_SCHEDULE_DELAY-100}"

Export these absent-only defaults before the normal application entrypoint;
preserve present values, including empty, fractional and invalid text, for the
SDK's actual reader. The absent-only short-run defaults let native metric
configuration export HTTP metrics promptly, including
`http.server.request.duration` from `@opentelemetry/instrumentation-http` when
stable HTTP semantic conventions are enabled. Explicit settings retain their
SDK-defined behavior.

### Local Splunk Observability Studio application logs and cloud boundary

Local OTLP application logs are the default for a detected supported Node.js
logging stack only when the SDK's exporter list selects OTLP and the logs endpoint is
absent or preflight-classified as the local Splunk Observability Studio receiver. A native `none` member omits the added
processor and bridge while the original console/file destination continues;
another non-OTLP exporter remains operator-owned and its endpoint is not
interpreted. When traces or metrics use direct-cloud signal endpoints, keep
the logs endpoint on local Splunk Observability Studio. Never copy a Splunk ingest URL, realm,
access token, generic cloud header, cloud exporter, or forwarding flag into log
configuration. Classify an explicit signal-specific endpoint during
instrumentation preflight; if approved, preserve it as operator configuration
and let it win at runtime. Report a source-proven non-local value as the
cloud-boundary conflict before applying this pattern. Reject nonempty generic
OTLP headers on the added local branch. Move cloud credentials to trace/metric
signal variables and remove the generic setting only through explicitly
authorized operator preflight, never application-startup migration; preserve operator-owned
signal-specific local log headers for official SDK parsing. Splunk Observability Studio cloud
forwarding remains traces and metrics only.

Verify one sanitized record at each required severity both outside and inside
an active span. Assert body/category, severity, shared `service.name`,
trace/span IDs when active, presence in the original console/file sink, one
received record on a healthy path in Splunk Observability Studio, and zero OTLP records under `OTEL_LOGS_EXPORTER=none`.
That record-count assertion is required for Console, Pino, and Winston because
their transport/instrumentation combinations can otherwise duplicate logs.
In fault/retry scenarios distinguish transport copies from SDK emission and
bridge ownership; an unavailable receiver can receive zero records.

---

## Framework Notes

### Express
Auto-instrumented via `@opentelemetry/instrumentation-express` (included in auto-instrumentations-node). All middleware and route handlers produce spans.

### Fastify
Auto-instrumented via `@opentelemetry/instrumentation-fastify`. Hooks and handlers produce spans automatically.

### Database Clients
Auto-instrumented: `pg`, `mysql2`, `mongodb`, `redis`, `ioredis` -- all included in the auto-instrumentations package.

---

## Logging Readiness Checks

Apply the [common logging rules](../logging-readiness.md) to the detected Node.js
logger, bridge, SDK and startup path. Preserve the existing provider, resource,
transports and collection owner. Setup recipes elsewhere in this guide are
conditional examples, not requirements to use their framework or constructor.

### Review the selected setup branches

Before finalizing a Node plan or implementation, identify the actual owner
configuring each selected signal: native SDK settings or an existing manual/file
integration. For each selected branch, state its activation defaults, operator
values to preserve, and resulting reader/provider/bridge wiring. Bind its
expected behavior and any applicable diagnostic to a concrete positive check
and the matching opt-out or inactive check. Proof through another owner does not
close this branch. Omitting an application console bridge does not disable processors or
independent OTel Logs API records.

A plan-only task defers execution, not these required controls: give the future
assertions and proof boundary without claiming they ran. Preserve SDK-owned
defaults and the selected scope; do not add parsers or certify unrelated SDK
behavior.

### Native metrics and SDK console exporters

When the selected native `NodeSDK` path owns metrics, default
`OTEL_METRICS_EXPORTER=otlp` only when absent. Preserve explicit `none`, empty
and other operator values, and check that the selected SDK actually registers
the expected reader. A separate manual reader's successful receipt does not
prove native reader activation. For an existing manual integration, check its
supported public options and owner without adding a native-selector requirement.

When the guarded local OTLP setup would add an application console bridge,
omit that added bridge if an active SDK console exporter is selected on logs,
traces or metrics under the chosen SDK's selection rules. This branch emits a
value-free stderr diagnostic naming the omitted application console bridge;
processors and independent public OTel Logs API records remain enabled.
Preserve SDK console output and operator exporters. Distinguish this from a
whole-pipeline skip, and retain `Not configured` or unsupported for the
application-console-to-OTLP route unless a compatible producer is proven.
Check the warning on that active branch and its absence for intentional
opt-outs or SDK-inactive console selections. Check the normal application
bridge path separately.

Audit plans the applicable source-backed assertions and proof boundary;
instrumentation and verification execute the checks on the selected path
within their existing authority.

### Context and asynchronous work

Inspect propagation through the application's actual promises, callbacks,
event listeners and logging queues. Registration during a request does not by
itself prove later callback context. Reuse verified propagation; use a supported
binding mechanism only where the detected path needs it. Derive expected log
context from the active SDK/bridge context and verify its ancestry to the right
request instead of requiring a particular framework span kind.

Exercise the owned handoff with real SDK spans and exact worker/callback log
joins. For selected restoration checks, let an error escape the context boundary
and inspect state after the caller handles it. Check each reused callback's
actual log context rather than only call count. Where cancellation exists or is
selected as a focused capability test, cancel real scheduled work and inspect
both suppressed output and the next callback's own context. Do not add business
cancellation merely to test logging.

### Record mapping and privacy

Verify the installed bridge's actual severity text/casing, structured-value
conversion and timestamp representation. JavaScript number precision must not
silently corrupt high-resolution time or identifiers; preserve the supported
source representation and test the actual export path.

Trace framework/native diagnostics through their producer and final renderer.
Choose a supported hook at the policy-required boundary, preserving permitted
category, effective level, native output and application responses. Account for
subsequent renderers and already-committed responses. Replay exposed inputs under
the normal enabled bootstrap; a different launch profile or an OTLP-only sanitizer
does not prove an earlier native capture boundary.

### Configuration, faults and lifecycle

Resolve the installed SDK's public constructors, option shapes, units, effective
defaults and forwarding into the active provider. Verify concrete repair proposals
against that path rather than assuming a signature from another release. Preserve
operator settings and verify resource/configuration through actual startup,
including values reintroduced by loaded profiles.

Follow final options composition into the active provider. A branch selecting
explicit processors does not prove that later object spreads or shared builders
skip environment-derived limits. Separate focused configuration/structured-value
checks from normal-launch application proof when they exercise different paths.

For an exporter fault, keep the application's real SDK/bootstrap and native call
sites while proving progress and continued operation of other configured signals.
Use an owned destination or supported isolated application-test seam; never stop
a shared receiver or weaken production destination checks to enable a test.
Retain the actual boundary and unresolved capability when no safe seam exists.

Verify the existing repeated-stop policy while drain is active, with observable
event ordering where required. Keep final-record receipt, stop handling and
shutdown evidence on the same configured path. Route SDK diagnostics independently
so they cannot recursively enter the application's log bridge. Apply the common
per-batch acknowledgement, deadline and evidence rules without inferring them
from a passing suite or configuration alone.

---

## Gotchas

- **ESM vs CJS**: Node.js ESM requires `--import` instead of `--require`.
  If the project has `"type": "module"` in `package.json`, use `--import`.
- **Registration order**: HTTP instrumentation must be registered before
  framework instrumentations. The `NodeSDK` `instrumentations` array is
  order-sensitive.
- **Singleton SDK**: Never call `new NodeSDK()` more than once. If existing
  OTel setup exists, extend its instrumentation array.
- **Graceful shutdown**: Call the idempotent SDK shutdown from the app's
  existing termination sequence after intake stops, then terminate. Only when
  no owner exists, install bounded `SIGTERM`/`SIGINT` handlers that flush and
  explicitly exit; awaiting `sdk.shutdown()` without exiting can leave a
  server process alive after its default signal behavior was intercepted.
- **One logging bridge**: choose Console, Pino, or Winston based on the actual
  logging calls. Do not add multiple bridges to the same record path, and do
  not pair instrumentation-managed sending with a second OTel transport.
- **Metric reader ownership**: Prefer the native `NodeSDK` environment path.
  If an existing integration needs an explicit reader, use the public option
  documented by that installed release (`metricReaders` or legacy `metricReader`)
  and verify its constructor separately. A direct
  `PeriodicExportingMetricReader` constructor may not read environment variables;
  its defaults and timeout checks differ from the SDK environment wrapper.
- **Avoid `@opentelemetry/auto-instrumentations-node`**: This meta-package
  installs every instrumentation. Only install what the project uses to
  minimize dependency surface.
- **TypeScript types**: If using TypeScript, `@opentelemetry/api` provides
  full type definitions. No separate `@types` packages needed.
