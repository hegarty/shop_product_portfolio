// Package extraction turns a financial document into an untrusted,
// schema-valid draft (shop_docs ADR-0020; docs/adr/0009-financial-documents.md)
// and runs deterministic checks on it. The model reads; this code decides
// nothing financial: no draft value becomes a cost until a person approves
// it (milestone M3), and every figure shown is computed here, exactly, from
// the printed values.
package extraction

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// SchemaVersion identifies the draft shape. Bump it on any change to the
// field lists below; stored drafts keep the version they were made with.
const SchemaVersion = "v1"

// Field lists: the single source for the output schema, decoding and the
// paths a reviewer may correct.
var (
	SupplierFields = []string{"name", "address", "email", "phone", "country"}
	HeaderFields   = []string{"invoice_number", "revision", "invoice_date", "purchase_order_ref", "currency", "incoterm",
		"payment_terms", "shipping_terms", "subtotal", "invoice_total", "printed_total_quantity"}
	LineFields = []string{"line_no_as_printed", "supplier_part_no", "devmoto_sku", "description", "model_fitment", "color",
		"material", "size_or_dimensions", "other_attributes", "quantity", "unit_of_measure", "pack_quantity",
		"unit_price", "line_discount", "line_total"}
	DocumentKinds = []string{"invoice", "proforma", "credit_note", "revised_invoice", "order_confirmation",
		"freight_invoice", "customs_entry", "quote", "other"}
	ChargeKinds = []string{"shipping", "freight", "duty", "tax", "brokerage", "discount", "rounding", "deposit_request", "other"}
	Presences   = []string{"explicit", "calculated", "inferred", "missing"}
	Confidences = []string{"high", "medium", "low"}
)

// Value is one extracted field with its evidence.
type Value struct {
	Text       *string `json:"text"`
	Presence   string  `json:"presence"`
	Page       *int    `json:"page"`
	Evidence   *string `json:"evidence"`
	Confidence string  `json:"confidence"`
}

// String is the value's text, "" when missing.
func (v Value) String() string {
	if v.Text == nil {
		return ""
	}
	return *v.Text
}

// Missing is the zero value for an absent field.
func Missing() Value { return Value{Presence: "missing", Confidence: "high"} }

// DocumentInfo classifies the document.
type DocumentInfo struct {
	Kind           string `json:"kind"`
	TitleAsPrinted Value  `json:"title_as_printed"`
	PageCount      int    `json:"page_count"`
}

// Charge is an invoice-level charge or adjustment.
type Charge struct {
	Kind           string `json:"kind"`
	LabelAsPrinted Value  `json:"label_as_printed"`
	Amount         Value  `json:"amount"`
}

// Draft is a document's extraction: everything printed that matters, as
// printed, with evidence. Bank and payment details are deliberately absent.
type Draft struct {
	Document DocumentInfo       `json:"document"`
	Supplier map[string]Value   `json:"supplier"`
	Header   map[string]Value   `json:"header"`
	Lines    []map[string]Value `json:"lines"`
	Charges  []Charge           `json:"charges"`
	Notes    []string           `json:"notes"`
}

// Skeleton is an empty draft for manual entry.
func Skeleton() Draft {
	d := Draft{Document: DocumentInfo{Kind: "other", TitleAsPrinted: Missing()},
		Supplier: map[string]Value{}, Header: map[string]Value{}, Lines: []map[string]Value{}, Charges: []Charge{}, Notes: []string{}}
	for _, f := range SupplierFields {
		d.Supplier[f] = Missing()
	}
	for _, f := range HeaderFields {
		d.Header[f] = Missing()
	}
	return d
}

func newLine() map[string]Value {
	l := map[string]Value{}
	for _, f := range LineFields {
		l[f] = Missing()
	}
	return l
}

// Decode parses and validates a draft strictly: unknown fields, missing
// fields and out-of-range enums are errors. Model output passes through
// here even though the API constrains it to the schema.
func Decode(raw []byte) (Draft, error) {
	var d Draft
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return d, fmt.Errorf("draft: %w", err)
	}
	if dec.More() {
		return d, errors.New("draft: trailing data")
	}
	if !slices.Contains(DocumentKinds, d.Document.Kind) {
		return d, fmt.Errorf("draft: document.kind %q", d.Document.Kind)
	}
	if err := checkValue("document.title_as_printed", d.Document.TitleAsPrinted); err != nil {
		return d, err
	}
	if err := checkObject("supplier", d.Supplier, SupplierFields); err != nil {
		return d, err
	}
	if err := checkObject("header", d.Header, HeaderFields); err != nil {
		return d, err
	}
	if d.Lines == nil || d.Charges == nil || d.Notes == nil {
		return d, errors.New("draft: lines, charges and notes are required")
	}
	for i, l := range d.Lines {
		if err := checkObject(fmt.Sprintf("lines[%d]", i), l, LineFields); err != nil {
			return d, err
		}
	}
	for i, c := range d.Charges {
		if !slices.Contains(ChargeKinds, c.Kind) {
			return d, fmt.Errorf("draft: charges[%d].kind %q", i, c.Kind)
		}
		for name, v := range map[string]Value{"label_as_printed": c.LabelAsPrinted, "amount": c.Amount} {
			if err := checkValue(fmt.Sprintf("charges[%d].%s", i, name), v); err != nil {
				return d, err
			}
		}
	}
	return d, nil
}

func checkObject(at string, m map[string]Value, fields []string) error {
	if len(m) != len(fields) {
		return fmt.Errorf("draft: %s has %d fields, want %d", at, len(m), len(fields))
	}
	for _, f := range fields {
		v, ok := m[f]
		if !ok {
			return fmt.Errorf("draft: %s.%s is missing", at, f)
		}
		if err := checkValue(at+"."+f, v); err != nil {
			return err
		}
	}
	return nil
}

func checkValue(at string, v Value) error {
	switch {
	case !slices.Contains(Presences, v.Presence):
		return fmt.Errorf("draft: %s.presence %q", at, v.Presence)
	case !slices.Contains(Confidences, v.Confidence):
		return fmt.Errorf("draft: %s.confidence %q", at, v.Confidence)
	case v.Presence == "missing" && v.Text != nil:
		return fmt.Errorf("draft: %s is missing but has text", at)
	case v.Presence != "missing" && v.Text == nil:
		return fmt.Errorf("draft: %s has no text but presence %q", at, v.Presence)
	}
	return nil
}

// Path is a correctable location: "header.invoice_total", "lines[3].color",
// "charges[0].amount", "charges[0].kind", "document.kind".
type Path struct {
	Section string // document | supplier | header | lines | charges
	Index   int    // lines and charges
	Field   string
}

func (p Path) String() string {
	if p.Section == "lines" || p.Section == "charges" {
		return fmt.Sprintf("%s[%d].%s", p.Section, p.Index, p.Field)
	}
	return p.Section + "." + p.Field
}

// ParsePath validates a path against the schema. Index may equal the
// current length of lines or charges, which appends a new entry (manual
// entry); anything beyond is refused.
func ParsePath(s string, d Draft) (Path, error) {
	bad := fmt.Errorf("unknown field %q", s)
	sec, field, ok := strings.Cut(s, ".")
	if !ok {
		return Path{}, bad
	}
	p := Path{Section: sec, Field: field}
	if name, idx, isIdx := strings.Cut(sec, "["); isIdx {
		n, err := strconv.Atoi(strings.TrimSuffix(idx, "]"))
		if err != nil || !strings.HasSuffix(idx, "]") || n < 0 {
			return Path{}, bad
		}
		p.Section, p.Index = name, n
		limit := map[string]int{"lines": len(d.Lines), "charges": len(d.Charges)}
		if l, ok := limit[name]; !ok || n > l {
			return Path{}, bad
		}
	}
	switch p.Section {
	case "document":
		if field == "kind" || field == "title_as_printed" {
			return p, nil
		}
	case "supplier":
		if slices.Contains(SupplierFields, field) {
			return p, nil
		}
	case "header":
		if slices.Contains(HeaderFields, field) {
			return p, nil
		}
	case "lines":
		if strings.Contains(s, "[") && slices.Contains(LineFields, field) {
			return p, nil
		}
	case "charges":
		if strings.Contains(s, "[") && (field == "kind" || field == "label_as_printed" || field == "amount") {
			return p, nil
		}
	}
	return Path{}, bad
}

// Get returns the current value at a path ("" when missing).
func (d Draft) Get(p Path) string {
	switch p.Section {
	case "document":
		if p.Field == "kind" {
			return d.Document.Kind
		}
		return d.Document.TitleAsPrinted.String()
	case "supplier":
		return d.Supplier[p.Field].String()
	case "header":
		return d.Header[p.Field].String()
	case "lines":
		if p.Index < len(d.Lines) {
			return d.Lines[p.Index][p.Field].String()
		}
	case "charges":
		if p.Index < len(d.Charges) {
			c := d.Charges[p.Index]
			switch p.Field {
			case "kind":
				return c.Kind
			case "label_as_printed":
				return c.LabelAsPrinted.String()
			case "amount":
				return c.Amount.String()
			}
		}
	}
	return ""
}

// corrected is a reviewer-entered value: explicit (read from the document
// by a person), no model evidence.
func corrected(v *string) Value {
	if v == nil || strings.TrimSpace(*v) == "" {
		return Missing()
	}
	t := strings.TrimSpace(*v)
	return Value{Text: &t, Presence: "explicit", Confidence: "high"}
}

// Set applies one correction. Enumerated fields (document.kind,
// charges[i].kind) must take an allowed value.
func (d *Draft) Set(p Path, v *string) error {
	switch p.Section {
	case "document":
		if p.Field == "kind" {
			if v == nil || !slices.Contains(DocumentKinds, *v) {
				return fmt.Errorf("document kind must be one of %s", strings.Join(DocumentKinds, ", "))
			}
			d.Document.Kind = *v
			return nil
		}
		d.Document.TitleAsPrinted = corrected(v)
	case "supplier":
		d.Supplier[p.Field] = corrected(v)
	case "header":
		d.Header[p.Field] = corrected(v)
	case "lines":
		if p.Index == len(d.Lines) {
			d.Lines = append(d.Lines, newLine())
		}
		d.Lines[p.Index][p.Field] = corrected(v)
	case "charges":
		if p.Index == len(d.Charges) {
			d.Charges = append(d.Charges, Charge{Kind: "other", LabelAsPrinted: Missing(), Amount: Missing()})
		}
		c := &d.Charges[p.Index]
		switch p.Field {
		case "kind":
			if v == nil || !slices.Contains(ChargeKinds, *v) {
				return fmt.Errorf("charge kind must be one of %s", strings.Join(ChargeKinds, ", "))
			}
			c.Kind = *v
		case "label_as_printed":
			c.LabelAsPrinted = corrected(v)
		case "amount":
			c.Amount = corrected(v)
		}
	default:
		return fmt.Errorf("unknown section %q", p.Section)
	}
	return nil
}

// Correction is a stored edit to replay.
type Correction struct {
	Path     string
	NewValue *string
}

// Apply replays corrections in order over a draft, giving the effective
// draft a reviewer sees. Corrected paths are returned for highlighting.
func Apply(d Draft, cs []Correction) (Draft, map[string]bool, error) {
	// Deep copy so the stored draft is never mutated.
	b, _ := json.Marshal(d)
	var out Draft
	if err := json.Unmarshal(b, &out); err != nil {
		return d, nil, err
	}
	changed := map[string]bool{}
	for _, c := range cs {
		p, err := ParsePath(c.Path, out)
		if err != nil {
			return out, nil, fmt.Errorf("replaying correction %s: %w", c.Path, err)
		}
		if err := out.Set(p, c.NewValue); err != nil {
			return out, nil, err
		}
		changed[p.String()] = true
	}
	return out, changed, nil
}

// Schema is the JSON Schema for the model's output, built from the field
// lists so the two cannot drift. Every object is closed and every property
// required (the model writes presence "missing" instead of omitting).
func Schema() map[string]any {
	value := map[string]any{
		"type": "object", "additionalProperties": false,
		"required": []any{"text", "presence", "page", "evidence", "confidence"},
		"properties": map[string]any{
			"text":       map[string]any{"type": []any{"string", "null"}, "description": "Exactly as printed; null when missing"},
			"presence":   enum(Presences),
			"page":       map[string]any{"type": []any{"integer", "null"}, "description": "1-based page the value is printed on"},
			"evidence":   map[string]any{"type": []any{"string", "null"}, "description": "Short verbatim snippet the value was read from"},
			"confidence": enum(Confidences),
		},
	}
	ref := map[string]any{"$ref": "#/$defs/Value"}
	object := func(fields []string) map[string]any {
		props := map[string]any{}
		req := []any{}
		for _, f := range fields {
			props[f] = ref
			req = append(req, f)
		}
		return map[string]any{"type": "object", "additionalProperties": false, "required": req, "properties": props}
	}
	return map[string]any{
		"$defs": map[string]any{"Value": value},
		"type":  "object", "additionalProperties": false,
		"required": []any{"document", "supplier", "header", "lines", "charges", "notes"},
		"properties": map[string]any{
			"document": map[string]any{"type": "object", "additionalProperties": false,
				"required":   []any{"kind", "title_as_printed", "page_count"},
				"properties": map[string]any{"kind": enum(DocumentKinds), "title_as_printed": ref, "page_count": map[string]any{"type": "integer"}}},
			"supplier": object(SupplierFields),
			"header":   object(HeaderFields),
			"lines":    map[string]any{"type": "array", "items": object(LineFields)},
			"charges": map[string]any{"type": "array", "items": map[string]any{"type": "object", "additionalProperties": false,
				"required":   []any{"kind", "label_as_printed", "amount"},
				"properties": map[string]any{"kind": enum(ChargeKinds), "label_as_printed": ref, "amount": ref}}},
			"notes": map[string]any{"type": "array", "items": map[string]any{"type": "string"},
				"description": "Anomalies noticed, stated plainly, e.g. a SKU whose colour code disagrees with the colour column"},
		},
	}
}

func enum(vals []string) map[string]any {
	e := make([]any, len(vals))
	for i, v := range vals {
		e[i] = v
	}
	return map[string]any{"type": "string", "enum": e}
}
