# Canonical Logger Roadmap

`canonical-logger` (`clog`) provides one wide event per unit of work. The standard-library core handles field accumulation, outcomes, and emission. [Userland adapters](docs/adapters/README.md) connect it to transports, tracing providers, and log sinks. Checked items shipped by v0.9.0.

## 1. Core architecture

- [x] **Standard-library core.** Runtime code uses the Go standard library. Framework middleware and SDK-backed integrations live in userland recipes. [ADR-0001](docs/adr/0001-zero-dependency-core-and-userland-adapters.md)
- [x] **Pluggable context resolution.** `RegisterContextResolver` lets framework adapters retrieve the current `FieldBag` from wrapped contexts.
- [x] **Root module imports.** The legacy `pkg/xlog` and `pkg/clog` shims were removed in favor of `github.com/Shannor/canonical-logger`.
- [x] **Return-value outcomes.** `Run`, `RunValue`, `HTTPHandler`, `RunFunc`, and `Go` derive success and failure from the returned error. Standalone `Run` and `HTTPHandler` open and flush their own bag. [ADR-0002](docs/adr/0002-return-value-result-flow.md)
- [x] **Scoped group enrichment.** `Group` and `GroupScope` write fields and attributes to caller-defined paths up to three levels deep. [Grouping guide](README.md#adding-fields--strongly-typed-slogattr)

## 2. Transport and worker adapters

- [x] **HTTP and RPC recipes.** The adapter guide covers `net/http`, Gin, strict `oapi-codegen` servers, and gRPC unary interceptors. [Adapter recipes](docs/adapters/README.md#3-adapter--middleware-recipes)
- [ ] **Message consumer boundary.** Explore a `Consume` helper that accepts message metadata and a trace carrier, wraps one delivery in a canonical event, and records the returned error. The same pattern should work with Kafka, RabbitMQ, SQS, Pub/Sub, NATS, Redis Streams, and CloudEvents.
- [ ] **Message metadata conventions.** Define a group for `messageId`, `topic` or `queue`, `partition`, `offset`, `consumerGroup`, `correlationId`, `causationId`, and `schemaVersion`.
- [ ] **Worker recipes.** Add examples for River, Asynq, Temporal workflow and activity interceptors, and Watermill message middleware.
- [ ] **Additional HTTP router recipes.** Cover Echo and Fiber.

## 3. Trace propagation and correlation

- [x] **HTTP trace extraction recipes.** Examples extract IDs from an active OpenTelemetry span, W3C `traceparent`, or Sentry headers. [Tracing recipes](docs/adapters/tracing.md)
- [ ] **Reusable W3C propagation.** Carry both `traceparent` and `tracestate` across supported transports and use W3C as the default header format in the shared propagation helper.
- [ ] **Transport-neutral carrier.** Define a `Get`/`Set` interface and adapters for `http.Header`, gRPC `metadata.MD`, Kafka record headers, CloudEvents attributes, and AMQP headers.
- [ ] **Reusable OpenTelemetry adapter.** Package active span extraction for HTTP, RPC, and workers as an optional integration.
- [ ] **Configurable trace extraction chain.** Explore precedence across the active OpenTelemetry span, W3C, Sentry, AWS X-Ray, Google Cloud Trace, B3, and custom request or correlation headers. Include a generated trace ID fallback.
- [ ] **Configurable response trace header.** Let HTTP adapters choose the response header name or disable the response header.
- [ ] **Outbound trace injection.** Provide a helper that propagates the current trace into a downstream carrier.

## 4. Field schema and latency

- [ ] **Shared group aliases and schema settings.** Let applications and their adapters agree on group names such as `actor` or `identity` and `request` or `payload` through a common configuration.
- [ ] **Tenant context helpers.** Explore `WithTenant` and `WithTenantFields` for `tenantId`, `organizationId`, and `workspaceId`, with root or grouped output.
- [ ] **Schema presets.** Provide attribute mapping for the current camelCase conventions, OpenTelemetry, Elastic Common Schema, and legacy EventX consumers.
- [ ] **Numeric latency.** Keep the duration string as the default and offer integer or fractional milliseconds and fractional seconds for aggregation and percentiles.
- [ ] **Configurable HTTP fields.** Let adapters choose root attribute names and optional metadata such as host, scheme, bytes written, protocol, and referrer.

## 5. Outcome and error formatting

- [x] **Pluggable error formatting.** `SetErrorFormatter` customizes the reserved `error` group. The default includes the error message and wrapped cause, plus error-provided code, category, and fields when present.
- [ ] **Structured outcome format.** Offer a stable event name with an `outcome` field, or an OpenTelemetry status mapping, alongside the current `-success` and `-failure` message format.
- [ ] **Additional error formatters.** Explore optional stack traces and reusable HTTP and gRPC status metadata.

## 6. Severity and warnings

- [x] **Consistent HTTP status defaults.** The Gin and `net/http` recipes select `WARN` for `4xx` and `ERROR` for `5xx`, with failure conditions taking precedence. [Gin](docs/adapters/gin.md) · [net/http](docs/adapters/nethttp.md)
- [x] **Structured warnings in v0.9.0.** `clog.WithWarning` and `GroupScope.Warning` append a stable code and optional `clog.Fields` to the root or group `warnings` list. These APIs supersede the earlier configurable warning-key proposal. `HasWarning()` recognizes structured warnings and legacy `warning` and `warnings` fields and groups.
  - A successful operation with a warning keeps its `-success` suffix and emits at `WARN`. A failed operation emits at `ERROR` and retains its warnings.
  - `Go` and `LoopEmit` carry inherited warnings in `parent` for correlation. Each child selects severity from its own work. `RunFunc` gets a fresh bag on each invocation.
  - `LoopRollup` counts warned iterations, caps successful warning snapshots with `MaxWarnings`, and retains warnings in the sampled `failures` entries for failed iterations.
  - `NewJSONHandler` and `NewPrettyJSONHandler` apply `ReplaceAttr` to individual warning details using their owning group path, including copies in child events and rollup samples. [Warning examples](docs/README.md#warnings-in-a-wide-event)
- [ ] **Reusable severity policy.** Share severity evaluation across adapters and standalone boundaries. Let applications define the level for expected client responses, cancellations or disconnects, and outcomes from tasks and message consumers.

## 7. Redaction and field safety

- [x] **Caller-configured route masking.** The Gin recipe accepts sensitive route parameter names and logs the route template when one is present. [Gin recipe](docs/adapters/gin.md)
- [ ] **Reusable route masking defaults.** Offer a standard set of sensitive parameter names for adapter recipes.
- [ ] **Query and header sanitization.** Provide adapter helpers for cases that log query strings or selected headers. Strip or mask sensitive query parameters and headers such as `Authorization`, `Cookie`, and `X-Api-Key`.
- [ ] **FieldBag redaction policy.** Explore group and key-based masking plus a pluggable sanitizer for application-specific rules.

## 8. Log sinks and local output

- [x] **Google Cloud Logging.** The core exposes `GCPReplaceAttr` for structured stdout. The optional Cloud Logging SDK `io.Writer` is a userland recipe. [Cloud Logging recipe](docs/adapters/gcp-writer.md)
- [x] **Local development handlers.** `NewConsoleHandler`, `NewTreeHandler`, and `NewPrettyJSONHandler` provide compact, tree, and indented JSON formats.
- [ ] **AWS integration.** Add a CloudWatch JSON mapping helper and AWS X-Ray header extraction.
- [ ] **Datadog integration.** Add trace correlation and unified service tagging with `dd.service`, `dd.env`, and `dd.version`.
- [ ] **OTLP integration.** Explore an optional `slog.Handler` for exporting canonical events to an OpenTelemetry Collector over OTLP.
- [ ] **Loki integration.** Provide a mapping from canonical events to stream labels and structured fields.

## 9. Extensibility, testing, and performance

- [x] **Contextual sampling.** `NewSamplingHandlerWithEvaluator` lets a policy inspect the context and `FieldBag`. Uniform rate-based sampling is also available.
- [x] **Batch and per-item logging.** `LoopRollup` attaches aggregate counts and bounded snapshots to the enclosing event. `LoopEmit` emits independent, correlated item events and writes aggregate counts to the parent.
- [ ] **Emission hooks.** Explore a hook for enriching the event at the boundary with build information, Kubernetes or cloud metadata, or runtime metrics.
- [ ] **Internal test recorder.** Capture canonical events through a context logger for the library's tests. Use it to assert event count, outcome, grouped fields, warning details, and redaction. Revisit a public `clogtest` package if consumers need to assert emitted log behavior in their own tests.
- [ ] **FieldBag and map pooling.** Benchmark `sync.Pool` for high-throughput workloads and evaluate the allocation savings.

## 10. Documentation and migration

- [x] **Architecture guide and adapter decision.** The [architecture guide](docs/architecture.md) and [ADR-0001](docs/adr/0001-zero-dependency-core-and-userland-adapters.md) document the core and userland adapter boundaries.
- [x] **Protocol-agnostic agent guidance.** `AGENTS.md` covers HTTP, RPC, background work, and caller-defined group paths.
- [ ] **Expand agent examples.** Add message-consumer, tenant context, and W3C trace propagation examples as their conventions settle.
- [ ] **Generalize legacy examples.** Replace EventX-specific domain references with examples that apply across services.
- [ ] **Legacy migration guide.** Document how to move applications from `xlog` to `clog`.
