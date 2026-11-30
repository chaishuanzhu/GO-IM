package push

import (
	"context"
	"database/sql"
)

// MySQLTokenStore 持久化 user_push_tokens。
type MySQLTokenStore struct {
	db *sql.DB
}

// NewMySQLTokenStore 使用已迁移的 DB。
func NewMySQLTokenStore(db *sql.DB) *MySQLTokenStore {
	return &MySQLTokenStore{db: db}
}

// Upsert 实现 TokenStore。
func (s *MySQLTokenStore) Upsert(ctx context.Context, t DeviceToken) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO user_push_tokens (uid, device_id, provider, platform, token, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE provider=VALUES(provider), platform=VALUES(platform),
			token=VALUES(token), updated_at=VALUES(updated_at)`,
		t.UID, t.DeviceID, t.Provider, t.Platform, t.Token, t.UpdatedAt)
	return err
}

// Delete 实现 TokenStore。
func (s *MySQLTokenStore) Delete(ctx context.Context, uid, deviceID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM user_push_tokens WHERE uid=? AND device_id=?`, uid, deviceID)
	return err
}

// DeleteToken 实现 TokenStore。
func (s *MySQLTokenStore) DeleteToken(ctx context.Context, uid, token string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM user_push_tokens WHERE uid=? AND token=?`, uid, token)
	return err
}

// List 实现 TokenStore。
func (s *MySQLTokenStore) List(ctx context.Context, uid string) ([]DeviceToken, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT uid, device_id, provider, platform, token, updated_at
		FROM user_push_tokens WHERE uid=?`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DeviceToken
	for rows.Next() {
		var t DeviceToken
		if err := rows.Scan(&t.UID, &t.DeviceID, &t.Provider, &t.Platform, &t.Token, &t.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
