# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Build & Test

```bash
# Run the gateway server (reads configs/config.json)
go run ./cmd/gateway/

# Run the logic service (reads configs/config.json, requires MySQL)
go run ./cmd/logic/

# Run integration tests (spins up a real server on :18080)
go test ./cmd/gateway/ -v

# Run a single test
go test ./cmd/gateway/ -run TestIntegrationEndToEnd -v

# Build binaries
go build -o gateway.exe ./cmd/gateway/
go build -o logic.exe ./cmd/logic/
```

Unit tests live next to the code in `internal/...`, `api/...` and `configs/`; `cmd/gateway/` has the WebSocket + gnet TCP integration tests. Run `go test ./internal/... ./api/... ./configs/... ./cmd/gateway/ -count=1`; MySQL / Kafka tests skip when those aren't running. Current counts are under "Current test coverage" below.

## Architecture

This is a Go IM (instant messaging) system in MVP — a **single monolith** that merges three planned layers (Gateway → Logic → Storage). It uses Protocol Buffers (protobuf) binary encoding over WebSocket (gorilla/websocket) and raw TCP (panjf2000/gnet v2). See `docs/01-architecture-design.md` for the full vision.

### Request flow

```
# WebSocket (default, port :8080)
HTTP /login  → Server.HandleLogin              → JWT issued
HTTP /ws     → Server.HandleWS                 → JWT validated → WebSocket upgrade → Client created
WebSocket    → wsReadPump(ctx, conn, client, router) → Router.Route(ctx, …) → Hub
             → Client.WriteLoop()              → outbound messages (transport-agnostic)
             → wsPingLoop()                    → WebSocket ping/pong keepalive

# gnet TCP (optional, port :8081)
TCP connect  → GnetHandler.OnOpen              → pending state
TCP data     → GnetHandler.OnTraffic           → frame decode (4-byte len prefix + protobuf)
             → GnetHandler.processFrame        → handleLogin (first msg = CmdLogin + JWT)
                                               → Router.Route(ctx, …) via WorkerPool
             → Client.WriteLoop()              → outbound messages → gnet.Conn.AsyncWrite (4-byte len prefix + protobuf)

# Accounts (server_account.go; requires MySQL)
HTTP /auth/email-code → CodeStore.Issue (Redis or memory; 6 digits, 10 min, 60 s cooldown) → Mailer.Send (SMTP, or log in dev_mode)
HTTP /register → CodeStore.Verify(register) → UserStore.CreateWithAutoUID (uid_seq, from 100000; nickname = email local part)
HTTP /login → account = uid or email ('@') → bcrypt → JWT; response carries nickname, email, avatar_url, must_change_password
Startup with admin_email → BootstrapAdmin: email not registered → create admin (random password, skip code, must_change_password=1) → mail password (log it if mail unavailable); registered → promote only
HTTP /change-password (old + new) → UpdatePassword clears must_change_password (as does /password/reset); KMP login holds the session unsaved until the forced change succeeds
HTTP /password/reset, /user/email → CodeStore.Verify(reset_password | bind_email) → update password / bind email
HTTP /user/delete (password) → self-service account deletion (admins refused 403) → DeleteUser + kick "account deleted"
HTTP /user/block | /user/unblock (target_uid), GET /user/blocks → internal/moderation (user_blocks table; display-only, clients hide blocked senders); /user/report (target_uid, content ≤ 500 runes, message_id, context=room) → user_reports (pending; same reporter + message deduped)
HTTP /admin/reports?status=pending|handled|all → reports + nicknames + target_disabled + pending count; /admin/reports/resolve (id, action=ignore|ban) → ban = UpdateUserDisabled + kick "account disabled" + mark every pending report on that user banned (admins can't be banned)
HTTP /auth/config → {registration_open, email_verification (mailer + code store configured)}; closed → /register and register email codes return 403 "registration closed", KMP login hides the register tab
HTTP /admin/users/create (email) → same random-password path as BootstrapAdmin with role user (no code, must_change_password=1) → mail the password; mail unconfigured → 503 before creating; send failure → response carries initial_password for the admin to hand over
HTTP /admin/users/disable | /admin/users/delete → update user → kick local connections (CmdKick "account disabled" / "account deleted"); WS / TCP connect re-checks the account (Server.accountBlocked) so unexpired tokens can't reconnect
HTTP /user/profile (GET own or ?target, POST nickname / signature (≤ 60, empty clears) / avatar_file_id), /user/profiles?uids=, /user/search?q=
HTTP /friend/remark (friend_uid, remark ≤ 32, empty clears) → friend_remarks row, private to the caller; /friend/list rows carry signature + remark; KMP shows 备注名(昵称) or just the nickname
HTTP /group/rename (owner only, trimmed, ≤ 32), /group/alias (member's own group nickname, ≤ 32, empty clears) → group_members.alias; /group/members carries aliases; KMP group info shows 群昵称(昵称) or the nickname (friend remarks are not used in groups), tapping a member opens their info with an add-friend entry for non-friends
HTTP /avatar/{file_id}[?thumb=1] → public, only files marked is_avatar, immutable cache
Object storage layout (internal/gateway/storage.go, one bucket): files/{id}[_thumb] chat files; avatars/{id}[_thumb] avatars (claimAvatar / users/import → AvatarFiles.MarkAvatar copies files/ → avatars/, marks the row, deletes the source); stickers/ sticker packs
HTTP /stickers/catalog.json | /stickers/{pack}/pack.json | /stickers/{pack}/{file} → public, read from stickers/ (scripts/upload_stickers.sh imports stickers-dist); clients take stickers only from the gateway

# Presence (presence.go, server_presence.go)
Hub first connection / last disconnect → presenceHook → RedisPresence.Changed → SETBIT im:online:{node} <numeric uid> (uid < 2^27; non-numeric skipped)
Every 30 s → rebuild the whole bitmap from the Hub (SET tmp key + RENAME, 90 s TTL, so a dead gateway expires); graceful shutdown → DEL
HTTP /presence?uids= (≤ 500) → local Hub first, then pipelined GETBIT on every im:online:* key (SCAN, cached 10 s) → {"online":[...]}
Admin stats online_users → BITOP OR of all node bitmaps + BITCOUNT (cluster-wide); without Redis everything uses the local Hub
KMP PresenceRepositoryImpl → ref-counts watched UIDs, polls /presence every 30 s while connected (new UID → immediate fetch) → LocalPresenceLookup → UserAvatar(showPresence) dot + PresenceText (friends, group members, friend info, DM top bar)

# Message history (CmdHistory)
CmdHistory    → Router.handleHistory(ctx, …)    → LogicClient.QueryHistory (gRPC) or MessageStore.QueryHistory (local)
             → sender.Send(historyMsg)        → sender.Send(completion) with Seq=delivered count

# Message persistence (Kafka, Phase 3)
CmdChat       → Router.handleChat(ctx, …)     → deliver + ACK (hot path, unchanged)
             → persist queue → batcher (200 msgs / 10ms) → Kafka or MySQL SaveBatch
             → Kafka "im.message.persist" → mq.Consumer → MySQL SaveBatch

# Group chat (Phase 4)
CmdChat (ChatType=Group) → Router.handleChat → fanoutGroup(ctx, sender, msg)
                         → GroupStore.GetMembers → for each member: send or routeOrStoreOffline
                         → UnreadTracker.Increment (all members except sender, keyed by group ID so clients map it to the group conversation)
Chatroom (groups.kind = 'chatroom', created only via server API groups/create type=chatroom; chatroom.go):
  fanout uses deliverOnline (local, else forwardTransient; GrpcGatewayServer drops via Router.OnlineOnly) — no offline, no unread
  hidden from GetUserGroups; client join / invite → ErrChatroomManaged (403); Router.isChatroom caches kind per group ID

# Read receipt & unread count (Phase 4)
CmdReadReceipt → Router.handleReadReceipt → UnreadTracker.MarkRead(reader, peer or group ID)
               → forward receipt to peer (local or cross-gateway via hash ring); group receipts are not forwarded
CmdUnreadCount → Router.handleUnreadCount → UnreadTracker.GetCounts(uid) → JSON response (complete table: the client zeroes conversations not listed)
(the gateway never uses Logic's unread RPCs — increment, mark-read and query must hit the same tracker)

# File upload/download (Phase 4)
HTTP /upload   → Server.HandleUpload      → JWT validate → ObjectStore.Put(fileID, data, mime)
                                          → Thumbnail generation (images, max 4096px, 200px output)
HTTP /file     → Server.HandleDownload    → JWT validate → files-row ACL (owner, file_refs conversation member, or admin role; no row = legacy, any logged-in user)
  → direct upload enabled: 302 to presigned GET; otherwise ObjectStore.Get + http.ServeContent (Range)

# Direct-to-OSS upload (object_storage.public_endpoint set; clients fall back to /upload on 501)
HTTP /file/presign  → pending files row + MinioStore.PresignPut (Content-Type + Content-Length signed) → client PUTs to OSS
HTTP /file/complete → Stat size check + sniff head → MarkFileReady → async thumbnail → same JSON as /upload
CmdFile / CmdForward → Router.authorizeFileMessage → sender must be able to access content.file_id → AddFileRef(convKey)
Server.StartFileJanitor → deletes pending files older than 24h

# Fulltext search (Phase 4)
CmdSearch      → Router.handleSearch     → MessageStore.SearchMessages(params) → paginated results + completion signal
HTTP /search   → Server.HandleSearch     → JWT validate → Router.Search → JSON response

# Message recall (Phase 5)
CmdRecall      → Router.handleRecall → validate target + sender + Seq (original MsgID)
               → msgStore.RecallMessage(msgID, fromUID) → MySQL marks recalled=1
               → recall notification to peer (local / cross-gateway / offline)
               → sendRecallError on failure — no ACK, no persistence for recall itself

# Transient signal (online-only; e.g. synced playback control, app-defined notifications)
CmdSignal (25) → Router.handleSignal → chat_type=1: to = uid (all online devices); otherwise to = group ID, sender must be a member
               → Router.SendSignal (also the server-side entry point) → deliverTransient: sendLocal, else forwardTransient (GrpcForwarder) — never StoreOffline
               → content must be {"type":"<ns>.<name>","data":{...}} (proto.EncodeSignal / ParseSignal); untyped signals are dropped
               → group members come from a 3 s per-node cache (memberCache, cleared on local join/leave/invite/kick)
               → CmdTyping shares deliverTransient, so typing also crosses gateways
               → no ACK, no unread, no persistence; GrpcGatewayServer drops transient msgs it can't deliver

# Server API — embeddable IM channel (internal/serverapi, docs/16-integration-guide.md; needs MySQL)
POST /server/v1/<path> → API.ServeHTTP → authenticate: X-App-Id + X-Timestamp (±5 min) + X-Nonce (Redis SETNX im:serverapi:nonce:<app>:<nonce>, or memory)
               + X-Signature = hex(HMAC-SHA256(secret, METHOD\nPATH\nTS\nNONCE\nBODY)) → JSON, errors {"error":...}
               → users/import|token|revoke|disable|delete, groups/create|get|members/add|members/remove|dismiss, messages/send, signals/send, tokens/verify, reports/list|get|resolve
               → users/import with avatar_file_id (must be the user's own ready image) marks the file public (/avatar/{id}); reports/resolve ban = SetAccountDisabled + MarkBanned (app handles its own admins)
               → users referenced by {uid} or {external_id} (users.external_id, per app); system sender = sys:<app_id> (skips block / membership checks)
               → credentials are console-managed only: appauth apps + app_api_keys (HMAC, X-Key-Id optional); no static config or env secrets; engine snapshot reloads on console change (NotifyReload) and every 15 s
               → Server.IssueToken / VerifyToken / RevokeTokens (token_version) / SetAccountDisabled / DeleteAccount; Router.SendMessage / SendSignal / NotifyGroup

# Webhooks (internal/webhook; Kafka transport not implemented; targets = console apps via appauth.Engine.ActiveApps, Dispatcher reconciles every 5 s)
Router persistAsync → MessageEvents.MessageSent; recall → MessageRecalled; WrapGroupStore → member_joined / member_left / dismissed;
presence hook → user.online / offline; moderation.OnReport → report.created
               → Publisher (non-blocking, 10k buffer) → Queue: Redis Stream im:webhook:{app} (group "dispatch", XAUTOCLAIM after 2 min) or memory
               → Dispatcher POST, headers X-IM-Event / X-IM-Delivery / X-IM-Timestamp / X-IM-Signature = hex(HMAC(secret, TS\nBODY))
               → non-2xx / 5 s timeout → retry ZSET + payload HASH (Lua claim), backoff 2^n s capped at 1 h, for 24 h → dead LIST
before_send_url (per app: sender's connection X-App-Id → AppHooks) → Router.rejectedByHook (after the block check in chat / forward) → sync POST, {"allow":false} → ACK {"error":"rejected"}; fails open

# Integrating apps — e.g. Paircast (server lives in the Paircast repo, server/)
App backend → pkg/imserver (separate Go module github.com/chaishuanzhu/GO-IM/pkg/imserver, stdlib only; main module uses it via replace ./pkg/imserver)
               → the app owns its users: app login → users/import (external_id) + users/token → returns IM url/uid/token to the client
               → app APIs use the app's own session (or tokens/verify on the IM token); reports/* for the app's moderation console
               → groups/* for app-level rooms (type chatroom: app-managed members, online-only delivery, no unread, hidden from group lists); signals/send "<app>.<name>" for realtime state; webhooks for IM-side changes

# Multi-gateway forwarding (Phase 4)
routeOrStoreOffline → HashRing.Get(targetUID) → if peer owns: GrpcForwarder.Forward(ctx, uid, msg)
                    → GrpcGatewayServer.ForwardMessage → local deliver or StoreOffline
                    → fallback: local StoreOffline on forward failure
```

### Component responsibilities

| Component | File | Role |
|-----------|------|------|
| `App` | `cmd/gateway/main.go` | Wires everything together; owns `ClientRegistry`, `Server`, `Config`. Supports dual-transport (WebSocket + gnet TCP) startup via `transport` config. |
| `Server` | `internal/gateway/server.go`, `server_account.go` | HTTP handlers: `/login` (JWT issue), `/register` (email code), `/auth/email-code`, `/password/reset`, `/user/*` profile + search, `/avatar/`, `/stickers/`, `/online`, `/health`, group CRUD, upload/download, search, unread. Depends on `ClientRegistry` (not concrete `*Hub`). Also owns `StartGNet()` for gnet TCP server. |
| `Hub` | `internal/gateway/hub.go` | Implements `ClientRegistry` + `OfflineStore`. Connection registry (`map[UID][]*Client`, one entry per device) + offline message queue (in-memory, max 1000/user). `DevicePolicy` (`single` / `per_platform` / `unlimited`) decides which existing connections a new one kicks (`CmdKick`); the same `device_id` reconnecting is replaced silently. `Count()` counts users, not connections. All methods accept `context.Context`. |
| `ClientRegistry` | `internal/gateway/interfaces.go` | Interface for connection management: `Register`, `Unregister`, `Get` (latest connection), `GetAll` (every device), `IsOnline`, `OnlineUsers`, `Count`. Implemented by `*Hub`; Redis impl planned. |
| `OfflineStore` | `internal/gateway/interfaces.go` | Interface for offline message queues: `StoreOffline`, `DrainOffline`. Implemented by `*Hub` (in-memory) and `*RedisOfflineStore` (Redis-backed, with in-memory fallback). |
| `RedisOfflineStore` | `internal/gateway/redis_store.go` | Redis-backed `OfflineStore` using Redis Lists + Lua scripts for atomic push/trim and drain. Falls back to an in-memory `OfflineStore` on Redis failure. |
| `DedupCache` | `internal/gateway/dedup.go` | Message deduplication by `fromUID:seq` key. Prevents duplicate delivery on client retry. |
| `Router` | `internal/gateway/router.go` | Message dispatch: heartbeat, chat delivery (validate → dedup → rate limit → push/store), group fan-out, offline drain, history, read receipts, unread count, search, group CRUD, message recall (CmdRecall). Depends on `ClientRegistry` + `OfflineStore` + `repo.MessageStore` (optional) + `mq.Producer` (optional) + `GroupStore` + `UnreadTracker` + `HashRing` + `Forwarder`. |
| `Client` | `internal/gateway/client.go` | Per-connection wrapper. Uses `Transport` interface instead of concrete `*websocket.Conn`. `WriteLoop()` drains the `send` channel to `transport.Write()`. Read paths differ by transport (wsReadPump for WebSocket, GnetHandler.OnTraffic for TCP). |
| `Transport` | `internal/gateway/transport.go` | Interface: `Close() error` + `Write([]byte) error`. Allow Client to work with any underlying connection type. |
| `wsTransport` | `internal/gateway/transport_ws.go` | WebSocket Transport: wraps `*websocket.Conn`, Write → `WriteMessage(BinaryMessage)`. |
| `gnetTransport` | `internal/gateway/transport_gnet.go` | gnet TCP Transport: wraps `gnet.Conn`, Write → `AsyncWrite`. |
| `GnetHandler` | `internal/gateway/gnet_handler.go` | gnet `EventHandler`: `OnOpen` (pending state), `OnClose` (cleanup), `OnTraffic` (frame decode + dispatch). Also: `WorkerPool`, heartbeat checker, `connMap` (gnet.Conn → *Client). |
| `server_ws.go` | `internal/gateway/server_ws.go` | WebSocket-specific code: `HandleWS`, `wsReadPump`, `wsPingLoop`. Extracted from server.go and client.go. |
| `proto.Message` | `api/proto/message.pb.go` (generated) | Protobuf-generated message struct for all communication — control (heartbeat/ACK/login) and data (chat) share the same shape. `Cmd` field discriminates. Constants and `Validate()` in `api/proto/message.go`. |
| `serverapi.API` | `internal/serverapi/` | Server API for embedding apps (`/server/v1/*`): HMAC auth against appauth API keys + nonce store (`auth.go`), handlers (`api.go`). |
| `webhook` | `internal/webhook/` | `Publisher` + `Queue` (Redis Stream / memory) + `Dispatcher` (signed POST, retries, dead letters) + event adapters (`events.go`) + synchronous `BeforeSend`. |
| `imserver.Client` | `pkg/imserver/` | Public Go SDK (own module `github.com/chaishuanzhu/GO-IM/pkg/imserver`, stdlib only) for the server API (signing, every endpoint) and webhook verification (`VerifyWebhook`, `ParseWebhook`). |
| `snowflake.Generator` | `internal/pkg/snowflake/snowflake.go` | Globally unique, time-sortable message IDs |
| `jwt.Manager` | `internal/pkg/jwt/jwt.go` | HS256 token issue/validate for auth |
| `configs.Config` | `configs/config.go` | JSON config loading with `Default()` fallback |
| `repo.UserStore` | `internal/repo/repo.go` | Interface for user persistence: `Create`, `GetByUID`. Implemented by `*MySQLStore`. |
| `repo.MessageStore` | `internal/repo/repo.go` | Interface for message history persistence: `Save`, `QueryHistory`, `SearchMessages`, `RecallMessage`. Implemented by `*MySQLStore`. |
| `MySQLStore` | `internal/repo/mysql.go` | MySQL-backed `UserStore` + `MessageStore` implementation using `database/sql`. Auto-creates `users` and `messages` tables on init. Disabled when `mysql.enabled: false` (default). |
| `mq.Producer` | `internal/mq/producer.go` | Publishes messages to Kafka for async persistence (Phase 3). Fire-and-forget — failures are logged but never block the hot path. Disabled when `kafka.enabled: false` (default). |
| `mq.Consumer` | `internal/mq/consumer.go` | Kafka consumer that reads from `im.message.persist`; uses optional `repo.BatchMessageStore` for one multi-row INSERT per batch, then commits offsets. Runs in the Logic service (`cmd/logic/`). |
| `LogicClient` | `internal/gateway/grpc_client.go` | gRPC client for the Logic service. Used for synchronous queries (history, user lookup). Falls back to local `MessageStore` when gRPC is disabled. |
| `Logic Server` | `internal/logic/server.go` | gRPC server implementing `proto.LogicServer`. Provides `QueryHistory` and `GetUser` RPCs backed by MySQL. |
| `RateLimiter` | `internal/gateway/rate_limiter.go` | Per-UID token-bucket rate limiting with background stale-bucket cleanup. |
| `GroupStore` | `internal/gateway/group_store.go` | Interface: Create, AddMember, RemoveMember, GetMembers, IsMember, GetUserGroups, Get. `InMemoryGroupStore` is the default impl with snowflake group IDs; MySQL-backed impl planned for Phase 5. |
| `Group` | `internal/gateway/group_store.go` | Data model: ID (`g_123456`), Name, OwnerUID, Members map, CreatedAt. Empty groups are auto-deleted on last member removal. |
| `UnreadTracker` | `internal/gateway/unread_tracker.go` | Interface: Increment, MarkRead, GetCounts, GetCount. `InMemoryUnreadTracker` uses uid→{peerUID→count} two-level map; `RedisUnreadTracker` (`unread_redis.go`, hash `im:unread:{uid}`, 30-day TTL, in-memory fallback) is used whenever Redis is configured so all gateways and devices share counts. Self-messages are silently ignored. |
| `ObjectStore` | `internal/gateway/object_store.go` | Interface: Put, Get, Delete. `InMemoryObjectStore` for dev/test; `MinioStore` for S3-compatible MinIO with auto-bucket creation and Ping health check. |
| `Thumbnail` | `internal/gateway/thumbnail.go` | Image thumbnail generation: CatmullRom scaling, 200px max dimension, JPEG 80% output. Supports JPEG/PNG/GIF/WebP. Decompression bomb defense (max 4096px source). `ImageDimensions()` and `IsImageMIME()` helpers. |
| `HashRing` | `internal/gateway/hashring.go` | Consistent hashing with CRC32 + 150 virtual nodes per physical node. Thread-safe Add/Remove/Get. Used for UID→Gateway node routing in multi-node clusters. |
| `Forwarder` | `internal/gateway/grpc_forwarder.go` | Interface for cross-node message delivery. `GrpcForwarder` implements it via gRPC with lazy connection (double-checked locking), auto-eviction on RPC failure, configurable dial/rpc timeouts. Dynamic peer management: `AddPeer`, `RemovePeer`, `PeerAddrs`. |
| `GrpcGatewayServer` | `internal/gateway/grpc_server.go` | gRPC server implementing `proto.GatewayServer.ForwardMessage`. Receives forwarded messages from peer Gateways, delivers locally or stores offline. |
| `ClusterManager` | `internal/gateway/cluster.go` | Dynamic multi-gateway clustering: health checks peers via gRPC probes, removes/re-adds unhealthy/healthy nodes to the hash ring. Supports Redis service discovery (`SETEX` heartbeat + `KEYS` scan) as an alternative to static `peer_addrs`. Manages `HashRing` + `GrpcForwarder` synchronization. |
| `StabilityConfig` | `configs/config.go` | Operational settings: max_connections, HTTP timeouts (read/write/idle), shutdown_timeout, pprof toggle. |
| `Recovery` | `internal/gateway/server.go` | HTTP middleware: catches panics in handlers, logs stack, returns 500. Prevents single-connection panics from crashing the server. |

### Key design decisions (documented in `docs/01-architecture-design.md`)

- **`msg.From` is server-set**: The client's claimed sender is ignored; `readPump` overwrites it with the authenticated UID. This is a security feature, not a bug.
- **Online push, offline pull**: Online users receive messages in real-time via WebSocket; offline users get messages delivered when they reconnect and send `CmdOffline`.
- **Multi-device** (`docs/12-multi-device.md`): clients report `device_id` + `platform` (WS query, or JSON `CmdLogin` content on TCP). Router delivers to every device of the recipient (`deliverToUser`) and mirrors the sender's own chat / recall / edit / forward / read receipt to the sender's other local devices (`syncToOwnDevices`); ACK goes only to the sending connection. Dedup is keyed per device. Phase-1 limit: offline or other-gateway own devices don't get the mirror (planned sync timeline).
- **Snowflake IDs**: 10-bit worker + 12-bit sequence, epoch 2024-01-01. With Redis, each instance leases its worker ID (`snowflake.NewLeased`, keys `im:snowflake:worker:<id>`; gateway 16–511, logic 512–1023) so rolling-update pods never share one; without Redis the configured `snowflake.worker_id` (gateway 1) / `logic.worker_id` (2) is used.
- **Rolling updates**: k8s gateway/logic use `RollingUpdate` (maxSurge 1, maxUnavailable 0). Old and new versions run side by side briefly, so schema changes must be backward compatible (add first, drop in a later release).
- **No persistence by default**: Everything is in-memory — restart loses all state. MySQL persistence is available via `mysql.enabled: true` in config (see `internal/repo/`). Message history query (CmdHistory) requires MySQL.

## Phase history

### Phase 2 — complete (2026-07-18)

Phase 1 (2026-07-17) resolved 15 of 19 code-review issues. Phase 2 extended the system across 3 workstreams. See `docs/04-phase1-implementation.md` and `docs/05-phase2-completion.md`.

| # | Task | Status |
|---|------|--------|
| 1 | **Unit tests** — 85 tests across 7 packages + 5 integration tests | ✅ |
| 2 | **Interface abstractions** — `ClientRegistry` and `OfflineStore` interfaces extracted | ✅ |
| 3 | **Context propagation** — `context.Context` threaded through HTTP → Server → readPump → Router → Hub | ✅ |
| 4 | **Redis storage** — Redis-backed `OfflineStore` with Lua scripts + in-memory fallback | ✅ |
| 5 | **Protobuf** — Replace JSON with protobuf binary serialization | ✅ |
| 6 | **gnet TCP** — Dual-transport: WebSocket + raw TCP via `Transport` interface | ✅ |
| 7 | **CmdHistory** — Message history via `MessageStore` interface, paginated | ✅ |
| 8 | **MySQL repo** — `UserStore` + `MessageStore` interfaces + `MySQLStore` with `database/sql` | ✅ |
| 9 | **gnet handler tests** — 27 tests: WorkerPool, OnOpen, OnClose, handleLogin, processFrame, OnTraffic | ✅ |
| 10 | **TCP integration tests** — 3 e2e tests: mixed transport, offline delivery, heartbeat | ✅ |
| 11 | **Protocol fix** — gnet outbound messages: 4-byte big-endian length prefix | ✅ |

### Phase 3 — gRPC + Kafka (2026-07-18)

| # | Task | Status |
|---|------|--------|
| 1 | **Kafka infrastructure** — Apache Kafka 3.9 in KRaft mode, `segmentio/kafka-go` client | ✅ |
| 2 | **gRPC proto definitions** — `logic.proto` (QueryHistory, GetUser) + `gateway.proto` (ForwardMessage) | ✅ |
| 3 | **KafkaProducer** — Fire-and-forget publish to `im.message.persist`, never blocks hot path | ✅ |
| 4 | **Logic service** (`cmd/logic/`) — standalone gRPC server + Kafka consumer, batch-writes to MySQL | ✅ |
| 5 | **gRPC client** — Gateway calls Logic for `QueryHistory`, falls back to local `MessageStore` | ✅ |
| 6 | **Tests** — 7 new tests: Kafka producer (4), gRPC client (2), Logic server + consumer (5) | ✅ |

Phase 3 refinements:
- **`context.WithoutCancel`**: Prevents shutdown cancellation from dropping in-flight Kafka/MySQL persistence.
- **Malformed message commit**: Independent 2s timeout context for committing poison messages.
- **Config separation**: `logic.listen_addr` independent of `grpc.addr`.

### Phase 4 — Group chat + Rich media + Multi-gateway (2026-07-19)

See `docs/06-phase4-completion.md` for the full report.

| # | Task | Status |
|---|------|--------|
| 1 | **Group chat** — `GroupStore` + `InMemoryGroupStore`, HTTP CRUD APIs, fan-out delivery with dedup/ACK/persist | ✅ |
| 2 | **Read/unread tracking** — `UnreadTracker` + `InMemoryUnreadTracker`, CmdReadReceipt + CmdUnreadCount protocol | ✅ |
| 3 | **Object storage** — `ObjectStore` interface, `InMemoryObjectStore` + `MinioStore` (S3), HTTP upload/download with JWT | ✅ |
| 4 | **Image thumbnails** — CatmullRom scaling, JPEG/PNG/GIF/WebP, 200px, decompression bomb defense (max 4096px) | ✅ |
| 5 | **Fulltext search** — CmdSearch protocol, `repo.SearchMessages`, cursor pagination, HTTP API | ✅ |
| 6 | **Multi-gateway** — `HashRing` (CRC32, 150 replicas), `GrpcForwarder` (lazy dial, auto-eviction), `GrpcGatewayServer` | ✅ |
| 7 | **Stability** — HTTP timeouts, graceful shutdown, pprof, panic recovery, persist semaphore (max 64) | ✅ |
| 8 | **User registration** — bcrypt password hashing, duplicate detection, dev_mode toggle | ✅ |
| 9 | **Tests** — 183 total (all passing), +91 Phase 4 tests across 12 test files | ✅ |

Phase 4 refinements:
- **Batch persistence**: Gateway uses a bounded configurable queue, size/time batcher (default 200 messages / 10ms), and 2 batch writers. MySQL uses multi-row `INSERT IGNORE`; shutdown drains queued tasks before closing.
- **Dedup Mark AFTER delivery**: `dedup.Mark` called only after successful online delivery — buffer-full failures leave the client free to retry.
- **`routeOrStoreOffline` fallback chain**: Hash ring → gRPC forward → local offline store. Each layer degrades gracefully.
- **Thumbnail decompression bomb defense**: Images > 4096px skip thumbnail generation.
- **`SetRateLimit` goroutine leak fix**: Calls `rl.Stop()` on the old limiter before creating a new one.

### Phase 5 — Group chat protocol + Dynamic clustering (2026-07-20)

| # | Task | Status |
|---|------|--------|
| 1 | **Group WS/TCP protocol** — CmdGroupCreate/Join/Leave/Info/List (12-16), router handlers | ✅ |
| 2 | **MySQL group persistence** — `groups` + `group_members` tables, `MySQLGroupStore` in gateway + logic | ✅ |
| 3 | **Group notifications** — `sendGroupNotification` for member_joined/member_left | ✅ |
| 4 | **Dynamic clustering** — `ClusterManager` with gRPC health probes + Redis service discovery (`SETEX` heartbeat, `KEYS` scan, peer reconciliation) | ✅ |
| 6 | **Message recall** — `CmdRecall` (19), 2-min window, `RecallMessage` MySQL store (recalled column + migration), `handleRecall` router handler, recall notification to peer (online/offline/cross-gateway) | ✅ |

### Embeddable IM channel (2026-11)

GO-IM as an IM channel for other apps; see `docs/16-integration-guide.md`.

| # | Task | Status |
|---|------|--------|
| 1 | **Server-side safety** — block enforcement, account checks on connect, typed `CmdSignal` + member cache | ✅ |
| 2 | **Server API** — `internal/serverapi` (app_id + HMAC, external users, tokens, groups, messages, signals) + OpenAPI | ✅ |
| 3 | **Go SDK** — `pkg/imserver` | ✅ |
| 4 | **Webhooks** — Redis Stream / memory queue, signed delivery, retries, dead letters, optional `before_send` (Kafka transport not implemented) | ✅ |
| 5 | **Paircast split** — media library + watch rooms moved out of GO-IM into the Paircast repo (`server/`), built on the server API; `gateway.media` removed | ✅ |

### Current test coverage

```
358 passed, 0 failed, 21 skipped (MySQL / Kafka not running)
```

| Package | Tests | Notes |
|---------|-------|-------|
| `internal/gateway` | 288 | hub + router + gnet_handler + redis_store + grpc_client + grpc_gateway + hashring + group_store + unread_tracker + object_store + thumbnail + router_read_receipt + router_group + server + cluster + router_recall + multi_device(14) + signal + hooks + block |
| `internal/serverapi` | 4 | signed API end to end + SDK round trip |
| `internal/webhook` | 6 | publish / dispatch / retry / dead letter / before_send (miniredis) |
| `internal/moderation` | 3 | blocks + reports |
| `internal/logic` | 4 | gRPC server + consumer (1 skipped without MySQL) |
| `internal/mq` | 15 | producer + consumer (2 skipped without Kafka) |
| `internal/observability` | 7 | metrics |
| `internal/pkg/jwt` | 8 | sign/validate, expiry, tampering, malformed, claims window, multi-user |
| `internal/pkg/snowflake` | 13 | uniqueness, monotonic, worker ID, leasing, timestamp extraction, overflow |
| `internal/repo` | 21 | MySQL CRUD + history + pagination + external users (18 skipped when MySQL not running) |
| `configs` | 2 | config loading |
| `api/openapi` | 2 | spec parses; every gateway route documented |
| `cmd/gateway` | 6 | WebSocket + gnet TCP integration tests |

## Configuration

The server loads `configs/config.json`, falling back to `Default()` if the file doesn't exist. A missing file triggers a log message then uses defaults; a malformed file returns an error. See `configs/config.example.json` for a complete annotated example.

Default config values:
- Transport: `"websocket"` (options: `"websocket"`, `"gnet"`, `"both"`)
- HTTP: `:8080` (serves /login, /register, /auth/email-code, /password/reset, /user/*, /avatar/, /stickers/, /online, /health, /ws, /upload, /file, /search, /unread, /group/*, /friend/*, /admin/*, /swagger/)
- TCP: `:8081` (gnet raw TCP, port used when transport is "gnet" or "both")
- JWT secret: `"change-me-in-production"`, 7-day expiration, HS256
- Snowflake worker ID: 1
- Heartbeat: 30s interval, 3 max failures (WebSocket uses Ping/Pong; gnet uses application-level `CmdHeartbeat`)
- Connection: pong wait 60s, ping period 54s, max message 65536 bytes, send buffer 256, offline queue 1000/user
- Rate limit: enabled, 10 msg/s per user, burst 20
- WebSocket origins: empty list = allow all (development mode)
- gnet: num_event_loops 0 (auto), worker_pool_size 0 (auto)
- MySQL: `enabled: false`, `dsn: ""` — enable for message history (CmdHistory) and user persistence. When enabled the gateway retries the connection for `startup_timeout` (60s; host reboots start all containers at once) and then exits so the restart policy retries; `optional: true` instead continues without persistence and `/health` reports `mysql` unhealthy (`status: degraded`)
- Kafka: `enabled: false`, `brokers: ["localhost:9092"]`, `topic: "im.message.persist"`
- Logic gRPC: `addr: ""` (empty = Gateway uses local MessageStore), `listen_addr: ""` (empty = Logic binds `:50051`)
- gRPC server: `addr: ""` (empty = disabled, set `:50050` with node_id + peer_addrs for multi-gateway)
- gRPC discovery: `mode: ""` (empty or "static" = use peer_addrs; "redis" = Redis service discovery with TTL heartbeat)
- Auth: `dev_mode: true` (no password required; set false for production with MySQL); `multi_device: "single"` (one connection per user; `per_platform` = one phone + one desktop + one web, `unlimited` = no limit); `disable_registration: false`. Both `multi_device` and registration are only defaults — the admin console (`/admin/settings`) writes MySQL `system_settings`, which wins; other gateways pick changes up within 30 s (`SettingsManager`)
- Admins: `admin_uids: []` (promoted at startup), `admin_email: ""` (non-empty and unregistered → auto-created admin, initial password emailed, forced change on first login). Role is baked into the JWT at login, so changes need a re-login
- Mail: `enabled: false`; SMTP host/port/username/from in config, password only via env `GOIM_MAIL_PASSWORD` (k8s Secret `goim-infra` key `MAIL_PASSWORD`). Port 465 = implicit TLS, others STARTTLS. Without mail, codes are logged in dev_mode and the code endpoints return 503 otherwise
- Object storage: `enabled: false` (in-memory fallback), endpoint `localhost:9000`, bucket `im-files`, max_upload 10MB
- Server API: no `server_api` config node. Apps, API keys, `webhook_url` / `webhook_secret` / `webhook_events` / `before_send_url` are created in the console (`/console/`); users/token TTL cap = `jwt.expiration`. A legacy `server_api.apps` key only logs a warning. Needs MySQL
- Push (offline FCM/APNs for first-party client): `push.enabled: false` by default; `include_body`, `debounce_sec`, `rate_per_min`, FCM project / APNs topic·production; secrets via `GOIM_FCM_CREDENTIALS[_FILE]`, `GOIM_APNS_P12[_FILE]`, `GOIM_APNS_P12_PASSWORD`. HTTP `/device/push-token`. See `docs/17-client-sdk.md` §8
- Stability: `max_connections: 0` (unlimited), HTTP timeouts (read 10s, write 10s, idle 120s), `shutdown_timeout: 30s`, `pprof_enabled: false`, `swagger_enabled: true` (Swagger UI at `/swagger/`, spec embedded from `api/openapi/openapi.yaml`; off in the deploy configs). Every route added in `cmd/gateway/main.go` must also be added to the spec — `go test ./api/openapi/` fails otherwise

### Wire formats summary

- **gnet TCP**: `[4-byte big-endian uint32 length][N-byte protobuf payload]`. First message must be `CmdLogin` with JWT.
- **gRPC Gateway↔Logic**: HTTP/2 + protobuf. Service defs in `api/proto/logic.proto`.
- **gRPC Gateway↔Gateway**: `ForwardRequest(message + uid)` / `ForwardResponse(delivered + error)`. Service defs in `api/proto/gateway.proto`.
- **Kafka**: Protobuf binary values, Snowflake MsgID (8-byte big-endian) as key, topic `im.message.persist`.

### gRPC (Gateway ↔ Logic)

```
Gateway (gRPC client)                    Logic (gRPC server, :50051)
  │                                              │
  │── QueryHistory(uid, peer, before, limit) ──▶│── MySQLStore.QueryHistory()
  │◀── HistoryResponse(messages, delivered) ────│
  │                                              │
  │── GetUser(uid) ────────────────────────────▶│── UserStore.GetByUID()
  │◀── UserResponse(uid, username, found) ──────│
```

### Kafka (Gateway → Logic)

```
Gateway                                 Kafka                  Logic Service
  │                                      │                         │
  │── mq.Producer.Publish(msg) ──────▶│ im.message.persist      │
  │   (fire-and-forget, non-blocking)    │                         │
  │                                      │── mq.Consumer.Run ──▶│
  │                                      │   (batch write)        │── MySQLStore.Save()
```

### Multi-gateway gRPC (Gateway ↔ Gateway, Phase 4)

```
Gateway-A                               Gateway-B
  │                                      │
  │── GrpcForwarder.Forward(uid, msg) ─▶│
  │   (hash ring lookup → gRPC call)      │── GrpcGatewayServer.ForwardMessage
  │                                      │   (local deliver or StoreOffline)
  │◀── ForwardResponse(delivered) ──────│

ClusterManager (health check + discovery):
  Health: probePeer(addr) → mark healthy/unhealthy → HashRing.Add/Remove
  Redis:  SETEX im:gateway:node:{id} {addr} {ttl}  → heartbeat refresh
          KEYS im:gateway:node:*                    → discover peers
          reconcilePeers(found)                     → add new, remove stale
```

## Infrastructure

**All middleware and backing services MUST run as Docker containers.** This includes Redis, MySQL, and any future infrastructure (Kafka, ETCD, etc.). The Go gateway itself may run natively during development for fast iteration, but all dependencies are containerized via `docker-compose.yml`.

```bash
# Start all middleware dependencies
docker-compose up -d

# Stop and clean up
docker-compose down
```

## KMP UI

All client UI follows `kmp/designtoken.md` (implemented in `kmp/ui/designsystem`): colors via `MaterialTheme.colorScheme` roles, text via the 9 canonical typography roles, padding/gaps via `GoImSpacing`, sizes via `GoImSize` / `GoImDimens`, corners via `MaterialTheme.shapes`, inputs as 40dp borderless pills (`GoImTextField` / `SearchField` / `SearchEntry`; never raw `TextField` or `OutlinedTextField`), form buttons at the M3 default 40dp. On wide screens (≥ 840dp) nothing opens as a full-screen secondary page: details render in the right pane, chat info is a side panel, short forms are dialogs (`Presentation` = Page / Pane / Overlay). No raw `Color(...)`, `fontSize`, or off-scale `dp` in feature code.

## Release

Follow `ci/jenkins/README.md` → 「发布新版本」 exactly: update docs and version references first, merge to `main`, then push a `vX.Y.Z` tag on the `main` commit. Jenkins (`go-im-tags`) starts the build automatically — do not also start `go-im` by hand. Everything in the release (images, installers, Docker Hub overview) comes from the tagged commit.

## Go environment

This project uses Go 1.26.5 at `E:\develop\Golang1.26.5`. If `GOROOT` is set to a different (empty) directory, override it:

```bash
# In bash:
export GOROOT="E:/develop/Golang1.26.5"
# In PowerShell:
$env:GOROOT="E:\develop\Golang1.26.5"
```

The `.vscode/settings.json` should have `"go.goroot": "E:\\develop\\Golang1.26.5"` configured.
