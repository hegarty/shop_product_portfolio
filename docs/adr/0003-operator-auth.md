# 0003: Operator authentication and audit

**Status:** Accepted 2026-12-06. **Amended 2026-12-06: password sign-in deferred** —
the deployment runs in single-operator mode (below). Revisit when a second person needs
access, when the app gets an ingress, or when the platform gets an identity system
(shop_docs ADR-0007); the target then is SSO via IAM Identity Center behind an OIDC proxy.
**Amended 2026-12-16: superseded in deployment by [ADR 0008](0008-oidc-sign-in.md)** —
production has run `AUTH_MODE=oidc` since 2026-12-14; both modes below are dormant.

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

## Amendment (2026-12-06): single-operator mode is the deployed default

**Context.** The owner is the only person with access to `eks-prod`. The only route to
the UI is `kubectl port-forward`, which already requires the owner's AWS SSO session and
cluster access entry. A second credential added operational cost (hashes, secret edits,
restarts) without separating anyone.

**Decision.** `AUTH_MODE` selects the mode; it has no default, so the choice is always
explicit.
- `single-operator` (deployed): no sign-in routes and no operators secret. Every request
  acts as `OPERATOR_ID` with all roles. Writes are still audited under that ID.
- `operators` (dormant, still tested): the password sign-in above, unchanged.

Kept in both modes, because a web page in the operator's browser can reach a
`localhost` port-forward:
- a per-process CSRF token on every form, and cross-origin POSTs refused;
- operator pages answer only to `localhost` / `127.0.0.1` / `::1` (plus `ALLOWED_HOSTS`),
  returning 421 otherwise — this stops DNS rebinding. Probes are public routes and still
  work on the pod IP.

**Consequences.** Anyone who can port-forward to the pod acts as the operator, so cluster
access *is* the access control: do not grant it to anyone else without switching to
`operators` mode (or SSO) first. The empty secret
`commerce-intel/product-portfolio/devmoto-operators` and the role's read permission on it
stay in place so the switch needs no infrastructure change. Covered by
`TestAuth_SingleOperatorMode`, `TestSingleOperator_NoSignInButProtected`,
`TestBrowser_SingleOperatorMode`.

## Amendment (2026-12-16): OIDC is the deployed mode; the modes above are dormant

**Context.** Since 2026-12-14 the app is public at `https://app.devmoto.us` and runs
`AUTH_MODE=oidc` ([ADR 0008](0008-oidc-sign-in.md)). Single-operator mode assumed that
port-forward access was the access control. That no longer holds once the app is public.

**Decision.**
- `single-operator` must not be deployed again while the app has a public hostname.
- `operators` (password) mode stays dormant.
- Both modes stay in the code and their tests keep running until they are retired.
  Retiring them removes the code, the tests and the dormant operators-secret fields
  except `session_key`, which OIDC mode still reads.
- **Retirement trigger:** a live check with a `devmoto-viewers` account (writes refused).
  That check comes before any second user.

**Consequences.** Roles now come from Keycloak groups (ADR 0008), not from the operators
secret. Audit rows written before 2026-12-14 carry `OPERATOR_ID` (`owner`); later rows
carry the Keycloak subject.
