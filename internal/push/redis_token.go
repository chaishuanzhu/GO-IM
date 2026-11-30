package push

import (
	"context"
	"fmt"

	"github.com/redis/go-redis/v9"
)

const tokenKeyPrefix = "im:push:token:"

// RedisTokenStore 用 Hash im:push:token:{uid} 存设备 token。
type RedisTokenStore struct {
	rdb *redis.Client
}

// NewRedisTokenStore 创建 Redis token 库。
func NewRedisTokenStore(rdb *redis.Client) *RedisTokenStore {
	return &RedisTokenStore{rdb: rdb}
}

func tokenKey(uid string) string { return tokenKeyPrefix + uid }

// Upsert 实现 TokenStore。
func (s *RedisTokenStore) Upsert(ctx context.Context, t DeviceToken) error {
	return s.rdb.HSet(ctx, tokenKey(t.UID), t.DeviceID, TokenJSON(t)).Err()
}

// Delete 实现 TokenStore。
func (s *RedisTokenStore) Delete(ctx context.Context, uid, deviceID string) error {
	return s.rdb.HDel(ctx, tokenKey(uid), deviceID).Err()
}

// DeleteToken 实现 TokenStore。
func (s *RedisTokenStore) DeleteToken(ctx context.Context, uid, token string) error {
	m, err := s.rdb.HGetAll(ctx, tokenKey(uid)).Result()
	if err != nil {
		return err
	}
	for id, raw := range m {
		t, err := ParseTokenJSON(raw)
		if err != nil {
			continue
		}
		if t.Token == token {
			if err := s.rdb.HDel(ctx, tokenKey(uid), id).Err(); err != nil {
				return err
			}
		}
	}
	return nil
}

// List 实现 TokenStore。
func (s *RedisTokenStore) List(ctx context.Context, uid string) ([]DeviceToken, error) {
	m, err := s.rdb.HGetAll(ctx, tokenKey(uid)).Result()
	if err != nil {
		return nil, err
	}
	out := make([]DeviceToken, 0, len(m))
	for _, raw := range m {
		t, err := ParseTokenJSON(raw)
		if err != nil {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}

// FallbackTokenStore 优先 primary，失败时写 secondary（例如 Redis + MySQL）。
type FallbackTokenStore struct {
	Primary   TokenStore
	Secondary TokenStore
}

// Upsert 双写。
func (s *FallbackTokenStore) Upsert(ctx context.Context, t DeviceToken) error {
	err1 := s.Primary.Upsert(ctx, t)
	err2 := s.Secondary.Upsert(ctx, t)
	if err1 != nil && err2 != nil {
		return fmt.Errorf("push token upsert: primary=%v secondary=%v", err1, err2)
	}
	return nil
}

// Delete 双删。
func (s *FallbackTokenStore) Delete(ctx context.Context, uid, deviceID string) error {
	_ = s.Primary.Delete(ctx, uid, deviceID)
	return s.Secondary.Delete(ctx, uid, deviceID)
}

// DeleteToken 双删。
func (s *FallbackTokenStore) DeleteToken(ctx context.Context, uid, token string) error {
	_ = s.Primary.DeleteToken(ctx, uid, token)
	return s.Secondary.DeleteToken(ctx, uid, token)
}

// List 优先 primary，空则 secondary。
func (s *FallbackTokenStore) List(ctx context.Context, uid string) ([]DeviceToken, error) {
	out, err := s.Primary.List(ctx, uid)
	if err == nil && len(out) > 0 {
		return out, nil
	}
	return s.Secondary.List(ctx, uid)
}
