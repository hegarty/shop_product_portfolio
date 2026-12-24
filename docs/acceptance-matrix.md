# Acceptance matrix

Every workflow and ownership boundary maps to named Go checks. `make verify` runs all of
them. `TestAcceptanceMatrix_ReferencesRealTests` (in `docs_test.go`) fails if a test named
here no longer exists, so this file cannot silently go stale.

**Rule for changes:** a change that alters behaviour or a service boundary adds or updates
a row here and its test in the same PR. Adding an operator write route also needs an ADR
and an update to `AllowedOperatorWrites` in `internal/web/surface_test.go`.

| # | Requirement | Checks | Kind |
|---|---|---|---|
| A1 | Import and browse a catalog with a standalone SKU, a multi-variant product and a kit whose composition comes from an authoritative fixture | `TestSync_ImportCatalog`, `TestBrowser_CatalogBrowseAndDetail` | integration, browser |
| A2 | Catalog pagination and detail navigation | `TestBrowser_CatalogBrowseAndDetail` | browser |
| A3 | Kit components show SKUs and quantities, stay separate from variants; unresolvable components and missing feeds show as unavailable | `TestSync_ImportCatalog`, `TestSync_NoCompositionFeed`, `TestBrowser_CatalogBrowseAndDetail` | integration, browser |
| A4 | Re-import is stable (no new rows, same identities) | `TestSync_ReimportIsStable` | integration |
| A5 | Title and SKU changes keep identity; SKU history recorded | `TestSync_TitleAndSKUChangeKeepIdentity` | integration |
| A6 | Supplier links survive SKU and title changes | `TestSuppliers_LinkSurvivesSKUAndTitleChange`, `TestBrowser_SupplierAttach` | integration, browser |
| A7 | Removed upstream items are marked, not deleted; empty upstream catalog refused; transient upstream errors retried | `TestSync_RemovalAndEmptyCatalog`, `TestSync_TransientUpstreamFailureRetries` | integration |
| B1 | Preview and reserve a SKU in the browser; guideline version shown and stored; the reservations list links the current guideline for every role; persists after reload; copy feedback | `TestBrowser_ReserveSKU`, `TestReserve_RecordsVersionAndAudit`, `TestSKUList_LinksGuidelineForViewers` | browser, integration, HTTP |
| B2 | Invalid inputs rejected per written rule (v1.3: unapproved fitment codes, §4 model order, 1PK, non-MXW namespaces, Talaria TL rule) | `TestBuild_RejectsWrittenRuleViolations`, `TestReserve_InvalidInputsRejected`, `TestBrowser_ReserveSKU` | unit, integration, browser |
| B3 | Open guideline decisions gate their inputs (none open in v1.3: D1–D5 closed, nothing gated); decisions are complete; §4 model order is append-only; examples are fixtures not rules | `TestBuild_GuidelineExamples`, `TestDecisionsAreComplete`, `TestBuild_NothingGatedInV13`, `TestModelOrderIsAppendOnly`, `TestBrowser_ReserveSKU` | unit, browser |
| B4 | Existing Shopify SKU refused (case/whitespace-insensitive, including retired SKUs); protected namespaces | `TestReserve_RejectsExistingShopifySKU`, `TestKey_ComparisonRule`, `TestProtectedNamespaces`, `TestBrowser_ReserveSKU` | integration, unit, browser |
| B5 | Duplicate submissions idempotent; concurrent reservations: exactly one wins | `TestReserve_DuplicateSubmissionIsIdempotent`, `TestReserve_ConcurrentRequestsExactlyOneWins`, `TestHTTP_ConcurrentReservationsAndRetries` | integration, HTTP |
| B6 | Reconcile to stable identity when unambiguous; surface ambiguous matches without attaching; keep identity after later SKU change | `TestReconcile_MatchesUnambiguousAndSurfacesConflicts`, `TestBrowser_ReserveSKU`, `TestBrowser_AmbiguousReconciliation` | integration, browser |
| B7 | Warnings that don't block (CF vs ICF, length, reviewed ACC) | `TestBuild_Warnings` | unit |
| C1 | Create a supplier and attach two items in the browser; reload; repeat request creates no duplicates | `TestBrowser_SupplierAttach` | browser |
| C2 | Many-to-many links, retries and concurrent attaches, unknown items/suppliers rejected, audit once per change | `TestSuppliers_AttachManyToManyNoDuplicates`, `TestSuppliers_CreateValidatesAndIsIdempotent` | integration |
| D1 | Authorization for both write workflows; CSRF; cross-origin; anonymous; no open redirect after sign-in | `TestAuthorization_WriteWorkflows`, `TestSafeNext`, `TestBrowser_ViewerCannotWrite`, `TestAuth_LoginSessionAndRoles`, `TestAuth_CookieAttributes`, `TestAuth_ConfigValidation` | HTTP, browser, unit |
| D1b | Single-operator mode (deployed default): no sign-in routes, writes audited as the configured operator, CSRF and same-origin still enforced, operator pages refuse foreign Host names (DNS rebinding), probes unaffected | `TestAuth_SingleOperatorMode`, `TestSingleOperator_NoSignInButProtected`, `TestBrowser_SingleOperatorMode` | unit, HTTP, browser |
| D1c | OIDC sign-in (ADR 0008): Authorization Code + PKCE S256; state, nonce and verifier in a sealed, single-use, expiring flow cookie; `iss` response check; ID token signature (JWKS), issuer, audience, `azp`, expiry and nonce verified; users identified by issuer + subject; unknown roles dropped and no-role users refused | `TestLogin_PKCES256StateNonceAndSealedFlowCookie`, `TestCallback_CreatesServerSideSession`, `TestCallback_Rejections`, `TestCallback_FlowCookieIsSingleUseAndExpires`, `TestNew_RequiresS256AndStrongKey` | unit (fake provider) |
| D1d | OIDC sessions are server-side (opaque `__Host-` cookie: Secure, HttpOnly, SameSite=Lax, Path=/; only its hash stored); absolute expiry enforced server-side; anonymous redirect to sign-in; role-based allow/deny on the server; CSRF-protected logout deletes the session, clears the cookie and hands off to the provider's end-session endpoint; the old cookie stops working | `TestSession_ExpiresServerSide`, `TestLogout_DeletesSessionAndEndsProviderSession`, `TestOIDC_SignInAuthorizeLogout` | unit, HTTP+DB |
| D2 | Operator mutation surface is exactly the workflows in `AllowedOperatorWrites` (two original + ADR 0009's document upload and review), each route requiring its workflow's permission; no document route without `FINANCE_ENABLED`; reads write nothing; writes stay in their tables; undeclared methods 405 | `TestRoutes_MutationSurface`, `TestRoutes_ReadsDoNotWriteAndWritesStayInTheirTables` | unit, HTTP+DB |
| D3 | Shopify adapter never mutates (refused before the network; only declared queries sent; write scopes refused) | `TestAdapter_NeverMutates`, `TestQueries_AreReadOnly`, `TestScopes_RequireReadsAndRejectWrites`; every harness test fails on a fake-recorded violation | unit, integration |
| E1 | Inventory history ordering; on-hand vs available; locations distinct; missing ≠ zero; stale distinguishable | `TestInventory_HistoryMetricsLocationsAndMissingVsZero`, `TestBrowser_CatalogBrowseAndDetail` | integration, browser |
| E2 | Exact margin, missing inputs, currency mismatch; kit cost with incomplete inputs | `TestUnitMargin`, `TestSumKit`, `TestBrowser_CatalogBrowseAndDetail` | unit, browser |
| E3 | Costs, margins and documents visible only to finance roles (owner decision B5); other roles see "restricted" | `TestFinance_CostVisibilityByRole` | HTTP |
| H1 | Upload PDF and image documents in the browser and over HTTP; type sniffed from bytes; unsupported, empty and oversize files refused; byte-identical upload returns the existing document (one blob, row, job, audit event); same form with a different file refused | `TestBrowser_UploadAndReviewDocument`, `TestDocuments_UploadReviewCorrectHTTP`, `TestUpload_DuplicateDetectionAndAudit`, `TestSniff` | browser, HTTP, integration, unit |
| H2 | Extraction (ADR 0009): drafts stored with model, prompt and schema versions; model output decoded strictly; schema built from the same field lists and excludes payment details | `TestWorker_ExtractsPDFAndImage`, `TestDecode_Strict`, `TestSchema_MatchesFieldLists` | integration, unit |
| H3 | Failed extraction: retry with backoff, then waits for an operator; operator retry; refusal not retried; manual entry; expired lease reclaimed | `TestWorker_FailureRetryAndManualEntry`, `TestWorker_ExpiredLeaseIsReclaimed` | integration |
| H4 | Deterministic checks: rounded printed prices informational with the exact unit price; arithmetic, subtotal, total and quantity reconciliation; deposits excluded; discounts reduce; missing values never zero; proforma flagged | `TestChecks_RoundedPricesFreightDiscount`, `TestChecks_InvoiceTotalReconciliation`, `TestParseAmount` | unit |
| H5 | Review: corrections append-only with a reason, schema paths only, latest extraction only, shown after reload; finance viewers read-only; originals served as sandboxed attachments | `TestCorrections_AppendOnly`, `TestCorrections_ApplyAndAppend`, `TestDocuments_UploadReviewCorrectHTTP`, `TestBrowser_UploadAndReviewDocument` | integration, unit, HTTP, browser |
| H6 | Untrusted documents: injected instructions stay transcribed text in a draft and change nothing else; logs carry no document content | `TestDocuments_InjectionStaysADraft`, `TestWorker_LogsCarryNoDocumentContent` | HTTP+DB, integration |
| H7 | Every POST body is bounded (1 MB forms; upload limit on upload routes); multipart parsed only on upload routes | `TestForms_BodiesBounded`, `TestDocuments_UploadReviewCorrectHTTP` | HTTP |
| H8 | Bedrock Converse client (ADR 0009 amendments): one `record_extraction` call per section group, merged, ""/0 mapped back to null, tokens summed, strict decode passes; tool schema has no `$ref` or union types and the groups cover each section once; stop reasons and API errors classified retryable or not; per-model request shape (Claude: auto tool choice, no temperature, 64K; others: forced call, temperature 0, 32K) | `TestBedrock_SectionsMergeIntoAStrictDraft`, `TestToolSchema_FitsBedrockGrammar`, `TestBedrock_FailuresClassified`, `TestBedrock_RequestShapePerModel` | unit |
| F1 | Clean install, upgrade from previous release, full rollback round trip, concurrent migrators, coexistence with other services' bookkeeping | `TestMigrations_CleanInstall`, `TestMigrations_UpgradeFromPreviousRelease`, `TestMigrations_ConcurrentMigrators`, `TestMigrations_CoexistsWithOtherServices` | integration |
| G1 | CI runs the same suite as `make verify`; the matrix names only real tests | `TestCI_MatchesMakeVerify`, `TestAcceptanceMatrix_ReferencesRealTests` | repo check |
| G2 | Image runs as a numeric non-root UID, so Kubernetes `runAsNonRoot` can verify it | `TestDockerfile_NumericUser` | repo check |

## Outside the deterministic suite

| Check | Command | Needs |
|---|---|---|
| Image builds; init-step migration; `/healthz`, `/readyz`; sign-in; rollback path (readyz 503 when schema behind, recovers) | `scripts/container-smoke.sh` | Docker |
| Read-only production smoke after a rollout | `scripts/live-smoke.sh` | kubectl access to eks-prod |
| Live extraction on Bedrock (real model, costs money; documents kept outside the repo): draft decodes strictly, checks printed (`TestLive_Extract`) | `BEDROCK_LIVE_DOCS=a.pdf,b.jpg go test -tags bedrocklive -run TestLive_Extract -v ./internal/extraction/` | AWS credentials for the account |
