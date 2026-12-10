package push

import (
	"context"
	"log"
	"strconv"
	"time"
)

// Dispatcher 消费推送队列并调用厂商 Sender。
type Dispatcher struct {
	Queue      Queue
	Tokens     TokenStore
	Senders    map[string]Sender
	Debounce   *Debouncer
	RatePerMin int // 每 uid 每分钟上限，0 = 60
}

// Start 在后台循环消费，直到 ctx 取消。
func (d *Dispatcher) Start(ctx context.Context) {
	if d == nil || d.Queue == nil {
		return
	}
	go d.loop(ctx)
}

func (d *Dispatcher) loop(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		batch, err := d.Queue.Next(ctx, 2*time.Second)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("[push] queue next: %v", err)
			time.Sleep(time.Second)
			continue
		}
		for _, qe := range batch {
			d.handle(ctx, qe)
			_ = d.Queue.Ack(ctx, qe)
		}
	}
}

func (d *Dispatcher) handle(ctx context.Context, qe queuedEvent) {
	e := qe.Event
	if e.UID == "" {
		return
	}
	if d.Debounce != nil && !d.Debounce.Allow(ctx, e.UID, e.Conv) {
		return
	}
	if d.Debounce != nil && !d.Debounce.AllowRate(ctx, e.UID, d.RatePerMin) {
		return
	}
	tokens, err := d.Tokens.List(ctx, e.UID)
	if err != nil {
		log.Printf("[push] list tokens uid=%s: %v", e.UID, err)
		return
	}
	if len(tokens) == 0 {
		return
	}
	n := Notification{
		Title: e.Title,
		Body:  e.Preview,
		// FCM data 禁止保留键 from / message_type / google.* / gcm.*。
		Data: map[string]string{
			"conversation_id": e.Conv,
			"msg_id":          strconv.FormatInt(e.MsgID, 10),
			"from_uid":        e.From,
			"chat_type":       strconv.FormatInt(int64(e.ChatType), 10),
		},
	}
	for _, t := range tokens {
		sender := d.Senders[t.Provider]
		if sender == nil {
			continue
		}
		res := sender.Send(ctx, t.Token, n)
		if res.Unregistered {
			_ = d.Tokens.DeleteToken(ctx, e.UID, t.Token)
			log.Printf("[push] dropped unregistered token uid=%s device=%s provider=%s err=%v", e.UID, t.DeviceID, t.Provider, res.Err)
			continue
		}
		if res.Err != nil {
			log.Printf("[push] send uid=%s device=%s provider=%s: %v", e.UID, t.DeviceID, t.Provider, res.Err)
			continue
		}
		log.Printf("[push] sent uid=%s device=%s provider=%s msg=%d", e.UID, t.DeviceID, t.Provider, e.MsgID)
	}
}
