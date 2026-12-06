# Security Policy

This service shows a real business's product catalog, costs and suppliers to authorized
operators and records SKU reservations and supplier links. Please report suspected
vulnerabilities privately.

## Reporting a vulnerability

Use GitHub's private vulnerability reporting for this repository (Security tab -> "Report
a vulnerability"), or email me@terencehegarty.com if that isn't available. Include a
description, reproduction steps or a proof of concept, and the commit/version tested.

## Scope

Particularly interested in:

- Any way to make the Shopify adapter send a mutation, or to obtain its token
- Authentication or authorization bypasses (sessions, CSRF, role checks), or any write
  outside the two operator workflows
- Anything that lets one tenant's data appear in another tenant's views
- Injection via Shopify-controlled fields (titles, SKUs, options) into HTML, SQL or logs

## Secrets handling

No Shopify credential, operator password hash, session key or database credential is ever
committed here. All are read from AWS Secrets Manager at runtime through the pod's EKS Pod
Identity role — see [shop_docs/docs/security.md](https://github.com/hegarty/shop_docs/blob/main/docs/security.md).
Test fixtures are synthetic; never commit real store data (`.gitignore` blocks `*.csv` and
`*.jsonl` outside `testdata/`).
