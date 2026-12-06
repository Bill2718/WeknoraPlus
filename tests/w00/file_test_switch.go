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
	return w00Restricted && path == "local://1/private.txt"
}
