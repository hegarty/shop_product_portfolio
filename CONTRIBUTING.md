# Contributing

- Branch, PR, CI green (`build` runs `make verify`), signed commits — governed by
  [`github_policy-as-code`](https://github.com/hegarty/github_policy-as-code).
- Every behaviour or boundary change updates, in the same PR: the Go acceptance checks,
  [`docs/acceptance-matrix.md`](docs/acceptance-matrix.md), an ADR when the decision is
  durable, [`SESSION.md`](SESSION.md), and shop_docs `agent-topology.md` if ownership moves.
- Migrations: numbered `up`/`down` pairs, expand/contract only, extend
  `internal/dbx/dbx_test.go` when data is transformed.
- Fixtures are synthetic. Never commit store exports, secrets, or tokens.
