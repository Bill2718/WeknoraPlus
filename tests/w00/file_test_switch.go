// Package router contains a W00-only switch overlaid into upstream tests.
package router

var w00Restricted bool

func w00TestProtected(path string) bool {
	return w00Restricted && path == "local://1/private.txt"
}
