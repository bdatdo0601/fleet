# Agent Guidelines

## Git Hooks & CI Parity

- Versioned git hooks live in `.githooks/`:
  - `.githooks/pre-commit`: runs fast scoped checks on staged files (`golangci-lint fmt`, `go vet`, `go fix -diff`, `golangci-lint run`, `make web-lint`, `make web-test`, `make web-build`, and `shellcheck`).
  - `.githooks/pre-push`: runs full `make check` matching `.github/workflows/ci.yml` (using a temporary detached worktree when needed).
- Fleet web UI (`web/`) uses Svelte 5, TypeScript, Tailwind CSS v4, and Vite:
  - Follow `web/DESIGN.md` for tokens, standardized components (`web/src/components/ui/`), responsive rules, and Svelte 5 conventions.
  - `make web-lint` runs Biome (`biome check . --error-on-warnings` with GritQL rules), Oxlint (`--type-aware` + `anti-slop` + `@interfere/landmines` + `eslint/max-lines`), `node web/tools/check-file-lines.mjs` (`<= 600` raw lines per non-test file), `svelte-check`, and `tsc --noEmit`.
  - `make web-test` runs co-located MSW-backed Vitest integration tests (`web/src/**/*.test.ts`).
- Ensure `core.hooksPath` is set to `.githooks`:
  - Run `make install-hooks` once on any fresh clone (git worktrees share the repo's `core.hooksPath`).
- Do **not** pass `--no-verify` to `git commit` or `git push` unless the user explicitly instructs you to bypass hooks.
- Standard remediation commands when a hook fails:
  - `make fmt` (apply `gofumpt` and Biome formatting)
  - `go fix ./...` (apply Go modernization fixes)
  - `make check` (run full lint and test suite)

## Pull Requests & Auto-Merge

- For non-breaking fixes and routine improvements in this repo, proactively open a PR on a feature branch, wait for CI (`check`) to pass, and merge it automatically (`gh pr merge --squash --delete-branch`) so `main` builds a new signed release for the next `fleet sync`.
- Do **not** auto-merge breaking changes (schema/protocol incompatibilities, destructive migrations, auth/security boundary changes, or behavior changes that require user sign-off): open the PR, wait for CI, and ask the user before merging.
- Keep `AGENTS.md` and `CLAUDE.md` identical when updating repo instructions.
