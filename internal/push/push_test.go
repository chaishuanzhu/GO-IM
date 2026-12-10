package push

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/im/api/proto"
)

func TestShouldNotify(t *testing.T) {
	if ShouldNotify(nil) {
		t.Fatal("nil")
	}
	if !ShouldNotify(&proto.Message{Cmd: proto.CmdChat}) {
		t.Fatal("chat")
	}
	if !ShouldNotify(&proto.Message{Cmd: proto.CmdFile}) {
		t.Fatal("file")
	}
	if ShouldNotify(&proto.Message{Cmd: proto.CmdSignal}) {
		t.Fatal("signal")
	}
	if ShouldNotify(&proto.Message{Cmd: proto.CmdTyping}) {
		t.Fatal("typing")
	}
	if ShouldNotify(&proto.Message{Cmd: proto.CmdHeartbeat}) {
		t.Fatal("heartbeat")
	}
}

func TestPreviewAndConv(t *testing.T) {
	m := &proto.Message{Cmd: proto.CmdChat, From: "a", To: "b", MsgType: proto.MsgTypeText, Content: "hello"}
	if PreviewFor(m, false) != "发来一条新消息" {
		t.Fatalf("preview: %q", PreviewFor(m, false))
	}
	if PreviewFor(m, true) != "hello" {
		t.Fatalf("body: %q", PreviewFor(m, true))
	}
	img := &proto.Message{Cmd: proto.CmdChat, MsgType: proto.MsgTypeImage}
	if PreviewFor(img, true) != "[图片]" {
		t.Fatal("image")
	}
	if ConversationKey(m, "b") != "a" {
		t.Fatalf("dm conv: %q", ConversationKey(m, "b"))
	}
	g := &proto.Message{ChatType: proto.ChatTypeGroup, To: "g_1", From: "a"}
	if ConversationKey(g, "b") != "g_1" {
		t.Fatal("group")
	}
}

func TestNormalizeProvider(t *testing.T) {
	p, plat, ok := NormalizeProvider("FCM", "android")
	if !ok || p != ProviderFCM || plat != "android" {
		t.Fatalf("got %s %s %v", p, plat, ok)
	}
	_, _, ok = NormalizeProvider("apns", "android")
	if ok {
		t.Fatal("apns+android")
	}
	p, plat, ok = NormalizeProvider("apns", "")
	if !ok || plat != "ios" {
		t.Fatalf("infer ios: %s %v", plat, ok)
	}
}

func TestMemoryTokenStore(t *testing.T) {
	s := NewMemoryTokenStore()
	ctx := context.Background()
	tkn := DeviceToken{UID: "u1", DeviceID: "d1", Provider: ProviderFCM, Platform: "android", Token: "tok", UpdatedAt: 1}
	if err := s.Upsert(ctx, tkn); err != nil {
		t.Fatal(err)
	}
	list, err := s.List(ctx, "u1")
	if err != nil || len(list) != 1 || list[0].Token != "tok" {
		t.Fatalf("list: %+v %v", list, err)
	}
	if err := s.DeleteToken(ctx, "u1", "tok"); err != nil {
		t.Fatal(err)
	}
	list, _ = s.List(ctx, "u1")
	if len(list) != 0 {
		t.Fatal("expected empty")
	}
}

type fakeForeground struct{ fg map[string]bool }

func (f fakeForeground) Foreground(_ context.Context, uids []string) map[string]bool {
	out := make(map[string]bool, len(uids))
	for _, u := range uids {
		out[u] = f.fg[u]
	}
	return out
}

type recordingSender struct {
	mu   sync.Mutex
	sent []string
	last Notification
}

func (r *recordingSender) Provider() string { return ProviderFCM }
func (r *recordingSender) Send(_ context.Context, token string, n Notification) SendResult {
	r.mu.Lock()
	r.sent = append(r.sent, token)
	r.last = n
	r.mu.Unlock()
	return SendResult{}
}

func TestPublisherSkipsForeground(t *testing.T) {
	q := NewMemoryQueue(8)
	pub := NewPublisher(q, fakeForeground{fg: map[string]bool{"bob": true}}, nil, false)
	pub.NotifyOffline(context.Background(), "bob", &proto.Message{Cmd: proto.CmdChat, From: "alice", To: "bob", MsgId: 1})
	time.Sleep(50 * time.Millisecond)
	select {
	case <-q.ch:
		t.Fatal("should not enqueue when foreground")
	default:
	}
}

func TestPublisherEnqueuesBackground(t *testing.T) {
	q := NewMemoryQueue(8)
	pub := NewPublisher(q, fakeForeground{fg: map[string]bool{"bob": false}}, nil, false)
	pub.NotifyOffline(context.Background(), "bob", &proto.Message{Cmd: proto.CmdChat, From: "alice", To: "bob", MsgId: 2, Content: "hi"})
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		batch, _ := q.Next(context.Background(), 10*time.Millisecond)
		if len(batch) > 0 {
			if batch[0].UID != "bob" {
				t.Fatalf("uid: %s", batch[0].UID)
			}
			return
		}
	}
	t.Fatal("timeout waiting enqueue for background user")
}

func TestHookedOfflineEnqueues(t *testing.T) {
	inner := &memOffline{}
	q := NewMemoryQueue(8)
	pub := NewPublisher(q, fakeForeground{}, nil, true)
	h := &HookedOffline{Inner: inner, Publisher: pub}
	msg := &proto.Message{Cmd: proto.CmdChat, From: "alice", To: "bob", MsgId: 42, Content: "hi", MsgType: proto.MsgTypeText}
	h.StoreOffline(context.Background(), "bob", msg)
	if len(inner.msgs) != 1 {
		t.Fatal("inner store")
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		batch, _ := q.Next(context.Background(), 10*time.Millisecond)
		if len(batch) > 0 {
			if batch[0].UID != "bob" || batch[0].MsgID != 42 || batch[0].Preview != "hi" {
				t.Fatalf("event: %+v", batch[0].Event)
			}
			return
		}
	}
	t.Fatal("timeout waiting enqueue")
}

type memOffline struct {
	msgs []*proto.Message
}

func (m *memOffline) StoreOffline(_ context.Context, _ string, msg *proto.Message) {
	m.msgs = append(m.msgs, msg)
}
func (m *memOffline) DrainOffline(context.Context, string) []*proto.Message { return nil }

func TestDispatcherSendsAndDropsBadToken(t *testing.T) {
	tokens := NewMemoryTokenStore()
	ctx := context.Background()
	_ = tokens.Upsert(ctx, DeviceToken{UID: "u", DeviceID: "d1", Provider: ProviderFCM, Token: "good"})
	_ = tokens.Upsert(ctx, DeviceToken{UID: "u", DeviceID: "d2", Provider: ProviderFCM, Token: "bad"})

	q := NewMemoryQueue(8)
	good := &recordingSender{}
	badDrop := &unregSender{tok: "bad"}
	d := &Dispatcher{
		Queue:  q,
		Tokens: tokens,
		Senders: map[string]Sender{
			ProviderFCM: multiSender{good: good, bad: badDrop},
		},
	}
	_ = q.Add(ctx, Event{UID: "u", Conv: "peer", Title: "t", Preview: "p", MsgID: 1, From: "alice", ChatType: 1})
	dctx, cancel := context.WithCancel(ctx)
	defer cancel()
	d.Start(dctx)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		list, _ := tokens.List(ctx, "u")
		if len(list) == 1 && list[0].Token == "good" {
			good.mu.Lock()
			n := len(good.sent)
			data := good.last.Data
			good.mu.Unlock()
			if n >= 1 {
				// FCM 保留键 from 会导致 400 INVALID_ARGUMENT。
				if _, ok := data["from"]; ok {
					t.Fatalf("data must not use reserved key from: %+v", data)
				}
				if data["from_uid"] != "alice" || data["conversation_id"] != "peer" {
					t.Fatalf("data: %+v", data)
				}
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("expected bad token dropped and good sent")
}

type unregSender struct{ tok string }

func (u *unregSender) Provider() string { return ProviderFCM }
func (u *unregSender) Send(_ context.Context, token string, _ Notification) SendResult {
	if token == u.tok {
		return SendResult{Unregistered: true, Err: errUnreg}
	}
	return SendResult{}
}

var errUnreg = errString("unregistered")

type errString string

func (e errString) Error() string { return string(e) }

// multiSender 按 token 分流：bad → Unregistered，其余记到 good。
type multiSender struct {
	good *recordingSender
	bad  *unregSender
}

func (m multiSender) Provider() string { return ProviderFCM }
func (m multiSender) Send(ctx context.Context, token string, n Notification) SendResult {
	if token == m.bad.tok {
		return m.bad.Send(ctx, token, n)
	}
	return m.good.Send(ctx, token, n)
}
