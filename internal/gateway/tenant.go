package gateway

import (
	"context"
	"strings"
	"sync"

	"github.com/im/internal/repo"
)

// tenantGuard 基于轻量内存缓存（uid -> app_id）实现跨应用（多租户）操作拦截。
// 用户所属 app_id 创建后不可变，命中缓存后零 SQL 开销；无 userStore（开发/单测模式）时自动放行。
type tenantGuard struct {
	users repo.UserStore
	cache sync.Map // uid -> appID
}

func newTenantGuard(users repo.UserStore) *tenantGuard {
	return &tenantGuard{users: users}
}

func (g *tenantGuard) appOf(ctx context.Context, uid string) string {
	if g == nil || g.users == nil || uid == "" {
		return ""
	}
	if strings.HasPrefix(uid, "sys:") && len(uid) > 4 {
		return uid[4:]
	}
	if v, ok := g.cache.Load(uid); ok {
		return v.(string)
	}
	u, err := g.users.GetByUID(ctx, uid)
	if err != nil || u == nil || u.AppID == "" {
		return ""
	}
	g.cache.Store(uid, u.AppID)
	return u.AppID
}

// SameApp 判断两个 UID 是否属于同一应用；若任一方无法解析出 app_id（如无 MySQL 或用户不存在）则返回 true 交由后续逻辑处理。
func (g *tenantGuard) SameApp(ctx context.Context, uidA, uidB string) bool {
	if g == nil || g.users == nil || uidA == "" || uidB == "" || uidA == uidB {
		return true
	}
	appA := g.appOf(ctx, uidA)
	appB := g.appOf(ctx, uidB)
	if appA == "" || appB == "" {
		return true
	}
	return appA == appB
}
