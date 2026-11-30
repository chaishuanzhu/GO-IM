package push

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	streamKey     = "im:push:queue"
	streamMaxLen  = 100000
	consumerGroup = "push"
	batchSize     = 16
)

// Queue 推送事件队列。
type Queue interface {
	Add(ctx context.Context, e Event) error
	Next(ctx context.Context, block time.Duration) ([]queuedEvent, error)
	Ack(ctx context.Context, e queuedEvent) error
}

type queuedEvent struct {
	Event
	streamID string
}

// MemoryQueue 单机内存队列。
type MemoryQueue struct {
	ch chan Event
}

// NewMemoryQueue 创建缓冲队列。
func NewMemoryQueue(size int) *MemoryQueue {
	if size <= 0 {
		size = 1024
	}
	return &MemoryQueue{ch: make(chan Event, size)}
}

// Add 实现 Queue。
func (q *MemoryQueue) Add(_ context.Context, e Event) error {
	select {
	case q.ch <- e:
		return nil
	default:
		select {
		case <-q.ch: // 丢最旧
		default:
		}
		select {
		case q.ch <- e:
			return nil
		default:
			return nil
		}
	}
}

// Next 实现 Queue。
func (q *MemoryQueue) Next(ctx context.Context, block time.Duration) ([]queuedEvent, error) {
	timer := time.NewTimer(block)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case e := <-q.ch:
		out := []queuedEvent{{Event: e}}
		for len(out) < batchSize {
			select {
			case e2 := <-q.ch:
				out = append(out, queuedEvent{Event: e2})
			default:
				return out, nil
			}
		}
		return out, nil
	case <-timer.C:
		return nil, nil
	}
}

// Ack 实现 Queue（内存队列无状态）。
func (q *MemoryQueue) Ack(context.Context, queuedEvent) error { return nil }

// RedisQueue Stream im:push:queue，消费组 push。
type RedisQueue struct {
	rdb      *redis.Client
	consumer string

	mu      sync.Mutex
	grouped bool
}

// NewRedisQueue 创建 Redis 推送队列。
func NewRedisQueue(rdb *redis.Client, consumer string) *RedisQueue {
	if consumer == "" {
		consumer = "gw"
	}
	return &RedisQueue{rdb: rdb, consumer: consumer}
}

func (q *RedisQueue) ensureGroup(ctx context.Context) error {
	q.mu.Lock()
	ok := q.grouped
	q.mu.Unlock()
	if ok {
		return nil
	}
	err := q.rdb.XGroupCreateMkStream(ctx, streamKey, consumerGroup, "0").Err()
	if err != nil && !isBusyGroup(err) {
		return err
	}
	q.mu.Lock()
	q.grouped = true
	q.mu.Unlock()
	return nil
}

func isBusyGroup(err error) bool {
	return err != nil && len(err.Error()) >= 9 && err.Error()[:9] == "BUSYGROUP"
}

// Add 实现 Queue。
func (q *RedisQueue) Add(ctx context.Context, e Event) error {
	raw, _ := json.Marshal(e)
	return q.rdb.XAdd(ctx, &redis.XAddArgs{
		Stream: streamKey,
		MaxLen: streamMaxLen,
		Approx: true,
		Values: map[string]any{"e": string(raw)},
	}).Err()
}

// Next 实现 Queue。
func (q *RedisQueue) Next(ctx context.Context, block time.Duration) ([]queuedEvent, error) {
	if err := q.ensureGroup(ctx); err != nil {
		return nil, err
	}
	claimed, _, err := q.rdb.XAutoClaim(ctx, &redis.XAutoClaimArgs{
		Stream: streamKey, Group: consumerGroup, Consumer: q.consumer,
		MinIdle: 2 * time.Minute, Start: "0-0", Count: batchSize,
	}).Result()
	if err == nil && len(claimed) > 0 {
		return parseStream(claimed), nil
	}
	res, err := q.rdb.XReadGroup(ctx, &redis.XReadGroupArgs{
		Group: consumerGroup, Consumer: q.consumer,
		Streams: []string{streamKey, ">"}, Count: batchSize, Block: block,
	}).Result()
	if err == redis.Nil {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []queuedEvent
	for _, s := range res {
		out = append(out, parseStream(s.Messages)...)
	}
	return out, nil
}

func parseStream(msgs []redis.XMessage) []queuedEvent {
	out := make([]queuedEvent, 0, len(msgs))
	for _, m := range msgs {
		s, _ := m.Values["e"].(string)
		var e Event
		if json.Unmarshal([]byte(s), &e) != nil {
			continue
		}
		out = append(out, queuedEvent{Event: e, streamID: m.ID})
	}
	return out
}

// Ack 实现 Queue。
func (q *RedisQueue) Ack(ctx context.Context, e queuedEvent) error {
	if e.streamID == "" {
		return nil
	}
	return q.rdb.XAck(ctx, streamKey, consumerGroup, e.streamID).Err()
}
