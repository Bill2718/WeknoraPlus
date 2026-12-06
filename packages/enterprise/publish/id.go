//go:build enterprise

package publish

import "github.com/google/uuid"

// newUUID 生成版本 ID（复用上游已引入的 google/uuid）。
func newUUID() string { return uuid.NewString() }
