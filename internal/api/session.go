package api

import (
	"context"
	"slices"
	"sort"

	"github.com/hegarty/shop_product_portfolio/internal/auth"
)

// GetSession returns the signed-in operator, their roles as of sign-in, the
// permissions those roles give, when the session ends and its CSRF token
// (sent as X-CSRF-Token on writes). Unknown roles are left out, as they
// grant nothing.
func (h handlers) GetSession(ctx context.Context, _ GetSessionRequestObject) (GetSessionResponseObject, error) {
	sess := session(ctx)
	roles := []string{}
	perms := []string{}
	for _, r := range sess.Operator.Roles {
		ps, ok := auth.Roles[r]
		if !ok || slices.Contains(roles, r) {
			continue
		}
		roles = append(roles, r)
		for _, p := range ps {
			if !slices.Contains(perms, string(p)) {
				perms = append(perms, string(p))
			}
		}
	}
	sort.Strings(roles)
	sort.Strings(perms)
	out := GetSession200JSONResponse{
		Operator:    Operator{Id: sess.Operator.ID, Name: sess.Operator.Name},
		Roles:       roles,
		Permissions: perms,
		CsrfToken:   sess.CSRF,
	}
	if !sess.Expires.IsZero() {
		t := sess.Expires.UTC()
		out.ExpiresAt = &t
	}
	return out, nil
}
