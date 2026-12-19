# Architecture Documentation & Decision Records (`docs/`)

This directory contains architectural documentation, adapter authoring guides, and **Architecture Decision Records (ADRs)** for `canonical-logger` (`clog`).

---

## Guides

- **[Architecture Guide (`docs/architecture.md`)](./architecture.md)**: The **Canonical Log Line / Wide Event per Unit of Work** lifecycle, module topology, zero-dependency philosophy, and Core Ports (`ContextResolver`, `ErrorFormatter`, `FieldBag` inspection).
- **[Building Custom Adapters, Middlewares & Writers (`docs/adapters/`)](./adapters/README.md)**: Dedicated recipe files for `net/http`, Gin, `oapi-codegen` strict servers, gRPC interceptors, distributed tracing (OpenTelemetry, W3C, Sentry), and cloud SDK `io.Writer` sinks (GCP Cloud Logging).

### Warnings in a wide event

Use `clog.WithWarning` for a condition owned by the whole unit of work and `.Warning` on the group that handled a local problem. Pass a stable code and optional `clog.Fields`.

```go
err := clog.Run(ctx, "start-sessions", func(ctx context.Context) error {
    log := clog.Group(ctx, "fireteamService.startSessions")
    failedCount, err := startSessions(ctx)
    if err != nil {
        return err
    }
    if failedCount > 0 {
        log.Warning("startingCompetitiveRankUnavailable", clog.Fields{
            "failedCount": failedCount,
        })
    }
    if err := addOptionalResponseMetadata(ctx); err != nil {
        clog.WithWarning(ctx, "responseMetadataUnavailable", nil)
    }
    return nil
})
```

When both warnings are recorded, the single JSON event includes these fields:

```json
{
  "level": "WARN",
  "message": "start-sessions-success",
  "warnings": [{"code": "responseMetadataUnavailable"}],
  "fireteamService": {
    "startSessions": {
      "warnings": [{"code": "startingCompetitiveRankUnavailable", "failedCount": 3}]
    }
  }
}
```

Each call appends to the scope’s `warnings` array. Reserve that key in scopes using these helpers. If a later error reaches the boundary, the event is logged at `ERROR` with the `-failure` suffix, and any collected warnings stay on the event. Custom adapters can use [`bag.HasWarning()`](./adapters/README.md#2-the-4-step-middleware-lifecycle) when deciding the final severity.

`clog.NewJSONHandler` and `clog.NewPrettyJSONHandler` apply `ReplaceAttr` to warning details using the owning group path. The same redaction rule can cover a field whether it appears directly in the group or inside its warning list.

Record warnings on the callback's context for `Go`, `RunFunc`, `LoopEmit`, and `LoopRollup`. `Go` and `LoopEmit` emit separate events, so copied parent warnings appear under `parent` for correlation and each child sets its own severity. The copied warnings use their original group path for redaction. `RunFunc` starts a fresh event on every invocation.

`LoopRollup` includes warned iterations in the parent event. It counts each warned iteration once, retains up to `MaxWarnings` successful warning snapshots, and keeps warnings from failed iterations in their `failures` snapshots. A returned batch error gives the parent event `ERROR` precedence.

---

## Architecture Decision Records

| ID                                                                   | Title                                                                                  | Status   | Date       |
|:---------------------------------------------------------------------|:---------------------------------------------------------------------------------------|:---------|:-----------|
| [ADR-0001](./adr/0001-zero-dependency-core-and-userland-adapters.md) | Zero-Dependency Standard Library Core & Userland Adapter Recipes                       | Accepted | 2026-10-17 |
| [ADR-0002](./adr/0002-return-value-result-flow.md)                   | Return-Value Result Flow & Unit-of-Work Semantics (Remove `SetResult` / `DeferResult`) | Accepted | 2026-10-17 |

---

## Related Documentation

- **[Root `README.md`](../README.md)**: Getting started, layer conventions, and API usage guide.
- **[`AGENTS.md`](../AGENTS.md)**: Rules and conventions for AI agents and engineers writing canonical logging code.
- **[`TODO.md`](../TODO.md)**: Project roadmap and upcoming architectural milestones.
