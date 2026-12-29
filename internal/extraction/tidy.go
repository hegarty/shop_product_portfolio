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

// TidyColours removes the quantity from colour values that end with it
// ("Black 80" on a line of 80 becomes "Black"). Only a trailing number equal
// to the line's quantity is removed, so a colour that really contains a
// number ("Grey 2" on a line of 10) is left alone. Fields the reviewer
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
		m := colourQty.FindStringSubmatch(strings.TrimSpace(*c.Text))
		if m == nil {
			continue
		}
		n, ok1 := ParseQuantity(m[2])
		q, ok2 := ParseQuantity(l["quantity"].String())
		if !ok1 || !ok2 || n.Cmp(q) != 0 {
			continue
		}
		cp := make(map[string]Value, len(l))
		for k, v := range l {
			cp[k] = v
		}
		name := strings.TrimSpace(m[1])
		c.Text = &name
		cp["color"] = c
		lines[i] = cp
		tidied[path] = *l["color"].Text
	}
	d.Lines = lines
	return d, tidied
}
