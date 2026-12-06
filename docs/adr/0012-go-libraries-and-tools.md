---
status: accepted
---

# Go libraries, tools and container images

Picked by Claude on 2026-12-05, on Denton's delegation of 2026-12-04.

Amended by ADR 0018: the goose library v3.27.0 is imported to run migrations at start; the CLI stays v3.30.2.

Shop3 is Go everywhere: one module on Go 1.25.4, the same version as Drizzle and Pour and Allowance. The first build task needs a library set, the tools that generate code and run migrations, and the container images. Each entry below was checked against its current documentation on 2026-12-05 (pkg.go.dev for pgx, chi, otelhttp and oapi-codegen; the sqlc, goose, testcontainers, golangci-lint and OpenTelemetry docs sites): the version exists and the API used matches.

## Decision

The shop is written in Go, as one module on Go 1.25.4.

Libraries (in `go.mod` only once a task imports them):

| Library | Version | For |
| --- | --- | --- |
| `github.com/jackc/pgx/v5` | v5.13.0 | The Postgres driver and pool, with `sqlc` generating typed queries from SQL (no ORM). Imported now for the pool |
| `github.com/go-chi/chi/v5` | v5.5.0 | The HTTP router. Imported now |
| `go.opentelemetry.io/otel`, `.../otel/sdk`, `.../otel/trace`, `.../otlptrace/otlptracehttp` | v1.46.0 | Traces, with an OTLP HTTP exporter attached only when an endpoint variable is set. Imported now |
| `go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp` | v0.70.0 | HTTP middleware that continues an incoming `traceparent`. Imported now |
| `github.com/testcontainers/testcontainers-go` and `.../modules/postgres` | v0.44.0 | Integration tests start their own Postgres on a random port. Tests only. Imported now |
| `github.com/oapi-codegen/runtime` | v1.9.1 (see Consequences) | Runtime for generated handlers. Not imported yet: it arrives with the first generated code. Its go.mod requires Go 1.26.0, so the task that imports it must settle the version first |

Tools, installed by `make tools` into `./bin` (never globally):

| Tool | Version | For |
| --- | --- | --- |
| `sqlc` | v1.31.1 | Typed Go from SQL |
| `goose` | v3.30.2 | Migrations. A command-line tool only: it needs Go 1.26 to build, and importing it as a library would force the module off Go 1.25.4 |
| `oapi-codegen` | v2.9.0 | Server stubs from the OpenAPI file, so handlers match the published contract. A command-line tool only: it needs Go 1.26 to build |
| `golangci-lint` | 2.15.0 | Lint. The official release binary, checked against sha256 sums pinned in `scripts/install-golangci-lint.sh`. Linters on: `govet`, `staticcheck`, `errcheck`, `ineffassign`, `unused`, `gosec`, `bodyclose`, `sqlclosecheck`; formatters `gofmt` and `goimports` |

Container images, tags pinned and each pulled before use:

| Image | Tag | For |
| --- | --- | --- |
| `postgres` | `18.7-trixie` | The database, in Compose and in integration tests (the tag Drizzle and Pour uses) |
| `golang` | `1.25.4-bookworm` | Builds the shop binary with `CGO_ENABLED=0` |
| `alpine` | `3.22.2` | The runtime image: small, has `wget` for the Compose health check, runs as a non-root user |

CI installs the tools the same way as a developer (`make tools`, with `GOTOOLCHAIN=auto` so `go install` can fetch Go 1.26). GitHub Actions are pinned by commit SHA, the same SHAs Drizzle and Pour uses, and no third-party action is used.

## Considered Options

- **Another language for the shop.** Would add a second toolchain and lose the libraries, tools and review habits shared with Drizzle and Pour and Allowance. Rejected for Go.
- **An ORM (GORM or ent).** Hides the SQL that the idempotency and row-lock rules depend on. Rejected for `pgx` and `sqlc`.
- **`golang-migrate` or Atlas for migrations.** Another tool with no gain over `goose`, which the other two repos already use. Rejected.
- **The standard library `ServeMux`, or a heavier framework.** `ServeMux` has no middleware chaining or route groups; a framework adds weight the shop does not need. Rejected for Chi.
- **Hand-written handlers instead of generated ones.** The REST contract is published as an OpenAPI file, and generated stubs keep code and contract from drifting. Rejected.
- **A Compose-backed database for integration tests.** Shares state between tests and collides on fixed ports. Rejected for `testcontainers-go`, which gives each test its own container.

## Consequences

- `sqlc`, `goose` and `oapi-codegen` need Go 1.26 to build, so they stay command-line tools. Several library pins are held below their newest release for the same reason; do not bump them without checking that the module still builds on Go 1.25.4.
- `oapi-codegen/runtime` v1.9.1 requires Go 1.26.0 (v1.8.0 requires Go 1.24.0). Importing v1.9.1 would raise the module's `go` directive, so the task that adds generated code must choose between a runtime release that builds on Go 1.25.4 and moving the module to Go 1.26, and record it in its own ADR.
- A library enters `go.mod` in the task that first imports it, and each later dependency gets its own ADR.
- Tool versions live at the top of the Makefile; changing one is a one-line change that CI picks up through its cache key.
