package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

var _ ExternalUserStore = (*MySQLStore)(nil)

// DefaultAppID 是默认官方应用 ID（未显式指定 app_id 时的兜底值）。
const DefaultAppID = "app_goim_official"

func normalizeAppID(appID string) string {
	if appID == "" || appID == "app_default" {
		return DefaultAppID
	}
	return appID
}

// GetByExternalID 按 (appID, externalID) 查询，未找到返回 (nil, nil)。
func (s *MySQLStore) GetByExternalID(ctx context.Context, appID, externalID string) (*User, error) {
	appID = normalizeAppID(appID)
	u, err := scanUser(s.db.QueryRowContext(ctx, userSelectFrom+" WHERE u.app_id = ? AND u.external_id = ?", appID, externalID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get user by external id: %w", err)
	}
	return u, nil
}

// UpsertExternalUser 按 (appID, externalID) 创建或更新用户。新用户分配自增 UID，没有本地凭据（不写 user_credentials），
// 昵称为空时使用 externalID。并发导入同一 (appID, externalID) 时以先插入者为准。
func (s *MySQLStore) UpsertExternalUser(ctx context.Context, appID, externalID string, nickname *string, avatarFileID *int64) (*User, bool, error) {
	appID = normalizeAppID(appID)
	u, err := s.GetByExternalID(ctx, appID, externalID)
	if err != nil {
		return nil, false, err
	}
	if u == nil {
		name := externalID
		if nickname != nil && *nickname != "" {
			name = *nickname
		}
		nu := &User{AppID: appID, Nickname: name, ExternalID: externalID, CreatedAt: time.Now().UnixMilli()}
		err := s.CreateWithAutoUID(ctx, nu)
		if errors.Is(err, ErrExternalIDTaken) {
			if u, err = s.GetByExternalID(ctx, appID, externalID); err != nil || u == nil {
				return nil, false, fmt.Errorf("upsert external user: %w", err)
			}
		} else if err != nil {
			return nil, false, err
		} else {
			if avatarFileID != nil {
				if err := s.UpdateProfile(ctx, nu.UID, nil, nil, avatarFileID); err != nil {
					return nil, false, err
				}
			}
			created, err := s.GetByUID(ctx, nu.UID)
			return created, true, err
		}
	}
	if nickname != nil && *nickname == "" {
		nickname = nil
	}
	if nickname == nil && avatarFileID == nil {
		return u, false, nil
	}
	if err := s.UpdateProfile(ctx, u.UID, nickname, nil, avatarFileID); err != nil {
		return nil, false, err
	}
	updated, err := s.GetByUID(ctx, u.UID)
	return updated, false, err
}

// BumpTokenVersion 递增令牌版本并返回新值。
func (s *MySQLStore) BumpTokenVersion(ctx context.Context, uid string) (int64, error) {
	res, err := s.db.ExecContext(ctx, "UPDATE users SET token_version = token_version + 1 WHERE uid = ?", uid)
	if err != nil {
		return 0, fmt.Errorf("bump token version: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, ErrUserNotFound
	}
	var v int64
	if err := s.db.QueryRowContext(ctx, "SELECT token_version FROM users WHERE uid = ?", uid).Scan(&v); err != nil {
		return 0, fmt.Errorf("bump token version: %w", err)
	}
	return v, nil
}
