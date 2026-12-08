---
status: accepted
---

# CI runs a fast job on pull requests into `dev`

Decided by Denton, 2026-12-07 (sprint 6 approval). Supersedes the trigger of ADR 0006 only: CI no longer runs just on release pull requests. The rest of ADR 0006 stands (local checks per task; `make smoke` by hand before a release). The same change is made in the other two repositories.

## Context

ADR 0006 ran CI only on pull requests into `main`, so a workflow error, or a check that a local run missed, showed up only at release time, with several merges to search through. The workflow file is already on `main`, so a manual dispatch can run any branch without further setup.

## Decision

- Pull requests into `dev` and into `main` run the jobs `generated`, `lint` and `test`. They need no Docker, so a task's pull request gets an answer in minutes.
- `integration` and `e2e` run on pull requests into `main` and on manual dispatch, as before. Each carries `if: github.base_ref == 'main' || github.event_name == 'workflow_dispatch'`.
- Every task still runs `make lint`, `make test`, `make test-int` and `make test-e2e` locally before its pull request (AGENTS.md rule 4). The fast job is a second check on what a local run might miss, such as stale generated code, not a replacement for the local suites.

## Considered Options

- **The whole suite on every pull request.** Catches the most, but the Docker suites repeat what the task loop already ran and take the longest. Rejected.
- **Release pull requests only (ADR 0006).** Rejected: a workflow's own errors and a stale generated file surface late, and the release should not be the first run.
- **A nightly full run.** Rejected as in ADR 0006: nobody watches a nightly result on a solo project. A dispatch on `dev` before a release covers it.

## Consequences

- A pull request into `dev` that breaks generation, lint or a unit test is caught on a clean runner before it merges.
- A break only the Docker suites find still surfaces at the release pull request or at a dispatch on `dev`.
- Each pull request into `dev` costs one fast run of runner minutes.
