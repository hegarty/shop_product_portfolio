# Architecture Decision Records — shop_product_portfolio

Service-level decisions. Platform-level ones live in
[`shop_docs/docs/adr/`](https://github.com/hegarty/shop_docs/tree/main/docs/adr)
(this service: ADR-0017; its SKU guideline: ADR-0018).

- [0001 - A dedicated repository and its ownership boundaries](0001-dedicated-repository.md)
- [0002 - Own Postgres schema in the shared RDS database](0002-own-postgres-schema.md)
- [0003 - Interim operator authentication and audit](0003-operator-auth.md)
- [0004 - Read-only Shopify adapter and catalog projection (interim source)](0004-read-only-shopify-adapter.md)
- [0005 - SKU reservations: guideline version, comparison key, reconciliation](0005-sku-reservations.md)
- [0006 - Inventory observations, kit composition and economics](0006-inventory-kits-economics.md)
- [0007 - Release: init-container migrations, expand/contract, CronJob sync](0007-release-and-migrations.md)
- [0008 - OIDC sign-in through the platform identity provider](0008-oidc-sign-in.md)
- [0009 - Financial documents and extraction drafts (cost intelligence M2)](0009-financial-documents.md)
- [0010 - Invoice approval, cost records and supplier relationships (cost intelligence M3)](0010-invoice-approval-and-costs.md)
- [0011 - Items: variants grouped by SKU family, and where their sales will come from](0011-items-by-sku-family.md)
- [0012 - A JSON API and an app front end](0012-json-api-and-app-front-end.md)
