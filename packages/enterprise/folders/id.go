//go:build enterprise

package folders

import "github.com/google/uuid"

// newUUID 生成文件夹 ID。
//
// 复用上游已引入的 google/uuid，不新增依赖。
func newUUID() string { return uuid.NewString() }
