package serverapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/im/api/proto"
	"github.com/im/internal/appauth"
	"github.com/im/internal/gateway"
	"github.com/im/internal/moderation"
	"github.com/im/internal/pkg/jwt"
	"github.com/im/internal/pkg/snowflake"
	"github.com/im/internal/repo"
	pb "google.golang.org/protobuf/proto"
)

const testSecret = "s3cret"

type fakeUsers struct {
	mu     sync.Mutex
	byUID  map[string]*repo.User
	nextID int
}

func (f *fakeUsers) GetByUID(_ context.Context, uid string) (*repo.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u, ok := f.byUID[uid]; ok {
		cp := *u
		return &cp, nil
	}
	return nil, nil
}

func (f *fakeUsers) GetByExternalID(_ context.Context, appID, ext string) (*repo.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.byUID {
		if u.ExternalID == ext && (appID == "" || u.AppID == appID) {
			cp := *u
			return &cp, nil
		}
	}
	return nil, nil
}

func (f *fakeUsers) UpsertExternalUser(ctx context.Context, appID, ext string, nickname *string, avatar *int64) (*repo.User, bool, error) {
	u, _ := f.GetByExternalID(ctx, appID, ext)
	f.mu.Lock()
	defer f.mu.Unlock()
	created := u == nil
	if created {
		f.nextID++
		u = &repo.User{UID: strconv.Itoa(100000 + f.nextID), AppID: appID, ExternalID: ext, Nickname: ext}
	} else {
		u = f.byUID[u.UID]
	}
	if nickname != nil && *nickname != "" {
		u.Nickname = *nickname
	}
	if avatar != nil {
		u.AvatarFileID = *avatar
	}
	f.byUID[u.UID] = u
	cp := *u
	return &cp, created, nil
}

func (f *fakeUsers) BumpTokenVersion(_ context.Context, uid string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.byUID[uid]
	if !ok {
		return 0, repo.ErrUserNotFound
	}
	u.TokenVersion++
	return u.TokenVersion, nil
}

// fakeAccounts 用真实 JWT 签发 / 校验，状态读 fakeUsers。
type fakeAccounts struct {
	users   *fakeUsers
	jwt     *jwt.Manager
	kicked  []string
	deleted []string
}

func (a *fakeAccounts) IssueToken(u *repo.User, ttl time.Duration) (string, error) {
	return a.jwt.GenerateVersioned(u.UID, u.Nickname, "user", u.TokenVersion, ttl)
}

func (a *fakeAccounts) VerifyToken(ctx context.Context, token string) (*jwt.Claims, string, error) {
	c, err := a.jwt.Validate(token)
	if err != nil {
		return nil, "", err
	}
	u, _ := a.users.GetByUID(ctx, c.UID)
	switch {
	case u == nil:
		return c, "account deleted", errors.New("unavailable")
	case u.IsDisabled:
		return c, "account disabled", errors.New("unavailable")
	case c.Ver < u.TokenVersion:
		return c, "token revoked", errors.New("unavailable")
	}
	return c, "", nil
}

func (a *fakeAccounts) RevokeTokens(ctx context.Context, uid string) (int64, error) {
	a.kicked = append(a.kicked, uid)
	return a.users.BumpTokenVersion(ctx, uid)
}

func (a *fakeAccounts) SetAccountDisabled(_ context.Context, uid string, disabled bool) error {
	a.users.mu.Lock()
	defer a.users.mu.Unlock()
	a.users.byUID[uid].IsDisabled = disabled
	return nil
}

func (a *fakeAccounts) DeleteAccount(_ context.Context, uid string) error {
	a.users.mu.Lock()
	defer a.users.mu.Unlock()
	delete(a.users.byUID, uid)
	a.deleted = append(a.deleted, uid)
	return nil
}

type chanTransport struct{ out chan []byte }

func (t *chanTransport) Close() error { return nil }
func (t *chanTransport) Ping() error  { return nil }
func (t *chanTransport) Write(b []byte) error {
	t.out <- b
	return nil
}

type fakeFiles struct {
	files   map[int64]*repo.File
	avatars []int64
}

func (f *fakeFiles) GetFile(_ context.Context, id int64) (*repo.File, error) {
	return f.files[id], nil
}

func (f *fakeFiles) MarkAvatar(_ context.Context, id int64) error {
	f.avatars = append(f.avatars, id)
	return nil
}

type env struct {
	api      *API
	store    *appauth.MemoryStore
	eng      *appauth.Engine
	mod      *moderation.Service
	files    *fakeFiles
	hub      *gateway.Hub
	users    *fakeUsers
	accounts *fakeAccounts
	groups   gateway.GroupStore
	now      time.Time
	nonce    int
}

func newEnv(t *testing.T) *env {
	t.Helper()
	hub := gateway.NewHub(100)
	snow, _ := snowflake.New(1)
	router := gateway.NewRouter(hub, hub, snow, nil, gateway.DefaultRouterConfig())
	t.Cleanup(router.Stop)
	groups := gateway.NewInMemoryGroupStore(snow)
	router.SetGroupStore(groups)
	users := &fakeUsers{byUID: map[string]*repo.User{}}
	accounts := &fakeAccounts{users: users, jwt: jwt.New("k", time.Hour)}
	e := &env{hub: hub, users: users, accounts: accounts, groups: groups, now: time.Unix(1_800_000_000, 0),
		mod: moderation.NewService(moderation.NewMemoryStore()), files: &fakeFiles{}}
	store := appauth.NewMemoryStore()
	ctx := context.Background()
	if err := store.CreateApp(ctx, &appauth.App{AppID: "paircast", Name: "Paircast", Status: 1}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateAPIKey(ctx, &appauth.APIKey{KeyID: "key_test", AppID: "paircast", AuthMode: appauth.AuthModeHMAC,
		SecretHash: appauth.HashSecret(testSecret), Secret: testSecret, Scopes: "*", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	eng := appauth.NewEngine(store, appauth.ModeEnforce, nil)
	e.store, e.eng = store, eng
	e.api = New(Deps{
		AppAuth:     eng,
		Users:       users,
		Groups:      groups,
		Accounts:    accounts,
		Messenger:   router,
		Moderation:  e.mod,
		Files:       e.files,
		MaxTokenTTL: time.Hour,
	})
	e.api.now = func() time.Time { return e.now }
	return e
}

func (e *env) signed(path string, body any) *http.Request {
	raw, _ := json.Marshal(body)
	e.nonce++
	ts := strconv.FormatInt(e.now.Unix(), 10)
	nonce := "n" + strconv.Itoa(e.nonce)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set(HeaderAppID, "paircast")
	req.Header.Set(HeaderTimestamp, ts)
	req.Header.Set(HeaderNonce, nonce)
	req.Header.Set(HeaderSignature, Sign(testSecret, http.MethodPost, path, ts, nonce, raw))
	return req
}

// signedWith 用指定的应用、Key 与密钥签名（模拟控制台创建的凭证）。
func (e *env) signedWith(path string, body any, appID, keyID, secret string) *http.Request {
	raw, _ := json.Marshal(body)
	e.nonce++
	ts := strconv.FormatInt(e.now.Unix(), 10)
	nonce := "n" + strconv.Itoa(e.nonce)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set(HeaderAppID, appID)
	req.Header.Set(appauth.HeaderKeyID, keyID)
	req.Header.Set(HeaderTimestamp, ts)
	req.Header.Set(HeaderNonce, nonce)
	req.Header.Set(HeaderSignature, Sign(secret, http.MethodPost, path, ts, nonce, raw))
	return req
}

func (e *env) do(t *testing.T, req *http.Request) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	e.api.ServeHTTP(rec, req)
	var out map[string]any
	json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (e *env) call(t *testing.T, path string, body any) map[string]any {
	t.Helper()
	code, out := e.do(t, e.signed(Prefix+path, body))
	if code != http.StatusOK {
		t.Fatalf("%s: status %d %v", path, code, out)
	}
	return out
}

func (e *env) connect(t *testing.T, uid string) chan []byte {
	t.Helper()
	tr := &chanTransport{out: make(chan []byte, 16)}
	c := gateway.NewClient(uid, uid, tr, e.hub, 16)
	go c.WriteLoop()
	e.hub.Register(context.Background(), c)
	t.Cleanup(c.Close)
	return tr.out
}

func recv(t *testing.T, ch chan []byte) *proto.Message {
	t.Helper()
	select {
	case b := <-ch:
		m := &proto.Message{}
		if err := pb.Unmarshal(b, m); err != nil {
			t.Fatal(err)
		}
		return m
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for message")
		return nil
	}
}

func TestSignatureChecks(t *testing.T) {
	e := newEnv(t)
	body := map[string]any{"external_id": "a"}

	req := e.signed(Prefix+"users/import", body)
	req.Header.Del(HeaderSignature)
	if code, _ := e.do(t, req); code != http.StatusUnauthorized {
		t.Errorf("missing signature: %d", code)
	}

	req = e.signed(Prefix+"users/import", body)
	req.Header.Set(HeaderSignature, "00")
	if code, _ := e.do(t, req); code != http.StatusUnauthorized {
		t.Errorf("bad signature: %d", code)
	}

	req = e.signed(Prefix+"users/import", body)
	req.Header.Set(HeaderAppID, "other")
	if code, _ := e.do(t, req); code != http.StatusUnauthorized {
		t.Errorf("unknown app: %d", code)
	}

	req = e.signed(Prefix+"users/import", body)
	e.now = e.now.Add(SignatureWindow + time.Second)
	if code, _ := e.do(t, req); code != http.StatusUnauthorized {
		t.Errorf("stale timestamp: %d", code)
	}

	req = e.signed(Prefix+"users/import", body)
	replay := req.Clone(context.Background())
	replay.Body = http.NoBody
	if code, out := e.do(t, req); code != http.StatusOK {
		t.Fatalf("valid request: %d %v", code, out)
	}
	raw, _ := json.Marshal(body)
	replay.Body = httptestBody(raw)
	if code, _ := e.do(t, replay); code != http.StatusUnauthorized {
		t.Errorf("replayed nonce: %d", code)
	}

	get := e.signed(Prefix+"users/import", body)
	get.Method = http.MethodGet
	if code, _ := e.do(t, get); code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", code)
	}
}

func httptestBody(b []byte) *readCloser { return &readCloser{bytes.NewReader(b)} }

type readCloser struct{ *bytes.Reader }

func (readCloser) Close() error { return nil }

func TestImportTokenVerifyRevoke(t *testing.T) {
	e := newEnv(t)
	u := e.call(t, "users/import", map[string]any{"external_id": "ext-1", "nickname": "Alice"})
	if u["created"] != true || u["nickname"] != "Alice" {
		t.Fatalf("import: %v", u)
	}
	again := e.call(t, "users/import", map[string]any{"users": []map[string]any{{"external_id": "ext-1"}, {"external_id": "ext-2"}}})
	list := again["users"].([]any)
	if len(list) != 2 || list[0].(map[string]any)["uid"] != u["uid"] || list[0].(map[string]any)["created"] == true {
		t.Fatalf("batch import: %v", again)
	}

	tok := e.call(t, "users/token", map[string]any{"external_id": "ext-1", "ttl_seconds": 600})
	token := tok["token"].(string)
	v := e.call(t, "tokens/verify", map[string]any{"token": token})
	if v["valid"] != true || v["uid"] != u["uid"] || v["external_id"] != "ext-1" {
		t.Fatalf("verify: %v", v)
	}

	if code, _ := e.do(t, e.signed(Prefix+"users/token", map[string]any{"external_id": "ext-1", "ttl_seconds": 7200})); code != http.StatusBadRequest {
		t.Errorf("ttl above max: %d", code)
	}

	e.call(t, "users/revoke", map[string]any{"uid": u["uid"]})
	if v := e.call(t, "tokens/verify", map[string]any{"token": token}); v["valid"] != false || v["reason"] != "token revoked" {
		t.Fatalf("verify after revoke: %v", v)
	}

	e.call(t, "users/disable", map[string]any{"external_id": "ext-1"})
	if code, _ := e.do(t, e.signed(Prefix+"users/token", map[string]any{"external_id": "ext-1"})); code != http.StatusForbidden {
		t.Errorf("token for disabled user: %d", code)
	}

	e.call(t, "users/delete", map[string]any{"external_id": "ext-2"})
	if code, _ := e.do(t, e.signed(Prefix+"users/token", map[string]any{"external_id": "ext-2"})); code != http.StatusNotFound {
		t.Errorf("token for deleted user: %d", code)
	}
	if code, _ := e.do(t, e.signed(Prefix+"tokens/verify", map[string]any{"token": "garbage"})); code != http.StatusOK {
		t.Errorf("verify garbage: %d", code)
	}
}

func TestGroupsMessagesAndSignals(t *testing.T) {
	e := newEnv(t)
	alice := e.call(t, "users/import", map[string]any{"external_id": "alice"})["uid"].(string)
	bob := e.call(t, "users/import", map[string]any{"external_id": "bob"})["uid"].(string)
	carol := e.call(t, "users/import", map[string]any{"external_id": "carol"})["uid"].(string)
	bobConn := e.connect(t, bob)

	g := e.call(t, "groups/create", map[string]any{"name": "room", "owner": map[string]string{"external_id": "alice"}, "members": []map[string]string{{"external_id": "bob"}}})
	groupID := g["group_id"].(string)
	if n := recv(t, bobConn); n.Cmd != proto.CmdChat || n.To != groupID {
		t.Fatalf("bob expected member_joined notification, got %+v", n)
	}

	add := e.call(t, "groups/members/add", map[string]any{"group_id": groupID, "users": []map[string]string{{"uid": carol}, {"uid": bob}}})
	if added := add["added"].([]any); len(added) != 1 || added[0] != carol {
		t.Fatalf("add: %v", add)
	}
	recv(t, bobConn) // carol joined

	sent := e.call(t, "messages/send", map[string]any{"from": map[string]string{"uid": alice}, "group_id": groupID, "content": "hello"})
	if m := recv(t, bobConn); m.Cmd != proto.CmdChat || m.From != alice || m.Content != "hello" || float64(m.MsgId) != sent["msg_id"].(float64) {
		t.Fatalf("group message: %+v", m)
	}

	e.call(t, "messages/send", map[string]any{"to": map[string]string{"external_id": "bob"}, "content": "system notice"})
	if m := recv(t, bobConn); m.From != "sys:paircast" || m.ChatType != proto.ChatTypeSingle {
		t.Fatalf("system message: %+v", m)
	}

	e.call(t, "signals/send", map[string]any{"group_id": groupID, "type": "paircast.room_updated", "data": map[string]any{"state": "playing"}})
	m := recv(t, bobConn)
	sig, err := proto.ParseSignal(m.Content)
	if m.Cmd != proto.CmdSignal || err != nil || sig.Type != "paircast.room_updated" {
		t.Fatalf("signal: %+v", m)
	}
	if code, _ := e.do(t, e.signed(Prefix+"signals/send", map[string]any{"group_id": groupID, "type": "bad"})); code != http.StatusBadRequest {
		t.Errorf("untyped signal: %d", code)
	}

	outsider := e.call(t, "users/import", map[string]any{"external_id": "dave"})["uid"].(string)
	if code, _ := e.do(t, e.signed(Prefix+"messages/send", map[string]any{"from": map[string]string{"uid": outsider}, "group_id": groupID, "content": "x"})); code != http.StatusForbidden {
		t.Errorf("non-member send: %d", code)
	}

	e.call(t, "groups/members/remove", map[string]any{"group_id": groupID, "users": []map[string]string{{"uid": carol}}})
	recv(t, bobConn) // carol left
	if e.groups.IsMember(context.Background(), groupID, carol) {
		t.Error("carol still a member")
	}

	e.call(t, "groups/dismiss", map[string]any{"group_id": groupID})
	if m := recv(t, bobConn); m.From != "sys:paircast" {
		t.Fatalf("dismiss notification: %+v", m)
	}
	if _, err := e.groups.Get(context.Background(), groupID); err == nil {
		t.Error("group still exists after dismiss")
	}
	if code, _ := e.do(t, e.signed(Prefix+"groups/dismiss", map[string]any{"group_id": groupID})); code != http.StatusNotFound {
		t.Errorf("dismiss missing group: %d", code)
	}
}

func TestImportMarksAvatarPublic(t *testing.T) {
	e := newEnv(t)
	uid := e.call(t, "users/import", map[string]any{"external_id": "ext-1", "nickname": "A"})["uid"].(string)
	e.files.files = map[int64]*repo.File{
		42: {FileID: 42, OwnerUID: uid, Mime: "image/jpeg", Status: repo.FileStatusReady},
		43: {FileID: 43, OwnerUID: "someone-else", Mime: "image/jpeg", Status: repo.FileStatusReady},
		44: {FileID: 44, OwnerUID: uid, Mime: "application/pdf", Status: repo.FileStatusReady},
	}
	if got := e.call(t, "users/import", map[string]any{"external_id": "ext-1", "avatar_file_id": 42}); got["avatar_file_id"] != float64(42) {
		t.Fatalf("import: %v", got)
	}
	for _, id := range []int64{43, 44, 99} {
		if code, out := e.do(t, e.signed(Prefix+"users/import", map[string]any{"external_id": "ext-1", "avatar_file_id": id})); code != http.StatusBadRequest {
			t.Fatalf("avatar %d: status %d %v", id, code, out)
		}
	}
	e.call(t, "users/import", map[string]any{"external_id": "ext-1", "avatar_file_id": 0})
	if len(e.files.avatars) != 1 || e.files.avatars[0] != 42 {
		t.Fatalf("marked avatars: %v", e.files.avatars)
	}
}

func TestReportsListAndResolve(t *testing.T) {
	e := newEnv(t)
	alice := e.call(t, "users/import", map[string]any{"external_id": "a", "nickname": "Alice"})["uid"].(string)
	bob := e.call(t, "users/import", map[string]any{"external_id": "b", "nickname": "Bob"})["uid"].(string)
	ctx := context.Background()
	first, err := e.mod.Report(ctx, alice, bob, "m1", "g_1", "spam")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.mod.Report(ctx, alice, bob, "m2", "g_1", "more spam"); err != nil {
		t.Fatal(err)
	}

	list := e.call(t, "reports/list", map[string]any{"status": "pending"})
	reports := list["reports"].([]any)
	if list["pending"] != float64(2) || len(reports) != 2 {
		t.Fatalf("list: %v", list)
	}
	r0 := reports[0].(map[string]any)
	if r0["target"].(map[string]any)["external_id"] != "b" || r0["reporter"].(map[string]any)["nickname"] != "Alice" {
		t.Fatalf("report users: %v", r0)
	}
	if code, _ := e.do(t, e.signed(Prefix+"reports/list", map[string]any{"status": "bogus"})); code != http.StatusBadRequest {
		t.Errorf("bad status: %d", code)
	}
	got := e.call(t, "reports/get", map[string]any{"id": first})
	if got["target"].(map[string]any)["uid"] != bob || got["content"] != "spam" {
		t.Fatalf("get: %v", got)
	}
	if code, _ := e.do(t, e.signed(Prefix+"reports/get", map[string]any{"id": 999})); code != http.StatusNotFound {
		t.Errorf("unknown report get: %d", code)
	}

	out := e.call(t, "reports/resolve", map[string]any{"id": first, "action": "ban", "handled_by": "admin-1"})
	if out["status"] != moderation.StatusBanned || out["target_uid"] != bob {
		t.Fatalf("ban: %v", out)
	}
	if u, _ := e.users.GetByUID(ctx, bob); !u.IsDisabled {
		t.Error("banned IM user not disabled")
	}
	if left := e.call(t, "reports/list", map[string]any{}); left["pending"] != float64(0) {
		t.Fatalf("pending after ban: %v", left)
	}
	if code, _ := e.do(t, e.signed(Prefix+"reports/resolve", map[string]any{"id": 999, "action": "ignore"})); code != http.StatusNotFound {
		t.Errorf("unknown report: %d", code)
	}
	if code, _ := e.do(t, e.signed(Prefix+"reports/resolve", map[string]any{"id": first, "action": "nuke"})); code != http.StatusBadRequest {
		t.Errorf("bad action: %d", code)
	}
}

// TestConsoleCredentialLifecycle 验证凭证只来自控制台（appauth）：新增 Key 立即可用、停用 Key 后拒绝、
// 停用应用后 403；不存在的应用 401。
func TestConsoleCredentialLifecycle(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	path := Prefix + "users/import"
	body := map[string]any{"external_id": "rot"}

	// 新 Key 通过控制台创建后，reload 即可用（X-Key-Id 指定）
	keyID, secret := appauth.GenerateAPIKeyPair()
	if err := e.store.CreateAPIKey(ctx, &appauth.APIKey{KeyID: keyID, AppID: "paircast", AuthMode: appauth.AuthModeHMAC,
		SecretHash: appauth.HashSecret(secret), Secret: secret, Scopes: "*", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := e.eng.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	req := e.signedWith(path, body, "paircast", keyID, secret)
	if code, out := e.do(t, req); code != http.StatusOK {
		t.Fatalf("new console key: %d %v", code, out)
	}

	// 停用这把 Key 后，同一签名被拒绝
	if err := e.store.SetAPIKeyEnabled(ctx, "paircast", keyID, false); err != nil {
		t.Fatal(err)
	}
	if err := e.eng.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if code, _ := e.do(t, e.signedWith(path, body, "paircast", keyID, secret)); code != http.StatusUnauthorized {
		t.Fatalf("disabled key: %d, want 401", code)
	}

	// 停用应用：原 Key 也被拒绝（403）
	app, err := e.store.GetApp(ctx, "paircast")
	if err != nil {
		t.Fatal(err)
	}
	app.Status = 0
	if err := e.store.UpdateApp(ctx, app); err != nil {
		t.Fatal(err)
	}
	if err := e.eng.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if code, _ := e.do(t, e.signed(path, body)); code != http.StatusForbidden {
		t.Fatalf("disabled app: %d, want 403", code)
	}

	// 从未在控制台创建过的应用：401
	req = e.signed(path, body)
	req.Header.Set(HeaderAppID, "ghost")
	if code, _ := e.do(t, req); code != http.StatusUnauthorized {
		t.Fatalf("unknown app: %d, want 401", code)
	}
}
