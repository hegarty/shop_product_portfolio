# 0012: A JSON API and an app front end

**Status:** Accepted 2026-12-31 (owner decisions D1–D12, all as recommended). Progress
is in the steps table at the end. Plan:
`shop_docs/docs/plans/api-and-app-frontend.md` (shop_docs#35), referred to below as "the
plan".

## Context
Every operator screen is a server-rendered HTML page in `internal/web`. That works, but:
- invoice review is a sequence of full-page form posts. A reviewer can't see the blocking
  count change as lines are resolved, upload progress, or extraction progress without
  reloading;
- there is no machine-readable interface, so nothing else (for example `shop_analytics`)
  can ask this service a question over HTTP;
- about 900 lines of view logic in `internal/web` decided what an operator sees. Steps
  2–4 moved it into domain packages (`costs.Review.Lines`, `extraction.Correct`,
  `matching.Lookup`, `valuation`, `items`, `sales.Summarize`, keyset paging), so a second
  transport can share one implementation.

The guarantees that must survive any new transport:
- the Shopify adapter is read-only (ADR 0004);
- operator writes are only the workflows in `AllowedOperatorWrites`
  (`internal/web/surface_test.go`), each with its permission, audit and transaction;
- sign-in is the platform OIDC flow with a server-side session (ADR 0008); tokens never
  reach the browser;
- the server decides what blocks an approval (ADR 0010).

## Owner decisions (2026-12-31)
| # | Decision |
|---|---|
| D1 | Every API `POST` requires an `Idempotency-Key`. Writes whose domain has no key use a new `api_idempotency` table, written in the workflow's own transaction. |
| D2 | Every API review write and the approval require `If-Match` with the review version (412 when stale, 428 when missing). The HTML forms keep today's extraction-only check until they retire. |
| D3 | Extraction runs get identity: a `run` counter on `document_jobs` and a `document_job_runs` history (expand-only migration). A job id is `{documentId}.{run}`. |
| D4 | Machine clients get read-only roles only, and no client is created until a named consumer exists. A machine write needs its own ADR. |
| D5 | Sessions stay 12 h absolute from sign-in, with roles fixed at sign-in. The app warns 5 minutes before expiry and keeps unsaved state across re-sign-in. No sliding expiry. |
| D6 | Catalog sync is read-only in v1 (`GET /sync-status`). Triggering a sync needs its own ADR. |
| D7 | The original document stays a sandboxed download in v1. An inline preview is decided after the review screen ships. |
| D8 | Visual design starts from today's `app.css` tokens, with a design-reference page in staging. The owner signs off before the review screen ships. |
| D9 | The front end lives in `web/` in this repository. |
| D10 | End-to-end tests stay on go-rod and the `acceptance/` harness. |
| D11 | `make verify` includes the front end (`web-verify`, Node pinned in `web/.nvmrc`). `make verify-go` stays for Go-only work. |
| D12 | No web framework: standard `net/http`, with `oapi-codegen` (`std-http`, strict server) and `kin-openapi` validation. |

## Decision

### Contract
- **Versioned JSON under `/api/v1`.** Only a breaking change adds `/api/v2`, and v1 stays
  up until its last client moves. Additive changes stay in v1; `info.version` is semver.
- **Spec first.** `api/openapi.yaml` (OpenAPI 3.1) is hand-written and is the source of
  truth. Go server types (`oapi-codegen`, strict server) and the TypeScript client
  (`openapi-typescript` + `openapi-fetch`) are generated from it and committed. CI
  regenerates both and fails on any diff.
- **Values.** Money and quantities are decimal strings (`Decimal`: `^-?\d+(\.\d+)?$`;
  money is `{amount, currency}`), never JSON numbers; the stored scale is kept. Times are
  RFC 3339 UTC; dates are `YYYY-MM-DD`. Shopify IDs travel as their numeric tail, never as
  `gid://` strings.
- **Lists.** Cursor paging (`?limit=` up to 200, `&cursor=`), returning
  `{items, nextCursor}`. The cursor is opaque and wraps the store's keyset cursor
  (`catalog.ProductCursor`, `documents.DocumentCursor`). Filters and sorts are only those
  the domain supports, under the same permissions; an unknown value is a 400.
- **Errors.** `application/problem+json` (RFC 9457) with a stable `code`, `errors[]`
  (`{pointer, message}`) for field validation and `checks[]` for a blocked approval. Each
  typed domain error maps to one code in one table in `internal/api`. Statuses: 400, 401,
  403, 404, 409 (state conflict), 412, 413, 415, 422 (validation, blocked,
  `idempotency_mismatch`), 428, 429.
- **Idempotency (D1).** Where the domain takes a key (reserve, supplier create, upload,
  approve) it is passed through. Otherwise `api_idempotency` keeps
  `(tenant, actor, key) → (route, request hash, status, response)` for 24 h: a repeat
  returns the stored response; the same key with another body is 422.
- **Concurrency (D2).** `GET /documents/{id}/review` returns the review version as its
  ETag (`Review.Version`). `costs.Resolve` gains an optional expected version. Approval
  still sends `version` in the body, so the audit records what the approver saw.
- **Jobs (D3).** Extraction is a job resource (`status`, `model`, `attempts`,
  `errorCode`, `progress: {step, of}`, `extractionId`). Starting one is 202 with
  `Location`. The worker writes progress after each section-group call (row H8).
- **Resources** are those of the plan's section 2.2: session, catalog, items and sales,
  SKU guideline and reservations, suppliers, documents and jobs, review, approval, cost
  records and invoices, extraction models. Every write is an existing workflow over a new
  transport.

### Server
- **One binary, one route table.** API routes are `Route` values in `Server.Routes()`,
  so the host check, authentication, permission, body limit and CSRF middleware apply,
  and `TestRoutes_MutationSurface` sees them. Handlers in `internal/api` decode, call the
  domain, map errors and encode; neither `internal/web` nor `internal/api` holds business
  rules.
- **`AllowedAPIWrites`** maps each API write route to a workflow of
  `AllowedOperatorWrites` with the same permission. An API write outside it fails the
  surface test; adding a workflow still needs an ADR.
- **The spec is checked against the server:** `TestAPI_SpecMatchesRoutes` (every
  operation is a route and every `/api/v1` route is in the spec, with the same method,
  path, `x-permission` and `x-workflow`); every API test validates its responses against
  the spec; a spec lint rejects `type: number` and requires `x-permission` on every
  operation and `x-workflow` on every write.
- **Behind a switch.** `API_ENABLED` turns the API on per environment: off in production
  until the read-only API (plan step 6) is verified in staging.

### Auth
- **Browsers: same-origin BFF.** The existing OIDC sign-in and `__Host-pp_session`
  cookie (`HttpOnly`, `Secure`, `SameSite=Lax`). `GET /api/v1/session` returns the
  operator, roles, permissions, `expiresAt` and the session's CSRF token; every API write
  sends it as `X-CSRF-Token`, and the existing same-origin check applies. No CORS headers,
  ever; `devmoto-app` keeps empty `webOrigins`. An API request without a session is a 401,
  not a redirect.
- **Machine clients (D4).** `Authorization: Bearer` with a Keycloak client-credentials
  token: signature against the issuer's JWKS, `iss`, `exp`, `aud` containing
  `devmoto-api`, and `azp` in a configured allow-list. Roles are filtered against
  `auth.Roles`; the audit actor is `client:<azp>`. Read-only roles in v1. A request with
  both a session cookie and a bearer token is refused (400). The realm changes are the
  Identity Agent's (shop_keycloak ADR-0019 amendment).
- **Permissions** are today's (`internal/auth`); the plan's section 3.3 maps each
  endpoint to one.

### Front end
- **`web/` (D9):** TypeScript (strict), Vite, React 19, TanStack Query and Router, React
  Aria Components with CSS Modules, `openapi-fetch`. Built in a Docker stage
  (`npm ci --ignore-scripts`, Node pinned by digest) and embedded with `go:embed` in
  `internal/spa`; a committed stub keeps `go build` and `go test` working without Node.
- **Served under the existing CSP**, unchanged: no inline scripts or styles, no CSS-in-JS
  that injects `<style>`, the module-preload polyfill off. Hashed assets under
  `/app/assets/` are cached immutably; everything else stays `no-store`. The browser suite
  fails on any CSP violation.
- **Migration.** The app is served under `/app/` and replaces the HTML pages screen by
  screen, invoice review first. A retired page's browser tests are replaced in the PR that
  retires it, never deleted without a replacement. Retiring a page and moving the app to
  `/` are amendments to this ADR.
- **The app decides nothing the server decides.** The blocking count, the checks and what
  approval would record come from the server's recalculated review. Approval, rejection,
  cost corrections and reservations are never optimistic.
- **Accessibility:** WCAG 2.2 AA, with `axe-core` in component tests and in the browser
  suite.

### Operations
- **Rate limits** in process, per actor and route class (reads 20/s burst 60, writes 5/s,
  uploads 1/s; 429 with `Retry-After`). Accurate while there is one replica; a second
  replica needs a shared store first.
- **Audit:** API writes add `via: "api"`, the request id and, for bearer clients, the
  client to the audit detail. Reads are not audit events.
- **Access log:** route pattern (never raw IDs), method, status, duration, actor, request
  id and size. Never bodies, finance filter values, tokens or cookies.
- **Responses** carry `X-App-Version`; the app offers a reload on a mismatch and never
  reloads on its own.

### Not in v1
- triggering a catalog sync (D6);
- machine writes (D4);
- an inline document preview (D7);
- an API on shop_ingestor: this service already reads its tables read-only, and the app
  is the only consumer;
- server-sent events: job polling (2 s, then 10 s) is enough while one reviewer works at a
  time.

## Consequences
- **One set of rules, two transports.** HTML and API call the same domain functions, so
  a rule changes in one place. Until a page retires, the same review can be edited from
  both; D2 protects API writes, and the HTML review retires in the PR after the app's
  review screen ships.
- **Four behaviour changes** come with their own steps and amendments:
  - D1 adds `api_idempotency` to every workflow's allowed tables;
  - D2 is an ADR 0010 amendment (resolution accepts an expected version);
  - D3 is an ADR 0009 amendment (run ids, run history, progress);
  - D4 is a shop_keycloak ADR-0019 amendment (the `devmoto-api` scope and clients).
- **Node enters the build (D11).** `make verify` needs Node; the lockfile, `npm ci
  --ignore-scripts`, Dependabot and few dependencies limit the supply-chain risk in a
  public repository. `make verify-go` stays for Go-only changes.
- **A second agent works in this repository**, split by path: the API and App Front End
  Agent owns `api/`, `internal/api`, `internal/spa`, `web/`, `AllowedAPIWrites` and this
  ADR; the Product Portfolio Agent keeps the domain, migrations, workers, `internal/web`,
  `AllowedOperatorWrites` and ADRs 0001–0011 (shop_docs `agent-topology.md`).
- **The acceptance matrix** reserves section K for the API and the app; each step fills
  its rows with real tests.

## Steps
From the plan's section 8; each is one PR with `make verify` passing and a SESSION.md
entry.

| # | Step | Status |
|---|---|---|
| 1 | This ADR; matrix section K reserved | merged (#68) |
| 2–4 | Domain moves and keyset paging | merged (#65, #66, #67) |
| 5 | API skeleton: `api/openapi.yaml`, generation, `internal/api`, problems, `GET /session`, spec checks, `AllowedAPIWrites` (empty), `API_ENABLED` | merged (#69) |
| 6 | Read-only API | 6a merged (#70), on in staging and production (eks-prod-gitops#53, #54); 6b this PR; 6c bearer tokens |
| 7 | App shell under `/app/`, design-reference page (D8) | |
| 8 | Migration: `api_idempotency`, job runs (D1, D3) | |
| 9 | Document API | |
| 10 | Review API with If-Match (D2) | |
| 11 | Approval API | |
| 12 | App: documents list and upload with progress; job polling | |
| 13 | App: invoice review end to end. The owner reviews one real document in staging | |
| 14 | Retire the HTML review (308 to `/app/documents/*`); amendment | |
| 15–18 | Suppliers, SKU reservation, items, catalog; each retirement is the owner's call | |
| 19 | The app moves to `/`; amendment | |
| K, G | shop_keycloak `devmoto-api` scope (D4); eks-prod-gitops `API_ENABLED` per environment | other repositories |
