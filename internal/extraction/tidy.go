package extraction

import (
	"fmt"
	"regexp"
	"strings"
)

// colourQty is a colour followed by a number, e.g. "Black 80", "Silver, 50"
// or "BLACK-80pcs": supplier sheets often put the quantity in the colour
// cell.
var colourQty = regexp.MustCompile(`(?i)^(.*?\S)[\s,;:/x×-]*\b(\d+(?:\.0+)?)\s*(?:pcs?|pieces?|units?|sets?)?$`)

// colourNote is a color followed by a note in brackets, e.g. "Black (black
// pedal)".
var colourNote = regexp.MustCompile(`^(.*?\S)\s*[(\[]([^()\[\]]*)[)\]]$`)

// TidyColours reads a color cell as the color alone: the quantity is
// removed when the value ends with it ("Black 80" on a line of 80 becomes
// "Black"), and a bracketed note that repeats the color is dropped ("Black
// (black pedal)" becomes "Black"). Only a trailing number equal to the
// line's quantity is removed, so a color that really contains a number
// ("Grey 2" on a line of 10) is left alone, as is a note that adds
// something ("Black (matte)"). Fields the reviewer
// corrected (skip) are never touched. It returns the draft and, per path,
// the value as printed.
func TidyColours(d Draft, skip func(path string) bool) (Draft, map[string]string) {
	tidied := map[string]string{}
	lines := make([]map[string]Value, len(d.Lines))
	for i, l := range d.Lines {
		lines[i] = l
		path := fmt.Sprintf("lines[%d].color", i)
		c := l["color"]
		if c.Text == nil || (skip != nil && skip(path)) {
			continue
		}
		name, changed := strings.TrimSpace(*c.Text), false
		if m := colourQty.FindStringSubmatch(name); m != nil {
			n, ok1 := ParseQuantity(m[2])
			q, ok2 := ParseQuantity(l["quantity"].String())
			if ok1 && ok2 && n.Cmp(q) == 0 {
				name, changed = strings.TrimSpace(m[1]), true
			}
		}
		// "Black (black pedal)": a bracketed note that repeats the color
		// is dropped (owner request 2026-12-29). A note that doesn't
		// repeat it ("Black (matte)") is kept.
		if m := colourNote.FindStringSubmatch(name); m != nil && strings.Contains(strings.ToLower(m[2]), strings.ToLower(m[1])) {
			name, changed = strings.TrimSpace(m[1]), true
		}
		if !changed {
			continue
		}
		cp := make(map[string]Value, len(l))
		for k, v := range l {
			cp[k] = v
		}
		c.Text = &name
		cp["color"] = c
		lines[i] = cp
		tidied[path] = *l["color"].Text
	}
	d.Lines = lines
	return d, tidied
}

// placeholders are cells that print nothing: "/", "-", "N/A"…
var placeholders = map[string]bool{"/": true, "-": true, "--": true, "—": true, "–": true, "n/a": true, "na": true, "none": true, "nil": true, "null": true, "\\": true}

// IsPlaceholder reports whether a printed value is a placeholder for
// nothing ("/", "-", "N/A").
func IsPlaceholder(s string) bool { return placeholders[strings.ToLower(strings.TrimSpace(s))] }

// TidyPlaceholders reads placeholder cells as not printed (owner decision
// B18, 2026-12-29): a SKU column holding "/" has no SKU. It covers the
// supplier, header and line fields. Fields the reviewer corrected (skip)
// are never touched. It returns a new draft and, per path, the value as
// printed.
func TidyPlaceholders(d Draft, skip func(path string) bool) (Draft, map[string]string) {
	tidied := map[string]string{}
	section := func(prefix string, m map[string]Value) map[string]Value {
		var out map[string]Value
		for k, v := range m {
			path := prefix + k
			if v.Text == nil || !IsPlaceholder(*v.Text) || (skip != nil && skip(path)) {
				continue
			}
			if out == nil {
				out = make(map[string]Value, len(m))
				for k2, v2 := range m {
					out[k2] = v2
				}
			}
			tidied[path] = *v.Text
			out[k] = Missing()
		}
		if out == nil {
			return m
		}
		return out
	}
	d.Supplier = section("supplier.", d.Supplier)
	d.Header = section("header.", d.Header)
	lines := make([]map[string]Value, len(d.Lines))
	for i, l := range d.Lines {
		lines[i] = section(fmt.Sprintf("lines[%d].", i), l)
	}
	d.Lines = lines
	return d, tidied
}
