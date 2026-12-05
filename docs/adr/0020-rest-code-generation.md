---
status: accepted
---

# REST code from openapi.yaml, with oapi-codegen runtime v1.8.0

Picked by Claude on 2026-12-05 during the sprint run Denton delegated. This amends ADR 0012, which pinned `github.com/oapi-codegen/runtime` at v1.9.1.

The checkout routes are the first REST routes whose contract the shop publishes. ADR 0012 chose `oapi-codegen`, so the contract file and the code cannot drift apart.

## Decision

`internal/api/openapi.yaml` is the contract. `make gen` runs `oapi-codegen` v2.9.0 with `internal/api/oapi-codegen.yaml` to write `internal/api/openapi.gen.go`: `models` and `chi-server` only. There is **no strict server**.

The runtime library is `github.com/oapi-codegen/runtime` **v1.8.0**, which declares Go 1.24 and builds on Go 1.25.4. v1.9.0 and v1.9.1 declare `go 1.26.0`, and importing either would raise this module off Go 1.25.4, the version the three repos share. There is no release between v1.8.0 and v1.9.0. The strict-server output of `oapi-codegen` v2.9.0 calls `runtime.JSONMarshalWrite`, which exists only from v1.9.0, so it does not build against v1.8.0; the `models` and `chi-server` output uses only `BindStyledParameterWithOptions` and `runtime/types` (checked 2026-12-05 by generating, then `GOTOOLCHAIN=local go build`). The runtime brings `apapsch/go-jsonmerge/v2` v2.0.0 as an indirect module.

Handlers are plain `net/http` methods on a type that implements the generated `ServerInterface`. The generated routes are mounted inside a chi group, and the group's middleware (body limit, bearer check, `API-Version` check) runs before the generated wrapper binds parameters, so an unauthenticated call is 401 whatever else is wrong with it. The wrapper's own binding errors go through an `ErrorHandlerFunc` that answers in ACP's error shape.

`github.com/google/uuid` v1.6.0 becomes a direct dependency: session IDs are UUIDv7 (`uuid.NewV7`, checked against the package documentation on 2026-12-05).

## Considered Options

- **Runtime v1.9.1 with the module moved to Go 1.26.** Raises the toolchain of this repo and its image, and the three repos would run two Go versions. Rejected.
- **Strict server.** Typed handlers, but needs runtime v1.9. Rejected with the runtime.
- **Hand-written handlers and no generator.** Rejected in ADR 0012: the contract would drift from the code.
- **Generating auth from the spec.** v2.9.0 emits no security marker for an operation, so auth cannot be driven from the generated code. A group middleware does it.

## Consequences

- Generated parameter and body types are used as the wire types. `make check-gen` fails when `openapi.yaml` and the generated file disagree.
- The generator does not enforce `minLength`, `maxLength`, `minimum`, `maximum` or `maxItems`. The handlers and `internal/checkout` check them.
- Moving to runtime v1.9 or a strict server later needs a Go 1.26 decision for all three repos.
