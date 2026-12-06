# 0007: Release — init-container migrations, expand/contract, CronJob sync

**Status:** Accepted 2026-12-06. Platform deploy model: shop_docs ADR-0013.

## Decision
- One image, three binaries: `/app/portfolio` (Deployment), `/app/sync` (CronJob, every
  15 min, `concurrencyPolicy: Forbid`), `/app/migrate` (init container).
- Migrations run in the init container, serialized by an advisory lock. **Expand/contract
  only:** a migration must work with the previous binary, so rollback = revert the GitOps
  image PR; down-migrations exist for manual use only.
- `/healthz` = process alive; `/readyz` = DB reachable and schema at the binary's version.
- Manifests live in `eks-prod-gitops` `apps/commerce-intel/shop-product-portfolio/`.
  Promotion is a human PR setting tag **and** digest; the image is built and Trivy-scanned
  by CI and pushed to ECR `commerce-intel/shop-product-portfolio` (push role pending,
  platform gap).
- Access: ClusterIP + `kubectl port-forward` (no ingress, ADR-0014).

## Release validation
1. `make verify-twice` green; CI green.
2. `scripts/container-smoke.sh` (image, init migration, probes, rollback path).
3. After merge of the promotion PR: `scripts/live-smoke.sh` (read-only).
