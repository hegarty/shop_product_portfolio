# Invoice rules

Every rule the owner has given for reading and approving invoices, and where it is
enforced. Change a rule here and in the place named; each has a test (see
`acceptance-matrix.md`).

**Layers:**
- **Prompt:** `internal/extraction/model.go`, versioned (`PromptVersion`). It tells the
  model how to read the document. Only new extractions get it.
- **Tidy:** `internal/extraction/tidy.go`. It runs every time a review is read, on every
  extraction, old or new. The stored extraction is never changed, and a reviewer's
  correction is never tidied.
- **Review:** `internal/costs/review.go` (`load`, `fill`, `Evaluate`). It fills,
  matches and decides what blocks approval.

| Rule | Decision | Prompt | Tidy | Review |
|---|---|---|---|---|
| Every upload is an invoice; ignore the title ("Order information", "PI") | B19 | v5 | | an unapprovable kind is read as `invoice`, noted |
| Color is the color name alone: "Black 80", "Black (black pedal)" are "Black" | I19 | v4 | `TidyColours` | |
| A placeholder cell (`/`, `-`, `—`, `N/A`, `none`) is not printed | B18 | v5 | `TidyPlaceholders` | |
| Never invent an invoice number | B17 | v5 | | |
| No invoice number: the invoice date `YYYYMMDD`, then `-1`, `-2` that day | B17 | | | `fill`, `NextDateNumber` |
| No invoice date: the upload date. No currency: USD. No total: lines plus charges | B18 | | | `fill` |
| Only a stock line's name, SKU, unit price, quantity and line total block | B18 | | | `Evaluate` |
| Excluded and charge lines need none of those fields | B18 | | | `Evaluate` |
| A printed total, subtotal or quantity total that doesn't reconcile still blocks | B18 | | | `extraction.Run` |
| Rounded printed unit prices: the line total is authoritative, one note per invoice | ADR 0009, B18 | | | `extraction.Run` |
| A line whose SKU (or approved mapping) names one catalog item, without conflict, is matched with no click | B20 | | | `load` |
| A SKU whose color disagrees with the line's color is left for the reviewer | B20 | | | `matching.Conflicts` |
| Units per purchase unit default to 1 unless the line states a pack | B16 | | | `load` |

Decisions: ADR 0010 (B-numbers), ADR 0009 (prompt versions), acceptance matrix row I19,
I21.
