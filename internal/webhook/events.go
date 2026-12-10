package webhook

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/im/api/proto"
	"github.com/im/internal/gateway"
	"github.com/im/internal/moderation"
	"github.com/im/internal/repo"
)

// AppResolver 根据用户 UID 解析其所属应用 ID（支持 "sys:<app_id>"）。
// 返回空字符串表示无法解析，事件将被丢弃而不广播。
type AppResolver func(ctx context.Context, uid string) string

// NewUserAppResolver 基于 UserStore 构造带内存缓存的 UID → app_id 解析器。
// 用户所属应用创建后不可变，命中缓存后无数据库开销。
func NewUserAppResolver(users repo.UserStore) AppResolver {
	var cache sync.Map // uid -> appID
	return func(ctx context.Context, uid string) string {
		if uid == "" {
			return ""
		}
		if strings.HasPrefix(uid, "sys:") && len(uid) > 4 {
			return uid[4:]
		}
		if users == nil {
			return ""
		}
		if v, ok := cache.Load(uid); ok {
			return v.(string)
		}
		u, err := users.GetByUID(ctx, uid)
		if err != nil || u == nil || u.AppID == "" {
			return ""
		}
		cache.Store(uid, u.AppID)
		return u.AppID
	}
}

func resolveApp(ctx context.Context, fn AppResolver, uid string) string {
	if fn == nil {
		return ""
	}
	return fn(ctx, uid)
}

// MessageData 是 message.sent 的 data。
type MessageData struct {
	MsgID     int64  `json:"msg_id"`
	From      string `json:"from"`
	To        string `json:"to"`
	ChatType  int32  `json:"chat_type"`
	MsgType   int32  `json:"msg_type"`
	Content   string `json:"content"`
	Timestamp int64  `json:"timestamp"`
}

// MessageEvents 实现 gateway.MessageEvents。
type MessageEvents struct {
	P          *Publisher
	ResolveApp AppResolver
}

// MessageSent 实现 gateway.MessageEvents。
func (e MessageEvents) MessageSent(ctx context.Context, m *proto.Message) {
	appID := resolveApp(ctx, e.ResolveApp, m.From)
	e.P.Publish(appID, EventMessageSent, MessageData{
		MsgID: m.MsgId, From: m.From, To: m.To, ChatType: m.ChatType,
		MsgType: m.MsgType, Content: m.Content, Timestamp: m.Timestamp,
	})
}

// MessageRecalled 实现 gateway.MessageEvents。
func (e MessageEvents) MessageRecalled(ctx context.Context, msgID int64, by, peer string, chatType int32) {
	appID := resolveApp(ctx, e.ResolveApp, by)
	e.P.Publish(appID, EventMessageRecalled, map[string]any{"msg_id": msgID, "by": by, "to": peer, "chat_type": chatType})
}

// groupStore 在成员变化成功后发布群事件；客户端、管理接口和服务端 API 的改动都经过它。
type groupStore struct {
	gateway.GroupStore
	p          *Publisher
	resolveApp AppResolver
}

// WrapGroupStore 返回发布群事件的 GroupStore。
func WrapGroupStore(inner gateway.GroupStore, p *Publisher, resolve AppResolver) gateway.GroupStore {
	return &groupStore{GroupStore: inner, p: p, resolveApp: resolve}
}

func (s *groupStore) joined(ctx context.Context, groupID, uid string) {
	s.p.Publish(resolveApp(ctx, s.resolveApp, uid), EventGroupMemberJoined, map[string]string{"group_id": groupID, "uid": uid})
}

func (s *groupStore) Create(ctx context.Context, name, ownerUID string, members []string) (*gateway.Group, error) {
	g, err := s.GroupStore.Create(ctx, name, ownerUID, members)
	if err == nil {
		for uid := range g.Members {
			s.joined(ctx, g.ID, uid)
		}
	}
	return g, err
}

func (s *groupStore) CreateChatroom(ctx context.Context, name, ownerUID string, members []string) (*gateway.Group, error) {
	g, err := s.GroupStore.CreateChatroom(ctx, name, ownerUID, members)
	if err == nil {
		for uid := range g.Members {
			s.joined(ctx, g.ID, uid)
		}
	}
	return g, err
}

func (s *groupStore) AddMember(ctx context.Context, groupID, uid string) error {
	err := s.GroupStore.AddMember(ctx, groupID, uid)
	if err == nil {
		s.joined(ctx, groupID, uid)
	}
	return err
}

// RemoveMember 发布 group.member_left；最后一人离开导致群被删除时再发 group.dismissed。
func (s *groupStore) RemoveMember(ctx context.Context, groupID, uid string) error {
	err := s.GroupStore.RemoveMember(ctx, groupID, uid)
	if err != nil {
		return err
	}
	appID := resolveApp(ctx, s.resolveApp, uid)
	s.p.Publish(appID, EventGroupMemberLeft, map[string]string{"group_id": groupID, "uid": uid})
	if _, gerr := s.GroupStore.Get(ctx, groupID); errors.Is(gerr, gateway.ErrGroupNotFound) {
		s.p.Publish(appID, EventGroupDismissed, map[string]string{"group_id": groupID})
	}
	return nil
}

// PresenceHook 返回 Hub 上线 / 下线回调：用户在本网关首个连接建立时发 user.online，最后一个断开时发 user.offline。
// 多网关时同一用户可能在不同网关各触发一次，接收方应以最新状态为准。
func PresenceHook(p *Publisher, clients gateway.ClientRegistry, resolve AppResolver) func(uid string) {
	return func(uid string) {
		ctx := context.Background()
		typ := EventUserOffline
		if clients.IsOnline(ctx, uid) {
			typ = EventUserOnline
		}
		p.Publish(resolveApp(ctx, resolve, uid), typ, map[string]string{"uid": uid})
	}
}

// ReportHook 返回 moderation.Service.OnReport 回调。
func ReportHook(p *Publisher, resolve AppResolver) func(context.Context, moderation.Report) {
	return func(ctx context.Context, r moderation.Report) {
		p.Publish(resolveApp(ctx, resolve, r.ReporterUID), EventReportCreated, r)
	}
}
