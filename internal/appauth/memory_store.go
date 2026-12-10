package appauth

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"
)

// MemoryStore 是 Store 的内存实现，用于单元测试和无 MySQL 的开发模式。
type MemoryStore struct {
	mu           sync.RWMutex
	nextUserID   int64
	nextClientID int64
	nextAuditID  int64

	users       map[int64]*ConsoleUser
	usersByMail map[string]int64
	apps        map[string]*App
	clients     map[int64]*ClientIdentity
	keys        map[string]*APIKey
	audits      []*AuditLog
}

var _ Store = (*MemoryStore)(nil)

// NewMemoryStore 创建一个空的 MemoryStore。
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		nextUserID:   1,
		nextClientID: 1,
		nextAuditID:  1,
		users:        make(map[int64]*ConsoleUser),
		usersByMail:  make(map[string]int64),
		apps:         make(map[string]*App),
		clients:      make(map[int64]*ClientIdentity),
		keys:         make(map[string]*APIKey),
	}
}

func (m *MemoryStore) CreateConsoleUser(_ context.Context, u *ConsoleUser) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	email := strings.ToLower(strings.TrimSpace(u.Email))
	if _, exists := m.usersByMail[email]; exists {
		return ErrAlreadyExists
	}
	now := time.Now().Unix()
	cp := *u
	cp.ID = m.nextUserID
	m.nextUserID++
	cp.Email = email
	if cp.CreatedAt == 0 {
		cp.CreatedAt = now
	}
	cp.UpdatedAt = now
	if cp.TokenVersion == 0 {
		cp.TokenVersion = 1
	}
	m.users[cp.ID] = &cp
	m.usersByMail[email] = cp.ID
	*u = cp
	return nil
}

func (m *MemoryStore) GetConsoleUserByID(_ context.Context, id int64) (*ConsoleUser, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	u, ok := m.users[id]
	if !ok {
		return nil, ErrNotFound
	}
	cp := *u
	return &cp, nil
}

func (m *MemoryStore) GetConsoleUserByEmail(_ context.Context, email string) (*ConsoleUser, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	id, ok := m.usersByMail[strings.ToLower(strings.TrimSpace(email))]
	if !ok {
		return nil, ErrNotFound
	}
	cp := *m.users[id]
	return &cp, nil
}

func (m *MemoryStore) ListConsoleUsers(_ context.Context) ([]*ConsoleUser, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*ConsoleUser, 0, len(m.users))
	for _, u := range m.users {
		cp := *u
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *MemoryStore) UpdateConsoleUser(_ context.Context, u *ConsoleUser) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.users[u.ID]
	if !ok {
		return ErrNotFound
	}
	cp := *cur
	cp.Nickname = u.Nickname
	cp.Role = u.Role
	cp.Status = u.Status
	cp.MaxApps = u.MaxApps
	cp.TokenVersion = u.TokenVersion
	cp.UpdatedAt = time.Now().Unix()
	m.users[u.ID] = &cp
	*u = cp
	return nil
}

func (m *MemoryStore) UpdateConsolePassword(_ context.Context, id int64, passwordHash string, clearMustChange bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[id]
	if !ok {
		return ErrNotFound
	}
	u.PasswordHash = passwordHash
	if clearMustChange {
		u.MustChangePassword = false
	}
	u.UpdatedAt = time.Now().Unix()
	return nil
}

func (m *MemoryStore) CreateApp(_ context.Context, a *App) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.apps[a.AppID]; exists {
		return ErrAlreadyExists
	}
	now := time.Now().Unix()
	cp := *a
	if cp.CreatedAt == 0 {
		cp.CreatedAt = now
	}
	cp.UpdatedAt = now
	if cp.MultiDevice == "" {
		cp.MultiDevice = "per_platform"
	}
	cp.SyncSecretFlags()
	m.apps[cp.AppID] = &cp
	*a = cp
	return nil
}

func (m *MemoryStore) GetApp(_ context.Context, appID string) (*App, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	a, ok := m.apps[appID]
	if !ok {
		return nil, ErrNotFound
	}
	cp := *a
	return &cp, nil
}

func (m *MemoryStore) ListApps(_ context.Context, ownerID int64) ([]*App, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*App, 0, len(m.apps))
	for _, a := range m.apps {
		if ownerID > 0 && a.OwnerID != ownerID {
			continue
		}
		cp := *a
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt == out[j].CreatedAt {
			return out[i].AppID < out[j].AppID
		}
		return out[i].CreatedAt > out[j].CreatedAt
	})
	return out, nil
}

func (m *MemoryStore) CountAppsByOwner(_ context.Context, ownerID int64) (int, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	n := 0
	for _, a := range m.apps {
		if a.OwnerID == ownerID {
			n++
		}
	}
	return n, nil
}

func (m *MemoryStore) UpdateApp(_ context.Context, a *App) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.apps[a.AppID]
	if !ok {
		return ErrNotFound
	}
	cp := *a
	cp.CreatedAt = cur.CreatedAt
	cp.UpdatedAt = time.Now().Unix()
	if cp.WebhookSecret == "" {
		cp.WebhookSecret = cur.WebhookSecret
	}
	cp.SyncSecretFlags()
	m.apps[a.AppID] = &cp
	*a = cp
	return nil
}

func (m *MemoryStore) AddClientIdentity(_ context.Context, ci *ClientIdentity) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	plat := strings.ToLower(strings.TrimSpace(ci.Platform))
	ident := strings.TrimSpace(ci.Identifier)
	for _, cur := range m.clients {
		if cur.AppID == ci.AppID && cur.Platform == plat && cur.Identifier == ident {
			return ErrAlreadyExists
		}
	}
	cp := *ci
	cp.ID = m.nextClientID
	m.nextClientID++
	cp.Platform = plat
	cp.Identifier = ident
	if cp.CreatedAt == 0 {
		cp.CreatedAt = time.Now().Unix()
	}
	m.clients[cp.ID] = &cp
	*ci = cp
	return nil
}

func (m *MemoryStore) ListClientIdentities(_ context.Context, appID string) ([]*ClientIdentity, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*ClientIdentity, 0)
	for _, c := range m.clients {
		if appID != "" && c.AppID != appID {
			continue
		}
		cp := *c
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

func (m *MemoryStore) SetClientIdentityEnabled(_ context.Context, appID string, id int64, enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.clients[id]
	if !ok || c.AppID != appID {
		return ErrNotFound
	}
	c.Enabled = enabled
	return nil
}

func (m *MemoryStore) DeleteClientIdentity(_ context.Context, appID string, id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.clients[id]
	if !ok || c.AppID != appID {
		return ErrNotFound
	}
	delete(m.clients, id)
	return nil
}

func (m *MemoryStore) CreateAPIKey(_ context.Context, k *APIKey) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.keys[k.KeyID]; exists {
		return ErrAlreadyExists
	}
	cp := *k
	if cp.CreatedAt == 0 {
		cp.CreatedAt = time.Now().Unix()
	}
	m.keys[cp.KeyID] = &cp
	*k = cp
	return nil
}

func (m *MemoryStore) ListAPIKeys(_ context.Context, appID string) ([]*APIKey, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*APIKey, 0)
	for _, k := range m.keys {
		if appID != "" && k.AppID != appID {
			continue
		}
		cp := *k
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out, nil
}

func (m *MemoryStore) SetAPIKeyEnabled(_ context.Context, appID, keyID string, enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, ok := m.keys[keyID]
	if !ok || k.AppID != appID {
		return ErrNotFound
	}
	k.Enabled = enabled
	return nil
}

func (m *MemoryStore) DeleteAPIKey(_ context.Context, appID, keyID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, ok := m.keys[keyID]
	if !ok || k.AppID != appID {
		return ErrNotFound
	}
	delete(m.keys, keyID)
	return nil
}

func (m *MemoryStore) TouchAPIKeyUsed(_ context.Context, keyID string, ts int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if k, ok := m.keys[keyID]; ok {
		k.LastUsedAt = ts
	}
	return nil
}

func (m *MemoryStore) AppendAuditLog(_ context.Context, l *AuditLog) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *l
	cp.ID = m.nextAuditID
	m.nextAuditID++
	if cp.CreatedAt == 0 {
		cp.CreatedAt = time.Now().Unix()
	}
	m.audits = append(m.audits, &cp)
	if len(m.audits) > 5000 {
		m.audits = m.audits[len(m.audits)-5000:]
	}
	*l = cp
	return nil
}

func (m *MemoryStore) ListAuditLogs(_ context.Context, f AuditFilter) ([]*AuditLog, int, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	filtered := make([]*AuditLog, 0, len(m.audits))
	for i := len(m.audits) - 1; i >= 0; i-- {
		a := m.audits[i]
		if f.Category != "" && a.Category != f.Category {
			continue
		}
		if f.AppID != "" && a.AppID != f.AppID {
			continue
		}
		cp := *a
		filtered = append(filtered, &cp)
	}
	total := len(filtered)
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	if offset >= total {
		return []*AuditLog{}, total, nil
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return filtered[offset:end], total, nil
}
