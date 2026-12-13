# 0008: OIDC sign-in through the platform identity provider

**Status:** Proposed 2026-12-08. Implements the target that ADR 0003 deferred ("SSO …
when the app gets an ingress, or when the platform gets an identity system"). Platform
side: shop_docs ADR-0019 (Keycloak, `https://auth.devmoto.us/realms/devmoto`).

## Context
The app is about to be reachable from phones and laptops at `https://app.devmoto.us`
through the platform's public ALB. Single-operator mode assumes that port-forward access
is the access control, so it must not be used once the app is public. Keycloak gives
invite-only, passkey-only identities with client roles.

## Decision
New `AUTH_MODE=oidc`. The other two modes are unchanged, and `AUTH_MODE` still has no
default.

- **Library:** `coreos/go-oidc` v3 with `golang.org/x/oauth2`.
- **Flow:** Authorization Code with PKCE S256 for the confidential client `devmoto-app`.
  `state`, `nonce` and the verifier live in a 10-minute, single-use, AES-GCM-sealed
  `__Host-pp_auth` cookie, keyed from the session key.
- **Callback checks:**
  - the sealed cookie is present and its `state` matches;
  - the RFC 9207 `iss` parameter matches;
  - the ID token's signature (issuer JWKS), `iss`, `aud`, `exp` and `nonce` are valid,
    and `azp` too when there are several audiences.

  The provider's discovery `issuer` must equal `OIDC_ISSUER` exactly, and the provider
  must advertise S256, or the app doesn't start.
- **Identity:** users are identified by (issuer, subject). `Operator.ID` is the subject,
  and audit rows record it. Only one issuer is configured per deployment, and sessions
  from another issuer are rejected.
- **Authorization** stays on the server. Roles come from the ID token `roles` claim
  (devmoto-app client roles assigned through groups) and are filtered to the four known
  roles. A user with none is refused at sign-in. Routes keep their per-route permission.
- **Sessions are server-side.** Table `oidc_sessions` (migration 0003, expand-only) holds
  SHA-256(id), identity, roles, a per-session CSRF token, and the ID token, kept only as
  the logout `id_token_hint`. The browser gets `__Host-pp_session`: a 256-bit random id,
  Secure, HttpOnly, SameSite=**Lax**, Path=/, 12 h `Max-Age`, and the same 12 h
  absolute expiry enforced server-side. Every sign-in issues a new id and ends any
  earlier session in that browser.
- **Why SameSite=Lax:** a sign-in that started from a cross-site link (an invitation
  email) returns through a redirect chain. Browsers withhold Strict cookies for that
  whole chain, which loops back to sign-in. State changes stay protected by the
  per-session CSRF token on every form and by refusing cross-origin POSTs.
- **Logout:** `POST /logout` (CSRF) deletes the row, clears the cookie, and redirects to
  the provider's `end_session_endpoint` with `id_token_hint` and the exact
  `post_logout_redirect_uri` `/auth/logged-out`. CSP `form-action` gains the issuer's
  origin, because browsers apply `form-action` to that redirect.
- **Host pinning:** with `ALLOWED_HOSTS` set in `oidc` mode, pages answer only to those
  hosts (localhost is no longer implied).
- **Routes:** `GET /auth/login`, `GET /auth/callback`, `GET /auth/logged-out` (public);
  `GET /auth/me` (the caller's own issuer, subject, name and roles as JSON, no tokens;
  used by the post-deploy suite); `POST /logout`.

## Consequences
- **Session lifetime:** a role change in Keycloak applies at the next sign-in (at most
  12 h). Removing a user, or logging them out in Keycloak, doesn't end an app session
  already issued.
- **Follow-up:** add OIDC back-channel logout (`sid` is stored for it) to end app
  sessions immediately.
- **Configuration and secrets:** the deployment needs `OIDC_CLIENT_SECRET_ID` (client
  secret) and `SESSION_SECRET_ID` (`session_key`). Production reuses the operators
  secret's `session_key`.
- **Tests:** `TestCallback_Rejections` and the other `oidcauth` tests use a fake
  provider. `TestOIDC_SignInAuthorizeLogout` runs the real handler with the Postgres
  session store. Deployed behaviour, including passkeys and cookies in a real browser,
  is checked by `shop_keycloak`'s `make verify-postdeploy` against staging.
