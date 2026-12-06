---
status: accepted
---

# Migrations run inside the shop at start

Picked by Claude on 2026-12-05 during the sprint run Denton delegated. This amends ADR 0012, which called goose a command-line tool only.

The catalog task adds the first table. Something has to create it before the shop serves a request, and integration tests need the same schema in their own databases.

## Decision

The shop applies its migrations itself at start. The SQL files in `db/migrations` are embedded in the binary (`go:embed`) and applied with the goose library, `github.com/pressly/goose/v3` v3.27.0, through `pgx/v5/stdlib` (`OpenDBFromPool` on the shop's pool). `migrations.Up` is the one entry point: `main` calls it after the pool is created, and `internal/dbtest.New` calls it for every integration test. On a migrated database it does nothing. It takes goose's session lock first, so overlapping starts migrate one at a time.

Why v3.27.0: it is the last goose release that builds on Go 1.25.4. v3.27.1 declares Go 1.25.7 and v3.28 and later need Go 1.26. It is also the pin Drizzle and Pour uses, so the repos match. The goose CLI in `./bin` stays v3.30.2 (ADR 0012) and is only for creating or inspecting migration files by hand. The API used (`NewProvider`, `DialectPostgres`, `Provider.Up`, `stdlib.OpenDBFromPool`) was checked against the package documentation on 2026-12-05.

The start order is: config, telemetry, pool, migrate, seed, listen. If Postgres is unreachable or a migration fails, the shop exits with an error.

## Considered Options

- **The goose CLI inside the image, run by an entrypoint script.** Needs a Go 1.26 build step to produce the CLI, and leaves the integration tests with a second way to migrate (CI's test jobs install no tools). Rejected.
- **A one-shot migrate container in Compose.** Another container and image, and tests would still need their own path. Rejected.
- **A hand-written runner.** Reimplements version tracking and transactions that goose already has. Rejected.
- **Moving the module to Go 1.26 to use the newest goose.** Raises the toolchain for all three repos for no gain here. Rejected.

## Consequences

- The library (v3.27.0) and the CLI (v3.30.2) differ in version but share the `goose_db_version` table, so a migration made with the CLI runs through the library.
- `Up` holds goose's Postgres session advisory lock (`goose/v3/lock`, part of the same module), so two starts against one database apply each migration once and the second waits, up to 30 seconds. goose takes the lock on one dedicated connection and runs the migrations on it, so `Up` needs one free pool connection.
- The shop now fails at start when Postgres is unreachable. Before, a down database showed only in `/readyz`.
- Do not bump the library without checking the Go version its `go.mod` declares.
- goose brings three indirect modules: `mfridman/interpolate`, `sethvargo/go-retry` and `go.uber.org/multierr`.
