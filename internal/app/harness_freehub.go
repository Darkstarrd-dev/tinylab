// harness_freehub.go — app 层为 internal/harness 提供的 FreeHub 就绪视图
// 实现。桥接 jethub.Manager 的只读查询面。
//
// ⚠️ 就绪查询只读：绝不触发登录/浏览器（浏览器只由用户在 Free Hub 面板
// 明确操作时打开）。
package app

import (
	"strings"

	"github.com/tinylab/tinylab/internal/jethub"
)

// freeHubView 是 harness.FreeHubView 的 app 实现（nil 依赖安全：manager
// 未接线时查询返回未就绪）。
type freeHubView struct {
	jethubMgr *jethub.Manager
}

// newFreeHubView 组装视图；参数可空。
func newFreeHubView(jm *jethub.Manager) *freeHubView {
	if jm == nil {
		return nil
	}
	return &freeHubView{jethubMgr: jm}
}

// JethubReady 报告 jethub Provider 可否调用：manager 已接线且该产品有
// 至少一个账号。只读查询，绝不触发登录/浏览器。
func (v *freeHubView) JethubReady(providerID string) (bool, string) {
	if v.jethubMgr == nil {
		return false, "jet hub is not wired"
	}
	product := strings.TrimPrefix(providerID, "jethub-")
	if product == "" || product == providerID {
		// 非 jethub- 前缀 ID：尝试按原样查询（桥接 ID 约定之外的容错）。
		product = providerID
	}
	if v.jethubMgr.AccountCount(product) == 0 {
		return false, "jet hub product " + product + " has no accounts (add one in the Free Hub panel)"
	}
	return true, ""
}
