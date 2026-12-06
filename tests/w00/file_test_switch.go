// Package router contains a W00-only switch overlaid into upstream tests.
package router

import (
	"context"
	"github.com/Tencent/WeKnora/internal/types"
)

var w00Restricted bool

func w00TestAllowed(ctx context.Context) bool {
	user, ok := types.UserIDFromContext(ctx)
	return ok && user == "authorized-user"
}

func w00TestProtected(path string) bool {
	if !w00Restricted {
		return false
	}
	switch path {
	case "local://1/private.txt", "local://10008/exports/img.jpg", "local://42/exports/chart.png", "local://7/exports/chart.png":
		return true
	}
	return false
}
