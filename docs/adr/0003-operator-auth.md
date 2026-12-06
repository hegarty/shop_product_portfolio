# 0003: Interim operator authentication and audit

**Status:** Accepted 2026-12-06. Revisit when the platform gets an identity system
(shop_docs ADR-0007 defers it).

## Context
Writes must be attributable and restricted, but the platform has no users, no SSO and no
ingress (ADR-0014): in-cluster UIs are reached with `kubectl port-forward`, which already
requires cluster credentials.

## Decision
- Operators (id, name, bcrypt hash, roles) and a session signing key are one JSON secret,
  `commerce-intel/product-portfolio/devmoto-operators`, read via Pod Identity. Hashes from
  `go run ./cmd/hashpw`. Never in Git or manifest env vars.
- Roles: `viewer` (read), `sku_reserver`, `supplier_editor`, `admin`. Each route declares
  one permission (`internal/web.Routes`).
- Session: HMAC-signed cookie, `HttpOnly`, `Secure`, `SameSite=Strict`, relative
  `Max-Age` (12 h; expiry enforced server-side — a browser clock differing from the
  server's must not drop the session, which a test caught). Removing an operator revokes
  their sessions; rotating the key signs everyone out.
- CSRF token on every form; cross-origin POSTs refused; strict CSP; no inline scripts.
- Every operator write inserts an `audit_events` row in the same transaction.

## Consequences
No self-service password reset; the owner edits the secret. Covered by `TestAuth_*`,
`TestAuthorization_WriteWorkflows`, `TestBrowser_ViewerCannotWrite`.
