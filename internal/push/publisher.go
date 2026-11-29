package push

import (
	"context"
	"log"
	"time"

	"github.com/im/api/proto"
	"github.com/redis/go-redis/v9"
)

// OnlineChecker 集群在线查询（任一台网关有连接则跳过推送）。
type OnlineChecker interface {
	Online(ctx context.Context, uids []string) map[string]bool
}

// NicknameLookup 推送标题用昵称。
type NicknameLookup interface {
	Nickname(ctx context.Context, uid string) string
}

// Publisher 在离线落库后非阻塞入队。
type Publisher struct {
	Queue       Queue
	Online      OnlineChecker
	Nicknames   NicknameLookup
	IncludeBody bool
	enabled     bool
}

// NewPublisher 创建发布器；queue 为 nil 时为 no-op。
func NewPublisher(q Queue, online OnlineChecker, nicks NicknameLookup, includeBody bool) *Publisher {
	return &Publisher{Queue: q, Online: online, Nicknames: nicks, IncludeBody: includeBody, enabled: q != nil}
}

// NotifyOffline 在 StoreOffline 之后调用；热路径不阻塞。
func (p *Publisher) NotifyOffline(ctx context.Context, uid string, msg *proto.Message) {
	if p == nil || !p.enabled || !ShouldNotify(msg) {
		return
	}
	if p.Online != nil {
		if on := p.Online.Online(ctx, []string{uid}); on[uid] {
			return
		}
	}
	title := msg.From
	if p.Nicknames != nil {
		if n := p.Nicknames.Nickname(ctx, msg.From); n != "" {
			title = n
		}
	}
	e := Event{
		UID:      uid,
		MsgID:    msg.MsgId,
		From:     msg.From,
		Conv:     ConversationKey(msg, uid),
		Preview:  PreviewFor(msg, p.IncludeBody),
		Title:    title,
		ChatType: msg.ChatType,
		Cmd:      msg.Cmd,
	}
	// 脱离调用方 cancel，短超时入队。
	go func() {
		c, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := p.Queue.Add(c, e); err != nil {
			log.Printf("[push] enqueue failed uid=%s msg=%d: %v", uid, e.MsgID, err)
		}
	}()
}

// Debouncer 同一 uid+conv 短窗内只放行一次实际发送（用最新文案）。
type Debouncer struct {
	rdb *redis.Client
	sec int
}

// NewDebouncer Redis SETNX；rdb 为 nil 时不做折叠。
func NewDebouncer(rdb *redis.Client, sec int) *Debouncer {
	if sec <= 0 {
		sec = 30
	}
	return &Debouncer{rdb: rdb, sec: sec}
}

// Allow 返回 true 表示本窗口内首次，应发送。
func (d *Debouncer) Allow(ctx context.Context, uid, conv string) bool {
	if d == nil || d.rdb == nil || uid == "" || conv == "" {
		return true
	}
	key := "im:push:debounce:" + uid + ":" + conv
	ok, err := d.rdb.SetNX(ctx, key, "1", time.Duration(d.sec)*time.Second).Result()
	if err != nil {
		return true
	}
	return ok
}

// AllowRate 每 uid 每分钟最多 limit 次；无 Redis 时放行。
func (d *Debouncer) AllowRate(ctx context.Context, uid string, limit int) bool {
	if d == nil || d.rdb == nil || uid == "" {
		return true
	}
	if limit <= 0 {
		limit = 60
	}
	key := "im:push:rate:" + uid
	n, err := d.rdb.Incr(ctx, key).Result()
	if err != nil {
		return true
	}
	if n == 1 {
		d.rdb.Expire(ctx, key, time.Minute)
	}
	return n <= int64(limit)
}
