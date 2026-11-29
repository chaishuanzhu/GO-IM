package push

import (
	"context"

	"github.com/im/api/proto"
)

// OfflineStore 与 gateway.OfflineStore 同形，避免 push → gateway 循环依赖。
type OfflineStore interface {
	StoreOffline(ctx context.Context, uid string, msg *proto.Message)
	DrainOffline(ctx context.Context, uid string) []*proto.Message
}

// HookedOffline 在 StoreOffline 后触发推送入队。
type HookedOffline struct {
	Inner     OfflineStore
	Publisher *Publisher
}

// StoreOffline 先落库再通知。
func (h *HookedOffline) StoreOffline(ctx context.Context, uid string, msg *proto.Message) {
	h.Inner.StoreOffline(ctx, uid, msg)
	if h.Publisher != nil {
		h.Publisher.NotifyOffline(ctx, uid, msg)
	}
}

// DrainOffline 委托。
func (h *HookedOffline) DrainOffline(ctx context.Context, uid string) []*proto.Message {
	return h.Inner.DrainOffline(ctx, uid)
}

// UserNicknames 用 UserStore 查昵称（可注入）。
type UserNicknames struct {
	Get func(ctx context.Context, uid string) (nickname string, err error)
}

// Nickname 实现 NicknameLookup。
func (u UserNicknames) Nickname(ctx context.Context, uid string) string {
	if u.Get == nil || uid == "" {
		return uid
	}
	n, err := u.Get(ctx, uid)
	if err != nil || n == "" {
		return uid
	}
	return n
}
