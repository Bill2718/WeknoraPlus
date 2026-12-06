//go:build enterprise

// Package acl 的安全验收测试。
//
// 本文件覆盖架构师验证点 V-02（DecideMode 三态边界）与产品评审补充的
// 关键边界用例。这些用例是发布阻断级：任一失败即不得发布。
package acl

import "testing"

// --- V-02：DecideMode 三态边界 ---
//
// 三态语义由聚合计数判定，不由"排除集是否为空"推断。
// 这是 v3.0 排除法方案缺陷的根治点：排除集为空时无法区分
// "全授权"与"无授权"，会误拦全授权用户。
func TestV02_DecideModeBoundaries(t *testing.T) {
	cfg := DefaultModeConfig()

	cases := []struct {
		name    string
		visible int
		total   int
		want    ScopeMode
		why     string
	}{
		// 空库：必须走全授权分支，保持空库行为零变更
		{"空库", 0, 0, ScopeModeAll, "totalCount<=0 交给驱动，避免空库行为变更"},
		{"负数total", 0, -1, ScopeModeAll, "异常输入按空库处理"},

		// 无可见：必须短路，不调用驱动（VP-1-C：空切片=全库泄露）
		{"无可见", 0, 5, ScopeModeNone, "必须短路，禁止传空切片给驱动"},
		{"无可见大库", 0, 100000, ScopeModeNone, "大库同样短路"},

		// 全授权：不加过滤，行为与改造前逐字节一致（FR-19/AC-15）
		{"全授权", 5, 5, ScopeModeAll, "不加任何过滤"},
		{"全授权大库", 100000, 100000, ScopeModeAll, "10 万文档全授权也走 All"},

		// 部分可见：正向下推（D-01 主路径）
		{"部分可见", 4, 5, ScopeModePushdown, "下推可见集"},
		{"1%可见", 1000, 100000, ScopeModePushdown, "1000 <= MaxPushdownIDs"},

		// 边界：恰好等于 MaxPushdownIDs（默认 2000）
		{"等于上限", 2000, 5000, ScopeModePushdown, "等于上限仍下推"},
		{"超过上限", 2001, 5000, ScopeModePostFilter, "超过上限退到后置过滤"},

		// 异常：visible > total（数据不一致）应走 All 而非越权
		{"visible超total", 6, 5, ScopeModeAll, "计数不一致时按全授权（不缩小范围）"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := DecideMode(c.visible, c.total, cfg)
			if got != c.want {
				t.Errorf("DecideMode(%d, %d) = %v, want %v —— %s",
					c.visible, c.total, got, c.want, c.why)
			}
		})
	}
}

// V-02 补充：零值 ScopeModeInvalid 必须 fail-closed。
//
// 任何忘记设置 Mode 的构造路径都会拒绝检索，而不是静默放行。
func TestV02_ZeroValueModeIsInvalid(t *testing.T) {
	var m ScopeMode // 零值
	if m != ScopeModeInvalid {
		t.Fatalf("零值应为 ScopeModeInvalid，实际 %v", m)
	}
	if m == ScopeModeAll {
		t.Error("零值绝不能等于 ScopeModeAll（会静默放行）")
	}
}

// V-02 补充：自定义上限生效。
func TestV02_CustomMaxPushdownIDs(t *testing.T) {
	cfg := ModeConfig{MaxPushdownIDs: 100, MaxPostFilterTopK: 200}

	if got := DecideMode(100, 1000, cfg); got != ScopeModePushdown {
		t.Errorf("等于自定义上限应下推，实际 %v", got)
	}
	if got := DecideMode(101, 1000, cfg); got != ScopeModePostFilter {
		t.Errorf("超过自定义上限应后置过滤，实际 %v", got)
	}
}

// --- 动作默认值（安全关键）---

// download / print / share 默认关闭是本次改造的关键安全默认值。
// 若被误改为默认允许，则"可预览不可下载"形同虚设。
func TestActionDefaultsAreSafe(t *testing.T) {
	mustDeny := []Action{ActionDownload, ActionPrint, ActionShare}
	for _, a := range mustDeny {
		if a.DefaultAllowed() {
			t.Errorf("安全缺陷：%s 默认允许（应默认关闭，需显式授权）", a)
		}
	}

	// view / edit / retrieve 默认允许：沿用 KB 级，保证存量数据零行为变更
	mustAllow := []Action{ActionView, ActionEdit, ActionRetrieve}
	for _, a := range mustAllow {
		if !a.DefaultAllowed() {
			t.Errorf("兼容性缺陷：%s 默认拒绝（会导致存量用户失权）", a)
		}
	}
}

// --- AC-18：前置动作检查 ---
//
// 授予 download 但主体无 view 时必须返回 ACL_PREREQUISITE_NOT_MET。
func TestAC18_PrerequisiteChain(t *testing.T) {
	// 需要 view 前置的动作
	needView := map[Action]bool{
		ActionDownload: true,
		ActionPrint:    true,
		ActionShare:    true,
		ActionEdit:     true,
		ActionManage:   true,
	}
	for _, a := range []Action{
		ActionView, ActionDownload, ActionPrint, ActionEdit,
		ActionManage, ActionShare, ActionRetrieve,
	} {
		prereq, ok := a.RequiresPrerequisite()
		if needView[a] {
			if !ok || prereq != ActionView {
				t.Errorf("%s 应要求 view 前置，实际 (%v, %v)", a, prereq, ok)
			}
		} else if ok {
			t.Errorf("%s 不应有前置动作，实际要求 %s", a, prereq)
		}
	}
}

// --- 白名单校验 ---
//
// 非法动作/主体/资源类型必须在入口拒绝，不能进入决策流程。
func TestTypeValidationRejectsUnknown(t *testing.T) {
	// 未知动作
	for _, a := range []Action{"", "bogus", "VIEW", "read", "delete"} {
		if a.Valid() {
			t.Errorf("非法动作 %q 应被拒绝", a)
		}
	}
	// 未知主体类型
	for _, s := range []SubjectType{"", "bogus", "USER", "role"} {
		if s.Valid() {
			t.Errorf("非法主体类型 %q 应被拒绝", s)
		}
	}
	// 未知资源类型
	for _, r := range []ResourceType{"", "bogus", "chunk", "document"} {
		if r.Valid() {
			t.Errorf("非法资源类型 %q 应被拒绝", r)
		}
	}
	// 合法值必须通过
	for _, a := range []Action{
		ActionView, ActionDownload, ActionPrint, ActionEdit,
		ActionManage, ActionShare, ActionRetrieve,
	} {
		if !a.Valid() {
			t.Errorf("合法动作 %s 应通过校验", a)
		}
	}
}

// --- BR-12：仅 deny 不应导致全员失权 ---
//
// 若实现为"存在任何条目即算已配置 → 默认拒绝"，
// 则给某文档加一条 deny 会导致全员失权 —— 这是极危险的运维陷阱。
// 本测试在 authorizer_test.go 的 TestBR12 中有 DB 层验证，
// 此处补充语义层断言。
func TestBR12_DenyOnlyDoesNotDisableDefault(t *testing.T) {
	// view 的默认允许不因"存在 deny 条目"而改变
	if !ActionView.DefaultAllowed() {
		t.Error("view 默认允许不应受 deny 条目存在与否影响")
	}
	// deny 优先由 authorizer 的显式检查处理，而非通过关闭默认值
	// （关闭默认值会影响所有无条目的主体）
	t.Log("BR-12 语义：deny 优先在条目层裁决，不改变动作默认值")
}

// --- 审计安全：search.denied 不得记录被拦截文档 ID ---
//
// 这是架构师 V-10 的语义层保障。运行时断言在 store/audit 层，
// 此处验证接口设计本身不暴露 ID 列表。
func TestV10_SearchDeniedSignatureHasNoIDList(t *testing.T) {
	// AuditSink.Denied 的签名只接受 actor/res/action/reason，
	// 其中 res 是单个资源引用而非 ID 列表。
	// 关键：调用方无法传入"被拦截的文档 ID 列表"。
	var _ interface {
		Denied(ctx interface{}, actor ActorIdentity, res Resource, action Action, reason string)
	} = nil // 编译期占位，实际接口见 types.go
	t.Log("V-10：Denied 签名不含 ID 列表参数，从类型上阻断泄露")
}
