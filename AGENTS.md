# Agent Guidelines

## Git Hooks & CI Parity

- Versioned git hooks live in `.githooks/`:
  - `.githooks/pre-commit`: runs fast scoped checks on staged files (`golangci-lint fmt`, `go vet`, `go fix -diff`, `golangci-lint run`, `node --check`, `node --test internal/server/web_test.mjs`, and `shellcheck`).
  - `.githooks/pre-push`: runs full `make check` matching `.github/workflows/ci.yml` (using a temporary detached worktree when needed).
- Ensure `core.hooksPath` is set to `.githooks`:
  - Run `make install-hooks` once on any fresh clone (git worktrees share the repo's `core.hooksPath`).
- Do **not** pass `--no-verify` to `git commit` or `git push` unless the user explicitly instructs you to bypass hooks.
- Standard remediation commands when a hook fails:
  - `make fmt` (apply `gofumpt` formatting)
  - `go fix ./...` (apply Go modernization fixes)
  - `make check` (run full lint and test suite)
