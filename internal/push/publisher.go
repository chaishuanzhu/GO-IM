package push

import (
	"context"
	"log"
	"time"

	"github.com/im/api/proto"
	"github.com/redis/go-redis/v9"
)

// ForegroundChecker 查询用户是否有设备在前台（有则跳过系统推送）。
// 与「是否有长连接」解耦：后台挂起但 socket 仍活着时也应推送。
type ForegroundChecker interface {
	Foreground(ctx context.Context, uids []string) map[string]bool
}

// NicknameLookup 推送标题用昵称。
type NicknameLookup interface {
	Nickname(ctx context.Context, uid string) string
}

// Publisher 在消息需提醒且用户不在前台时非阻塞入队。
type Publisher struct {
	Queue       Queue
	Foreground  ForegroundChecker
	Nicknames   NicknameLookup
	IncludeBody bool
	enabled     bool
}

// NewPublisher 创建发布器；queue 为 nil 时为 no-op。
func NewPublisher(q Queue, fg ForegroundChecker, nicks NicknameLookup, includeBody bool) *Publisher {
	return &Publisher{Queue: q, Foreground: fg, Nicknames: nicks, IncludeBody: includeBody, enabled: q != nil}
}

// NotifyOffline 在 StoreOffline / 在线但后台投递后调用；热路径不阻塞。
func (p *Publisher) NotifyOffline(ctx context.Context, uid string, msg *proto.Message) {
	if p == nil || !p.enabled || !ShouldNotify(msg) {
		return
	}
	if p.Foreground != nil {
		if fg := p.Foreground.Foreground(ctx, []string{uid}); fg[uid] {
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
