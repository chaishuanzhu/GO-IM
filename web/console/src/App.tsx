import React, { useCallback, useEffect, useMemo, useState } from "react";
import {
  AlertTriangle,
  Box,
  Check,
  ChevronRight,
  Code2,
  Copy,
  KeyRound,
  LayoutDashboard,
  LogOut,
  MessageSquare,
  Plus,
  RefreshCw,
  Search,
  ShieldAlert,
  ShieldCheck,
  Smartphone,
  Trash2,
  Users,
  X,
  Zap,
} from "lucide-react";
import {
  api,
  getToken,
  setToken,
  type ApiKeyItem,
  type AppRecord,
  type AuditLog,
  type ClientIdentity,
  type ConsoleUser,
  type ImUserView,
  type OverviewStats,
  type PlatformType,
} from "./api";

type NavPage =
  | "overview"
  | "developers"
  | "apps"
  | "audit"
  | "app_overview"
  | "app_clients"
  | "app_keys"
  | "app_users"
  | "app_quickstart";

type DrawerKind =
  | null
  | "create_dev"
  | "create_app"
  | "add_client"
  | "create_key"
  | "import_user";

function fmtTime(ts: number): string {
  if (!ts) return "—";
  const d = new Date(ts > 1e12 ? ts : ts * 1000);
  return d.toLocaleString("zh-CN", {
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  });
}

function StatusDot({ active }: { active: boolean }) {
  return (
    <span
      className={`inline-block h-2 w-2 rounded-full ${
        active ? "bg-emerald-400" : "bg-zinc-600"
      }`}
    />
  );
}

function WebhookSettings({
  app,
  onSaved,
  onError,
}: {
  app: AppRecord;
  onSaved: () => void;
  onError: (msg: string) => void;
}) {
  const [url, setUrl] = useState(app.webhook_url || "");
  const [events, setEvents] = useState(app.webhook_events || "");
  const [beforeSend, setBeforeSend] = useState(app.before_send_url || "");
  const [secret, setSecret] = useState("");
  const [saving, setSaving] = useState(false);
  const inputCls =
    "w-full rounded-md border border-zinc-700 bg-zinc-950 px-2.5 py-1.5 text-xs text-zinc-200 placeholder:text-zinc-600";

  const save = async () => {
    setSaving(true);
    try {
      await api.updateApp(app.app_id, {
        webhook_url: url.trim(),
        webhook_events: events.trim(),
        before_send_url: beforeSend.trim(),
        ...(secret.trim() ? { webhook_secret: secret.trim() } : {}),
      });
      setSecret("");
      onSaved();
    } catch (e) {
      onError(e instanceof Error ? e.message : "保存失败");
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className="rounded-xl border border-zinc-800 bg-zinc-900/30 p-5 space-y-4">
      <div>
        <h2 className="text-sm font-medium">Webhook 与发送前回调</h2>
        <p className="mt-1 text-[11px] text-zinc-500">
          事件异步 POST 到 webhook_url，用 webhook_secret 签名；before_send_url 在用户发消息前同步调用，可拒绝消息。
          配置任一地址时必须设置签名密钥。
        </p>
      </div>
      <label className="block space-y-1.5">
        <span className="text-xs text-zinc-300">webhook_url</span>
        <input
          className={inputCls}
          value={url}
          onChange={(e) => setUrl(e.target.value)}
          placeholder="https://your-backend.example/im/webhook"
        />
      </label>
      <label className="block space-y-1.5">
        <span className="text-xs text-zinc-300">订阅事件（逗号分隔，留空 = 全部）</span>
        <input
          className={inputCls}
          value={events}
          onChange={(e) => setEvents(e.target.value)}
          placeholder="group.member_left,group.dismissed"
        />
      </label>
      <label className="block space-y-1.5">
        <span className="text-xs text-zinc-300">
          webhook_secret
          <span className="ml-2 text-[11px] text-zinc-500">
            {app.webhook_secret_set ? "已设置（留空保持不变）" : "未设置"}
          </span>
        </span>
        <input
          type="password"
          className={inputCls}
          value={secret}
          onChange={(e) => setSecret(e.target.value)}
          placeholder={app.webhook_secret_set ? "输入新密钥以替换" : "输入签名密钥"}
          autoComplete="new-password"
        />
      </label>
      <label className="block space-y-1.5">
        <span className="text-xs text-zinc-300">before_send_url（可选，同步回调，超时放行）</span>
        <input
          className={inputCls}
          value={beforeSend}
          onChange={(e) => setBeforeSend(e.target.value)}
          placeholder="https://your-backend.example/im/before-send"
        />
      </label>
      <div className="flex justify-end">
        <button
          type="button"
          disabled={saving}
          onClick={() => void save()}
          className="rounded-md bg-indigo-500 px-3 py-1.5 text-xs font-medium text-white hover:bg-indigo-400 disabled:opacity-50"
        >
          保存 Webhook 配置
        </button>
      </div>
    </div>
  );
}

export default function App() {
  const [user, setUser] = useState<ConsoleUser | null>(null);
  const [usedApps, setUsedApps] = useState(0);
  const [authMode, setAuthMode] = useState("off");
  const [loadingAuth, setLoadingAuth] = useState(true);

  // Login form
  const [loginEmail, setLoginEmail] = useState("admin@goim.local");
  const [loginPassword, setLoginPassword] = useState("");
  const [loginErr, setLoginErr] = useState("");
  const [loginBusy, setLoginBusy] = useState(false);

  // Force change password
  const [oldPw, setOldPw] = useState("");
  const [newPw, setNewPw] = useState("");
  const [pwErr, setPwErr] = useState("");

  // Navigation & data
  const [page, setPage] = useState<NavPage>("overview");
  const [overview, setOverview] = useState<OverviewStats | null>(null);
  const [developers, setDevelopers] = useState<ConsoleUser[]>([]);
  const [apps, setApps] = useState<AppRecord[]>([]);
  const [selectedAppId, setSelectedAppId] = useState("");
  const [audits, setAudits] = useState<AuditLog[]>([]);
  const [auditFilter, setAuditFilter] = useState("");

  // Selected app workspace data
  const [clients, setClients] = useState<ClientIdentity[]>([]);
  const [keys, setKeys] = useState<ApiKeyItem[]>([]);
  const [imUsers, setImUsers] = useState<ImUserView[]>([]);
  const [userSearch, setUserSearch] = useState("");
  const [appSearch, setAppSearch] = useState("");
  const [codeLang, setCodeLang] = useState<"kmp" | "ios" | "go" | "curl">("kmp");

  // Simulator
  const [simPlat, setSimPlat] = useState<PlatformType>("ios");
  const [simPkg, setSimPkg] = useState("com.goim.kmp");
  const [simResp, setSimResp] = useState<{ allowed: boolean; code: string } | null>(null);

  // Toast / one-time secrets / Drawer
  const [toast, setToast] = useState<{ type: "ok" | "err"; msg: string } | null>(null);
  const [drawer, setDrawer] = useState<DrawerKind>(null);
  const [oneTimeSecret, setOneTimeSecret] = useState<{ label: string; value: string } | null>(null);
  const [copied, setCopied] = useState("");

  // Drawer form fields
  const [fDevEmail, setFDevEmail] = useState("");
  const [fDevNick, setFDevNick] = useState("");
  const [fDevQuota, setFDevQuota] = useState("5");

  const [fAppName, setFAppName] = useState("");
  const [fAppDesc, setFAppDesc] = useState("");
  const [fAppMulti, setFAppMulti] = useState<"single" | "per_platform" | "unlimited">("per_platform");
  const [fAppReg, setFAppReg] = useState(false);

  const [fCliPlat, setFCliPlat] = useState<PlatformType>("android");
  const [fCliIdent, setFCliIdent] = useState("");
  const [fCliRemark, setFCliRemark] = useState("");

  const [fKeyName, setFKeyName] = useState("");
  const [fKeyScopes, setFKeyScopes] = useState("users,groups,messages,signals,reports");

  const [fUserExt, setFUserExt] = useState("");
  const [fUserNick, setFUserNick] = useState("");

  const notify = (type: "ok" | "err", msg: string) => {
    setToast({ type, msg });
    window.setTimeout(() => setToast((cur) => (cur?.msg === msg ? null : cur)), 4000);
  };

  const copyText = async (val: string) => {
    try {
      await navigator.clipboard.writeText(val);
      setCopied(val);
      notify("ok", "已复制到剪贴板");
      setTimeout(() => setCopied(""), 1800);
    } catch {
      notify("err", "复制失败，请手动选中复制");
    }
  };

  const selectedApp = useMemo(
    () => apps.find((a) => a.app_id === selectedAppId) ?? apps[0] ?? null,
    [apps, selectedAppId]
  );

  const loadBootstrap = useCallback(async () => {
    if (!getToken()) {
      setLoadingAuth(false);
      return;
    }
    try {
      const me = await api.me();
      setUser(me.user);
      setUsedApps(me.used_apps);
      setAuthMode(me.app_auth_mode);
      if (me.user.role !== "super_admin") {
        setPage((p) =>
          p === "overview" || p === "developers" || p === "audit" ? "apps" : p
        );
      }
      const { apps: list } = await api.listApps();
      setApps(list);
      if (list.length > 0) {
        setSelectedAppId((prev) => prev || list[0].app_id);
      }
      if (me.user.role === "super_admin" && !me.user.must_change_password) {
        const [ov, devs, aud] = await Promise.all([
          api.overview(),
          api.listDevelopers(),
          api.listAuditLogs("", 50),
        ]);
        setOverview(ov);
        setDevelopers(devs.developers);
        setAudits(aud.logs);
      }
    } catch {
      setToken("");
      setUser(null);
    } finally {
      setLoadingAuth(false);
    }
  }, []);

  useEffect(() => {
    void loadBootstrap();
  }, [loadBootstrap]);

  const loadAppDetails = useCallback(async (appId: string, q = "") => {
    if (!appId) return;
    try {
      const [c, k, u] = await Promise.all([
        api.listClients(appId),
        api.listKeys(appId),
        api.listUsers(appId, q),
      ]);
      setClients(c.clients || []);
      setKeys(k.keys || []);
      setImUsers(u.users || []);
    } catch (e) {
      notify("err", (e as Error).message);
    }
  }, []);

  useEffect(() => {
    if (selectedApp && user && !user.must_change_password) {
      void loadAppDetails(selectedApp.app_id, userSearch);
    }
  }, [selectedApp?.app_id, user, userSearch, loadAppDetails]);

  const handleLogin = async (e: React.FormEvent) => {
    e.preventDefault();
    setLoginErr("");
    setLoginBusy(true);
    try {
      const res = await api.login(loginEmail, loginPassword);
      setToken(res.token);
      setUser(res.user);
      setOldPw(loginPassword);
      if (!res.user.must_change_password) {
        await loadBootstrap();
      }
    } catch (err) {
      setLoginErr((err as Error).message);
    } finally {
      setLoginBusy(false);
    }
  };

  const handleForceChangePassword = async (e: React.FormEvent) => {
    e.preventDefault();
    setPwErr("");
    try {
      await api.changePassword(oldPw, newPw);
      setOldPw("");
      setNewPw("");
      await loadBootstrap();
      notify("ok", "密码已更新");
    } catch (err) {
      setPwErr((err as Error).message);
    }
  };

  const logout = () => {
    setToken("");
    setUser(null);
    setApps([]);
    setOverview(null);
  };

  // --- Loading / Login / Force Password Views ---

  if (loadingAuth) {
    return (
      <div className="flex h-full items-center justify-center bg-zinc-950 text-sm text-zinc-400">
        正在加载 GO-IM 管理后台...
      </div>
    );
  }

  if (!user) {
    return (
      <div className="flex min-h-full items-center justify-center bg-zinc-950 p-6">
        <div className="w-full max-w-sm rounded-xl border border-zinc-800 bg-zinc-900/70 p-7">
          <div className="mb-6 flex items-center gap-3">
            <div className="flex h-9 w-9 items-center justify-center rounded-lg bg-indigo-500/15 text-indigo-400 ring-1 ring-indigo-500/30">
              <ShieldCheck className="h-5 w-5" />
            </div>
            <div>
              <h1 className="text-base font-semibold text-zinc-100">GO-IM Console</h1>
              <p className="text-xs text-zinc-400">多应用即时通讯管理后台</p>
            </div>
          </div>

          <form onSubmit={handleLogin} className="space-y-4">
            <div>
              <label className="mb-1.5 block text-xs font-medium text-zinc-300">
                账号邮箱
              </label>
              <input
                type="email"
                required
                value={loginEmail}
                onChange={(e) => setLoginEmail(e.target.value)}
                className="w-full rounded-lg border border-zinc-800 bg-zinc-950 px-3 py-2 text-sm text-zinc-100 outline-none focus:border-indigo-500"
                placeholder="admin@goim.local"
              />
            </div>
            <div>
              <label className="mb-1.5 block text-xs font-medium text-zinc-300">
                密码
              </label>
              <input
                type="password"
                required
                value={loginPassword}
                onChange={(e) => setLoginPassword(e.target.value)}
                className="w-full rounded-lg border border-zinc-800 bg-zinc-950 px-3 py-2 text-sm text-zinc-100 outline-none focus:border-indigo-500"
                placeholder="••••••••"
              />
            </div>
            {loginErr && (
              <div className="rounded-lg border border-red-500/30 bg-red-500/10 px-3 py-2 text-xs text-red-300">
                {loginErr}
              </div>
            )}
            <button
              type="submit"
              disabled={loginBusy}
              className="w-full rounded-lg bg-indigo-500 py-2 text-sm font-medium text-white hover:bg-indigo-400 disabled:opacity-50"
            >
              {loginBusy ? "登录中..." : "登录控制台"}
            </button>
          </form>
        </div>
      </div>
    );
  }

  if (user.must_change_password) {
    return (
      <div className="flex min-h-full items-center justify-center bg-zinc-950 p-6">
        <div className="w-full max-w-sm rounded-xl border border-zinc-800 bg-zinc-900/70 p-7">
          <h2 className="text-base font-semibold text-zinc-100">首次登录请修改初始密码</h2>
          <p className="mt-1 text-xs text-zinc-400">
            为了保障多应用凭证安全，修改密码后方可进入控制台。
          </p>
          <form onSubmit={handleForceChangePassword} className="mt-5 space-y-4">
            <div>
              <label className="mb-1.5 block text-xs text-zinc-300">当前初始密码</label>
              <input
                type="password"
                required
                value={oldPw}
                onChange={(e) => setOldPw(e.target.value)}
                className="w-full rounded-lg border border-zinc-800 bg-zinc-950 px-3 py-2 text-sm text-zinc-100 outline-none focus:border-indigo-500"
              />
            </div>
            <div>
              <label className="mb-1.5 block text-xs text-zinc-300">新密码（至少 6 位）</label>
              <input
                type="password"
                required
                minLength={6}
                value={newPw}
                onChange={(e) => setNewPw(e.target.value)}
                className="w-full rounded-lg border border-zinc-800 bg-zinc-950 px-3 py-2 text-sm text-zinc-100 outline-none focus:border-indigo-500"
              />
            </div>
            {pwErr && (
              <div className="rounded-lg border border-red-500/30 bg-red-500/10 px-3 py-2 text-xs text-red-300">
                {pwErr}
              </div>
            )}
            <div className="flex gap-2">
              <button
                type="button"
                onClick={logout}
                className="flex-1 rounded-lg border border-zinc-700 py-2 text-sm text-zinc-300 hover:bg-zinc-800"
              >
                退出
              </button>
              <button
                type="submit"
                className="flex-1 rounded-lg bg-indigo-500 py-2 text-sm font-medium text-white hover:bg-indigo-400"
              >
                确认修改
              </button>
            </div>
          </form>
        </div>
      </div>
    );
  }

  const isSuperAdmin = user.role === "super_admin";
  const enabledClientsCount = clients.filter((c) => c.enabled).length;
  const enabledKeysCount = keys.filter((k) => k.enabled).length;

  const NavBtn = ({
    id,
    label,
    icon: IconComp,
    badge,
  }: {
    id: NavPage;
    label: string;
    icon: React.ComponentType<{ className?: string }>;
    badge?: number | string;
  }) => {
    const active = page === id;
    return (
      <button
        type="button"
        onClick={() => setPage(id)}
        className={`relative flex w-full items-center gap-2.5 rounded-md px-2.5 py-1.5 text-[13px] transition-colors ${
          active
            ? "bg-zinc-800/90 font-medium text-zinc-100"
            : "text-zinc-400 hover:bg-zinc-900 hover:text-zinc-200"
        }`}
      >
        {active && (
          <span className="absolute left-0 top-1.5 bottom-1.5 w-0.5 rounded-r bg-indigo-400" />
        )}
        <IconComp className="h-4 w-4 shrink-0" />
        <span className="flex-1 truncate text-left">{label}</span>
        {badge !== undefined && (
          <span className="rounded-full bg-zinc-800 px-1.5 py-0.5 text-[11px] text-zinc-400">
            {badge}
          </span>
        )}
      </button>
    );
  };

  const samplePkg =
    clients.find((c) => c.enabled && c.platform === "android")?.identifier ||
    clients.find((c) => c.enabled)?.identifier ||
    "com.yourcompany.app";
  const sampleKey = keys[0]?.key_id || "gk_live_xxxxxxxx";
  const appIdStr = selectedApp?.app_id || "app_goim_official";

  const quickstartCode: Record<"kmp" | "ios" | "go" | "curl", string> = {
    kmp: `// Android / KMP 客户端配置
val im = GoImClient.Builder()
    .baseUrl(windowOrigin)
    .appId("${appIdStr}")
    .platform("android")
    .clientPackage("${samplePkg}")
    .build()

// 自动注入校验头：
// X-App-Id: ${appIdStr}
// X-Client-Platform: android
// X-Client-Package: ${samplePkg}`,
    ios: `// iOS Swift 客户端初始化
let cfg = GoImConfig(
    baseURL: URL(string: "https://im.chaisz.com")!,
    appID: "${appIdStr}",
    platform: .ios,
    bundleID: Bundle.main.bundleIdentifier ?? "com.goim.kmp"
)`,
    go: `// Go Server SDK 调用（HMAC-SHA256）
cli := imserver.New(
    "https://im.chaisz.com",
    "${appIdStr}",
    os.Getenv("GOIM_APP_SECRET"),
).WithKeyID("${sampleKey}")`,
    curl: `# 服务端 HMAC-SHA256 签名调用示例
TS=$(date +%s)
NONCE=$(openssl rand -hex 16)
BODY='{"external_id":"user_1001","ttl_seconds":86400}'
SIG=$(printf 'POST\n/server/v1/users/token\n%s\n%s\n%s' "$TS" "$NONCE" "$BODY" \\
  | openssl dgst -sha256 -hmac "$GOIM_APP_SECRET" | awk '{print $2}')

curl -X POST https://im.chaisz.com/server/v1/users/token \\
  -H "Content-Type: application/json" \\
  -H "X-App-Id: ${appIdStr}" \\
  -H "X-Key-Id: ${sampleKey}" \\
  -H "X-Timestamp: $TS" \\
  -H "X-Nonce: $NONCE" \\
  -H "X-Signature: $SIG" \\
  -d "$BODY"`,
  };

  const filteredApps = apps.filter((a) => {
    const q = appSearch.trim().toLowerCase();
    if (!q) return true;
    return a.name.toLowerCase().includes(q) || a.app_id.toLowerCase().includes(q);
  });

  return (
    <div className="flex h-screen overflow-hidden bg-zinc-950 text-zinc-100">
      {/* Left Sidebar */}
      <aside className="flex w-60 shrink-0 flex-col justify-between border-r border-zinc-800/80 bg-zinc-900/40 p-3">
        <div className="space-y-5 overflow-y-auto">
          <div className="flex items-center justify-between px-1.5">
            <div className="flex items-center gap-2">
              <ShieldCheck className="h-5 w-5 text-indigo-400" />
              <span className="text-sm font-semibold tracking-tight">GO-IM Console</span>
            </div>
            <span className="rounded border border-zinc-800 bg-zinc-900 px-1.5 py-0.5 text-[10px] text-zinc-400">
              v2.2
            </span>
          </div>

          {/* App Switcher */}
          {apps.length > 0 && (
            <div className="space-y-1.5">
              <div className="px-1.5 text-[11px] font-medium text-zinc-500">当前工作应用</div>
              <select
                value={selectedApp?.app_id || ""}
                onChange={(e) => {
                  setSelectedAppId(e.target.value);
                  setSimResp(null);
                  if (!page.startsWith("app_")) setPage("app_overview");
                }}
                className="w-full rounded-md border border-zinc-800 bg-zinc-950 px-2.5 py-1.5 text-xs text-zinc-200 outline-none focus:border-indigo-500"
              >
                {apps.map((a) => (
                  <option key={a.app_id} value={a.app_id}>
                    {a.status === 1 ? "● " : "○ "}
                    {a.name}
                  </option>
                ))}
              </select>
            </div>
          )}

          {/* Platform nav */}
          {isSuperAdmin ? (
            <div className="space-y-1">
              <div className="px-2 text-[11px] font-medium text-zinc-500">平台治理</div>
              <NavBtn id="overview" label="平台总览" icon={LayoutDashboard} />
              <NavBtn id="developers" label="开发者管理" icon={Users} badge={developers.length} />
              <NavBtn id="apps" label="全部应用" icon={Box} badge={apps.length} />
              <NavBtn id="audit" label="安全审计日志" icon={ShieldAlert} badge={audits.length} />
            </div>
          ) : (
            <div className="space-y-1">
              <div className="px-2 text-[11px] font-medium text-zinc-500">开发者工作区</div>
              <NavBtn id="apps" label="我的应用" icon={Box} badge={apps.length} />
            </div>
          )}

          {/* App Scoped nav */}
          {selectedApp && (
            <div className="space-y-1">
              <div className="truncate px-2 text-[11px] font-medium text-zinc-500">
                应用空间 · {selectedApp.name}
              </div>
              <NavBtn id="app_overview" label="概览与安全策略" icon={LayoutDashboard} />
              <NavBtn
                id="app_clients"
                label="包名白名单"
                icon={Smartphone}
                badge={enabledClientsCount}
              />
              <NavBtn
                id="app_keys"
                label="API Key 凭证"
                icon={KeyRound}
                badge={enabledKeysCount}
              />
              <NavBtn
                id="app_users"
                label="IM 终端用户"
                icon={MessageSquare}
                badge={imUsers.length}
              />
              <NavBtn id="app_quickstart" label="快速接入指南" icon={Code2} />
            </div>
          )}
        </div>

        {/* Bottom account bar */}
        <div className="border-t border-zinc-800/80 pt-3">
          <div className="flex items-center justify-between gap-2 px-1">
            <div className="min-w-0">
              <div className="truncate text-xs font-medium text-zinc-200">{user.nickname}</div>
              <div className="truncate text-[11px] text-zinc-500">
                {isSuperAdmin ? "超级管理员" : `开发者 · 配额 ${usedApps}/${user.max_apps}`}
              </div>
            </div>
            <button
              type="button"
              onClick={logout}
              title="退出登录"
              className="rounded-md p-1.5 text-zinc-400 hover:bg-zinc-800 hover:text-zinc-100"
            >
              <LogOut className="h-4 w-4" />
            </button>
          </div>
        </div>
      </aside>

      {/* Main Content */}
      <div className="flex min-w-0 flex-1 flex-col">
        {/* Topbar */}
        <header className="flex h-13 shrink-0 items-center justify-between border-b border-zinc-800/80 px-6">
          <div className="flex items-center gap-1.5 text-xs text-zinc-400">
            <span>GO-IM</span>
            <ChevronRight className="h-3.5 w-3.5 text-zinc-600" />
            {page.startsWith("app_") && selectedApp && (
              <>
                <span>{selectedApp.name}</span>
                <ChevronRight className="h-3.5 w-3.5 text-zinc-600" />
              </>
            )}
            <span className="font-medium text-zinc-100">{page}</span>
          </div>

          <div className="flex items-center gap-3">
            <div className="flex items-center gap-2 rounded-full border border-zinc-800 bg-zinc-900/70 px-3 py-1 text-xs text-zinc-300">
              <StatusDot active={authMode === "enforce"} />
              <span>网关准入：{authMode.toUpperCase()}</span>
            </div>
            <button
              type="button"
              onClick={() => setDrawer("create_app")}
              className="inline-flex items-center gap-1.5 rounded-md bg-indigo-500 px-3 py-1.5 text-xs font-medium text-white hover:bg-indigo-400"
            >
              <Plus className="h-3.5 w-3.5" />
              新建应用
            </button>
          </div>
        </header>

        {/* Scrollable Workspace */}
        <main className="flex-1 overflow-y-auto px-7 py-6">
          <div className="mx-auto max-w-6xl space-y-6">
            {toast && (
              <div
                className={`flex items-center justify-between rounded-lg border px-4 py-2.5 text-xs ${
                  toast.type === "ok"
                    ? "border-emerald-500/30 bg-emerald-500/10 text-emerald-200"
                    : "border-red-500/30 bg-red-500/10 text-red-200"
                }`}
              >
                <span>{toast.msg}</span>
                <button type="button" onClick={() => setToast(null)}>
                  <X className="h-3.5 w-3.5" />
                </button>
              </div>
            )}

            {oneTimeSecret && (
              <div className="rounded-lg border border-amber-500/35 bg-amber-500/10 p-4">
                <div className="flex items-center justify-between">
                  <div className="text-xs font-semibold text-amber-200">
                    {oneTimeSecret.label}（明文仅展示一次，请立即保存）
                  </div>
                  <button
                    type="button"
                    onClick={() => setOneTimeSecret(null)}
                    className="text-xs text-amber-300 hover:underline"
                  >
                    我已保存，关闭提示
                  </button>
                </div>
                <div className="mt-2 flex items-center gap-2">
                  <code className="flex-1 overflow-x-auto rounded bg-zinc-950 px-3 py-1.5 text-xs text-amber-100">
                    {oneTimeSecret.value}
                  </code>
                  <button
                    type="button"
                    onClick={() => void copyText(oneTimeSecret.value)}
                    className="inline-flex items-center gap-1 rounded-md border border-amber-500/40 px-2.5 py-1.5 text-xs text-amber-100 hover:bg-amber-500/20"
                  >
                    <Copy className="h-3.5 w-3.5" />
                    复制
                  </button>
                </div>
              </div>
            )}

            {/* 1. Platform Overview */}
            {page === "overview" && isSuperAdmin && overview && (
              <div className="space-y-6">
                <div className="flex items-center justify-between">
                  <div>
                    <h1 className="text-xl font-semibold">平台总览</h1>
                    <p className="mt-1 text-xs text-zinc-400">
                      多应用准入态势、在线规模与近 24 小时安全拦截概览
                    </p>
                  </div>
                  <button
                    type="button"
                    onClick={() => void loadBootstrap()}
                    className="inline-flex items-center gap-1.5 rounded-md border border-zinc-800 px-3 py-1.5 text-xs text-zinc-300 hover:bg-zinc-900"
                  >
                    <RefreshCw className="h-3.5 w-3.5" />
                    刷新
                  </button>
                </div>

                <div className="grid grid-cols-4 divide-x divide-zinc-800 overflow-hidden rounded-xl border border-zinc-800 bg-zinc-900/40">
                  <div className="p-4">
                    <div className="text-xs text-zinc-400">活跃应用 / 总应用</div>
                    <div className="mt-2 text-2xl font-semibold tabular-nums">
                      {overview.active_apps} / {overview.total_apps}
                    </div>
                  </div>
                  <div className="p-4">
                    <div className="text-xs text-zinc-400">活跃开发者</div>
                    <div className="mt-2 text-2xl font-semibold tabular-nums">
                      {overview.active_developers} / {overview.total_developers}
                    </div>
                  </div>
                  <div className="p-4">
                    <div className="text-xs text-zinc-400">在线 IM 连接</div>
                    <div className="mt-2 text-2xl font-semibold tabular-nums text-emerald-400">
                      {overview.online_im_users}
                    </div>
                  </div>
                  <div className="p-4">
                    <div className="text-xs text-zinc-400">24h 鉴权拦截</div>
                    <div className="mt-2 text-2xl font-semibold tabular-nums text-amber-400">
                      {overview.rejected_24h}
                    </div>
                  </div>
                </div>

                <div className="space-y-3">
                  <div className="flex items-center justify-between">
                    <h2 className="text-sm font-medium text-zinc-200">最近安全审计流</h2>
                    <button
                      type="button"
                      onClick={() => setPage("audit")}
                      className="text-xs text-indigo-400 hover:underline"
                    >
                      查看全部
                    </button>
                  </div>
                  <div className="overflow-hidden rounded-xl border border-zinc-800">
                    <table className="w-full text-left text-xs">
                      <thead className="border-b border-zinc-800 bg-zinc-900/60 text-zinc-400">
                        <tr>
                          <th className="px-4 py-2.5 font-medium">时间</th>
                          <th className="px-4 py-2.5 font-medium">动作</th>
                          <th className="px-4 py-2.5 font-medium">操作者</th>
                          <th className="px-4 py-2.5 font-medium">目标</th>
                          <th className="px-4 py-2.5 font-medium">详情</th>
                        </tr>
                      </thead>
                      <tbody className="divide-y divide-zinc-800/70">
                        {audits.slice(0, 8).map((l) => (
                          <tr key={l.id} className="hover:bg-zinc-900/40">
                            <td className="px-4 py-2.5 font-mono text-zinc-400">
                              {fmtTime(l.created_at)}
                            </td>
                            <td className="px-4 py-2.5 font-mono text-zinc-200">{l.action}</td>
                            <td className="px-4 py-2.5 text-zinc-300">{l.actor}</td>
                            <td className="px-4 py-2.5 font-mono text-zinc-300">{l.target}</td>
                            <td className="px-4 py-2.5 text-zinc-400">{l.detail || "—"}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                </div>
              </div>
            )}

            {/* 2. Developers Management */}
            {page === "developers" && isSuperAdmin && (
              <div className="space-y-5">
                <div className="flex items-center justify-between">
                  <div>
                    <h1 className="text-xl font-semibold">开发者账号管理</h1>
                    <p className="mt-1 text-xs text-zinc-400">
                      创建平台开发者账号、配置应用创建配额及管控账号启停
                    </p>
                  </div>
                  <button
                    type="button"
                    onClick={() => setDrawer("create_dev")}
                    className="inline-flex items-center gap-1.5 rounded-md bg-indigo-500 px-3 py-1.5 text-xs font-medium text-white hover:bg-indigo-400"
                  >
                    <Plus className="h-3.5 w-3.5" />
                    新建开发者
                  </button>
                </div>

                <div className="overflow-hidden rounded-xl border border-zinc-800">
                  <table className="w-full text-left text-xs">
                    <thead className="border-b border-zinc-800 bg-zinc-900/60 text-zinc-400">
                      <tr>
                        <th className="px-4 py-2.5 font-medium">开发者</th>
                        <th className="px-4 py-2.5 font-medium">角色</th>
                        <th className="px-4 py-2.5 font-medium">应用配额</th>
                        <th className="px-4 py-2.5 font-medium">状态</th>
                        <th className="px-4 py-2.5 font-medium text-right">操作</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-zinc-800/70">
                      {developers.map((d) => (
                        <tr key={d.id} className="hover:bg-zinc-900/40">
                          <td className="px-4 py-3">
                            <div className="font-medium text-zinc-100">{d.nickname}</div>
                            <div className="text-zinc-500">{d.email}</div>
                          </td>
                          <td className="px-4 py-3">
                            <span className="rounded-full border border-zinc-700 bg-zinc-900 px-2 py-0.5 text-[11px] text-zinc-300">
                              {d.role === "super_admin" ? "超级管理员" : "普通开发者"}
                            </span>
                          </td>
                          <td className="px-4 py-3 font-mono text-zinc-300">
                            {d.used_apps ?? 0} / {d.max_apps}
                          </td>
                          <td className="px-4 py-3">
                            <span className="inline-flex items-center gap-1.5">
                              <StatusDot active={d.status === 1} />
                              {d.status === 1 ? "正常" : "已禁用"}
                            </span>
                          </td>
                          <td className="px-4 py-3 text-right">
                            {d.role !== "super_admin" && (
                              <button
                                type="button"
                                onClick={async () => {
                                  try {
                                    await api.updateDeveloper(d.id, {
                                      status: d.status === 1 ? 0 : 1,
                                    });
                                    await loadBootstrap();
                                    notify("ok", `已更新 ${d.email} 状态`);
                                  } catch (e) {
                                    notify("err", (e as Error).message);
                                  }
                                }}
                                className="rounded border border-zinc-700 px-2.5 py-1 text-xs text-zinc-300 hover:bg-zinc-800"
                              >
                                {d.status === 1 ? "禁用" : "恢复"}
                              </button>
                            )}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </div>
            )}

            {/* 3. Apps List */}
            {page === "apps" && (
              <div className="space-y-5">
                <div className="flex items-center justify-between">
                  <div>
                    <h1 className="text-xl font-semibold">
                      {isSuperAdmin ? "全部应用" : "我的应用"}
                    </h1>
                    <p className="mt-1 text-xs text-zinc-400">
                      只有已创建且处于启用状态的应用允许接入 IM 网关
                    </p>
                  </div>
                  <div className="flex items-center gap-2">
                    <div className="relative">
                      <Search className="pointer-events-none absolute left-2.5 top-2 h-3.5 w-3.5 text-zinc-500" />
                      <input
                        value={appSearch}
                        onChange={(e) => setAppSearch(e.target.value)}
                        placeholder="搜索名称或 AppID..."
                        className="rounded-md border border-zinc-800 bg-zinc-900 py-1.5 pl-8 pr-3 text-xs text-zinc-200 outline-none focus:border-indigo-500"
                      />
                    </div>
                    <button
                      type="button"
                      onClick={() => setDrawer("create_app")}
                      className="inline-flex items-center gap-1.5 rounded-md bg-indigo-500 px-3 py-1.5 text-xs font-medium text-white hover:bg-indigo-400"
                    >
                      <Plus className="h-3.5 w-3.5" />
                      创建应用
                    </button>
                  </div>
                </div>

                <div className="overflow-hidden rounded-xl border border-zinc-800">
                  <table className="w-full text-left text-xs">
                    <thead className="border-b border-zinc-800 bg-zinc-900/60 text-zinc-400">
                      <tr>
                        <th className="px-4 py-2.5 font-medium">应用名称 / AppID</th>
                        <th className="px-4 py-2.5 font-medium">启用包名</th>
                        <th className="px-4 py-2.5 font-medium">活跃 Key</th>
                        <th className="px-4 py-2.5 font-medium">状态</th>
                        <th className="px-4 py-2.5 font-medium text-right">操作</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-zinc-800/70">
                      {filteredApps.map((a) => (
                        <tr key={a.app_id} className="hover:bg-zinc-900/40">
                          <td className="px-4 py-3">
                            <div className="font-medium text-zinc-100">{a.name}</div>
                            <div className="mt-0.5 flex items-center gap-1.5 font-mono text-[11px] text-zinc-500">
                              <span>{a.app_id}</span>
                              <button
                                type="button"
                                onClick={() => void copyText(a.app_id)}
                                className="hover:text-zinc-200"
                              >
                                {copied === a.app_id ? (
                                  <Check className="h-3 w-3 text-emerald-400" />
                                ) : (
                                  <Copy className="h-3 w-3" />
                                )}
                              </button>
                            </div>
                          </td>
                          <td className="px-4 py-3">
                            <span
                              className={`rounded-full px-2 py-0.5 text-[11px] ${
                                (a.enabled_clients ?? 0) > 0
                                  ? "bg-emerald-500/15 text-emerald-300"
                                  : "bg-amber-500/15 text-amber-300"
                              }`}
                            >
                              {(a.enabled_clients ?? 0) > 0
                                ? `${a.enabled_clients} 个启用`
                                : "未配置"}
                            </span>
                          </td>
                          <td className="px-4 py-3 text-zinc-300">{a.enabled_keys ?? 0} 个</td>
                          <td className="px-4 py-3">
                            <span className="inline-flex items-center gap-1.5">
                              <StatusDot active={a.status === 1} />
                              {a.status === 1 ? "运行中" : "已禁用"}
                            </span>
                          </td>
                          <td className="px-4 py-3 text-right">
                            <div className="inline-flex gap-2">
                              <button
                                type="button"
                                onClick={() => {
                                  setSelectedAppId(a.app_id);
                                  setPage("app_overview");
                                }}
                                className="rounded border border-zinc-700 px-2.5 py-1 text-xs text-zinc-200 hover:bg-zinc-800"
                              >
                                进入配置
                              </button>
                              <button
                                type="button"
                                onClick={async () => {
                                  try {
                                    await api.updateApp(a.app_id, {
                                      status: a.status === 1 ? 0 : 1,
                                    });
                                    await loadBootstrap();
                                    notify(
                                      "ok",
                                      a.status === 1
                                        ? `已禁用 ${a.name} 并广播断开在线连接`
                                        : `已重新启用 ${a.name}`
                                    );
                                  } catch (e) {
                                    notify("err", (e as Error).message);
                                  }
                                }}
                                className={`rounded border px-2.5 py-1 text-xs ${
                                  a.status === 1
                                    ? "border-red-500/30 text-red-300 hover:bg-red-500/10"
                                    : "border-emerald-500/30 text-emerald-300 hover:bg-emerald-500/10"
                                }`}
                              >
                                {a.status === 1 ? "禁用" : "启用"}
                              </button>
                            </div>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </div>
            )}

            {/* 4. Audit Logs */}
            {page === "audit" && isSuperAdmin && (
              <div className="space-y-5">
                <div className="flex items-center justify-between">
                  <div>
                    <h1 className="text-xl font-semibold">安全审计与拦截日志</h1>
                    <p className="mt-1 text-xs text-zinc-400">
                      追踪网关非法接入阻断、凭证变更及账号治理操作
                    </p>
                  </div>
                  <div className="flex gap-1 rounded-lg border border-zinc-800 bg-zinc-900 p-1 text-xs">
                    {[
                      ["", "全部"],
                      ["auth_reject", "鉴权拦截"],
                      ["key_change", "凭证变更"],
                      ["app_admin", "应用治理"],
                      ["user_admin", "用户管控"],
                    ].map(([k, lbl]) => (
                      <button
                        key={k}
                        type="button"
                        onClick={async () => {
                          setAuditFilter(k);
                          const res = await api.listAuditLogs(k, 80);
                          setAudits(res.logs);
                        }}
                        className={`rounded px-2.5 py-1 ${
                          auditFilter === k
                            ? "bg-zinc-800 font-medium text-zinc-100"
                            : "text-zinc-400 hover:text-zinc-200"
                        }`}
                      >
                        {lbl}
                      </button>
                    ))}
                  </div>
                </div>

                <div className="overflow-hidden rounded-xl border border-zinc-800">
                  <table className="w-full text-left text-xs">
                    <thead className="border-b border-zinc-800 bg-zinc-900/60 text-zinc-400">
                      <tr>
                        <th className="px-4 py-2.5 font-medium">时间</th>
                        <th className="px-4 py-2.5 font-medium">动作</th>
                        <th className="px-4 py-2.5 font-medium">操作者</th>
                        <th className="px-4 py-2.5 font-medium">目标</th>
                        <th className="px-4 py-2.5 font-medium">结果</th>
                        <th className="px-4 py-2.5 font-medium">详情</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-zinc-800/70">
                      {audits.map((l) => (
                        <tr key={l.id} className="hover:bg-zinc-900/40">
                          <td className="px-4 py-2.5 font-mono text-zinc-400">
                            {fmtTime(l.created_at)}
                          </td>
                          <td className="px-4 py-2.5 font-mono text-zinc-200">{l.action}</td>
                          <td className="px-4 py-2.5 text-zinc-300">{l.actor}</td>
                          <td className="px-4 py-2.5 font-mono text-zinc-300">{l.target}</td>
                          <td className="px-4 py-2.5">
                            <span
                              className={`rounded-full px-2 py-0.5 text-[11px] ${
                                l.result === "blocked"
                                  ? "bg-red-500/15 text-red-300"
                                  : "bg-emerald-500/15 text-emerald-300"
                              }`}
                            >
                              {l.result === "blocked" ? "已拦截" : "成功"}
                            </span>
                          </td>
                          <td className="px-4 py-2.5 text-zinc-400">{l.detail || "—"}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </div>
            )}

            {/* 5. App Overview */}
            {page === "app_overview" && selectedApp && (
              <div className="space-y-6">
                <div className="flex items-start justify-between">
                  <div>
                    <div className="flex items-center gap-2.5">
                      <h1 className="text-xl font-semibold">{selectedApp.name}</h1>
                      <span
                        className={`rounded-full px-2 py-0.5 text-[11px] ${
                          selectedApp.status === 1
                            ? "bg-emerald-500/15 text-emerald-300"
                            : "bg-red-500/15 text-red-300"
                        }`}
                      >
                        {selectedApp.status === 1 ? "运行中" : "已禁用"}
                      </span>
                    </div>
                    <div className="mt-1 flex items-center gap-2 text-xs text-zinc-400">
                      <code className="rounded bg-zinc-900 px-1.5 py-0.5 text-zinc-200">
                        {selectedApp.app_id}
                      </code>
                      <button
                        type="button"
                        onClick={() => void copyText(selectedApp.app_id)}
                        className="hover:text-zinc-200"
                      >
                        <Copy className="h-3.5 w-3.5" />
                      </button>
                      <span>· {selectedApp.description || "无描述"}</span>
                    </div>
                  </div>
                  <button
                    type="button"
                    onClick={async () => {
                      await api.updateApp(selectedApp.app_id, {
                        status: selectedApp.status === 1 ? 0 : 1,
                      });
                      await loadBootstrap();
                      notify("ok", "应用状态已更新");
                    }}
                    className={`rounded-md border px-3 py-1.5 text-xs font-medium ${
                      selectedApp.status === 1
                        ? "border-red-500/40 text-red-300 hover:bg-red-500/10"
                        : "border-emerald-500/40 text-emerald-300 hover:bg-emerald-500/10"
                    }`}
                  >
                    {selectedApp.status === 1 ? "禁用应用（立即踢人）" : "启用应用"}
                  </button>
                </div>

                {enabledClientsCount === 0 && (
                  <div className="flex items-center gap-3 rounded-lg border border-amber-500/35 bg-amber-500/10 px-4 py-3 text-xs text-amber-200">
                    <AlertTriangle className="h-4 w-4 shrink-0" />
                    <span>
                      当前应用未启用任何客户端包名白名单。在 Enforce 模式下，网关将拒绝全部客户端建连。
                    </span>
                  </div>
                )}

                <div className="grid grid-cols-3 divide-x divide-zinc-800 overflow-hidden rounded-xl border border-zinc-800 bg-zinc-900/40">
                  <div className="p-4">
                    <div className="text-xs text-zinc-400">已启用包名白名单</div>
                    <div className="mt-1.5 text-2xl font-semibold">{enabledClientsCount}</div>
                  </div>
                  <div className="p-4">
                    <div className="text-xs text-zinc-400">有效 API Key</div>
                    <div className="mt-1.5 text-2xl font-semibold">{enabledKeysCount}</div>
                  </div>
                  <div className="p-4">
                    <div className="text-xs text-zinc-400">IM 终端用户</div>
                    <div className="mt-1.5 text-2xl font-semibold">{imUsers.length}</div>
                  </div>
                </div>

                <div className="rounded-xl border border-zinc-800 bg-zinc-900/30 p-5 space-y-4">
                  <h2 className="text-sm font-medium">安全与运行策略</h2>
                  <div className="flex items-center justify-between border-t border-zinc-800 pt-4">
                    <div>
                      <div className="text-xs font-medium text-zinc-200">允许客户端自助注册</div>
                      <div className="text-[11px] text-zinc-500">
                        关闭后仅能通过服务端 /server/v1/users/import 同步账号
                      </div>
                    </div>
                    <input
                      type="checkbox"
                      checked={selectedApp.allow_client_register}
                      onChange={async (e) => {
                        await api.updateApp(selectedApp.app_id, {
                          allow_client_register: e.target.checked,
                        });
                        await loadBootstrap();
                        notify("ok", "策略已保存");
                      }}
                      className="h-4 w-4 accent-indigo-500"
                    />
                  </div>
                  <div className="flex items-center justify-between border-t border-zinc-800 pt-4">
                    <div>
                      <div className="text-xs font-medium text-zinc-200">多端登录策略</div>
                      <div className="text-[11px] text-zinc-500">
                        控制同一用户多设备同时在线时的踢人行为
                      </div>
                    </div>
                    <select
                      value={selectedApp.multi_device}
                      onChange={async (e) => {
                        await api.updateApp(selectedApp.app_id, {
                          multi_device: e.target.value as AppRecord["multi_device"],
                        });
                        await loadBootstrap();
                        notify("ok", "多端策略已更新");
                      }}
                      className="rounded-md border border-zinc-700 bg-zinc-950 px-2.5 py-1 text-xs text-zinc-200"
                    >
                      <option value="single">单设备互斥</option>
                      <option value="per_platform">按平台并发</option>
                      <option value="unlimited">多端不限</option>
                    </select>
                  </div>
                </div>

                <WebhookSettings
                  key={selectedApp.app_id}
                  app={selectedApp}
                  onSaved={() => {
                    void loadBootstrap();
                    notify("ok", "Webhook 配置已保存");
                  }}
                  onError={(msg) => notify("err", msg)}
                />
              </div>
            )}

            {/* 6. App Client Whitelist + Real Handshake Simulator */}
            {page === "app_clients" && selectedApp && (
              <div className="space-y-6">
                <div className="flex items-center justify-between">
                  <div>
                    <h1 className="text-xl font-semibold">客户端包名白名单</h1>
                    <p className="mt-1 text-xs text-zinc-400">
                      校验客户端 X-App-Id + X-Client-Package（Web 校验浏览器 Origin）
                    </p>
                  </div>
                  <button
                    type="button"
                    onClick={() => setDrawer("add_client")}
                    className="inline-flex items-center gap-1.5 rounded-md bg-indigo-500 px-3 py-1.5 text-xs font-medium text-white hover:bg-indigo-400"
                  >
                    <Plus className="h-3.5 w-3.5" />
                    添加白名单包名
                  </button>
                </div>

                <div className="overflow-hidden rounded-xl border border-zinc-800">
                  <table className="w-full text-left text-xs">
                    <thead className="border-b border-zinc-800 bg-zinc-900/60 text-zinc-400">
                      <tr>
                        <th className="px-4 py-2.5 font-medium">平台</th>
                        <th className="px-4 py-2.5 font-medium">包名 / Bundle ID / Origin</th>
                        <th className="px-4 py-2.5 font-medium">备注</th>
                        <th className="px-4 py-2.5 font-medium">启用</th>
                        <th className="px-4 py-2.5 font-medium text-right">操作</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-zinc-800/70">
                      {clients.map((c) => (
                        <tr key={c.id} className="hover:bg-zinc-900/40">
                          <td className="px-4 py-3">
                            <span className="rounded bg-indigo-500/15 px-2 py-0.5 font-mono text-[11px] uppercase text-indigo-300">
                              {c.platform}
                            </span>
                          </td>
                          <td className="px-4 py-3 font-mono text-zinc-200">{c.identifier}</td>
                          <td className="px-4 py-3 text-zinc-400">{c.remark || "—"}</td>
                          <td className="px-4 py-3">
                            <input
                              type="checkbox"
                              checked={c.enabled}
                              onChange={async (e) => {
                                await api.toggleClient(selectedApp.app_id, c.id, e.target.checked);
                                await loadAppDetails(selectedApp.app_id, userSearch);
                              }}
                              className="h-4 w-4 accent-indigo-500"
                            />
                          </td>
                          <td className="px-4 py-3 text-right">
                            <button
                              type="button"
                              onClick={async () => {
                                await api.deleteClient(selectedApp.app_id, c.id);
                                await loadAppDetails(selectedApp.app_id, userSearch);
                                notify("ok", "已删除包名");
                              }}
                              className="inline-flex items-center gap-1 text-red-400 hover:text-red-300"
                            >
                              <Trash2 className="h-3.5 w-3.5" />
                              移除
                            </button>
                          </td>
                        </tr>
                      ))}
                      {clients.length === 0 && (
                        <tr>
                          <td colSpan={5} className="px-4 py-8 text-center text-zinc-500">
                            尚未配置任何客户端包名白名单
                          </td>
                        </tr>
                      )}
                    </tbody>
                  </table>
                </div>

                {/* Live Gateway Simulator */}
                <div className="rounded-xl border border-zinc-800 bg-zinc-900/40 p-4 space-y-3">
                  <div className="flex items-center justify-between">
                    <div className="flex items-center gap-2 text-xs font-medium text-zinc-200">
                      <Zap className="h-4 w-4 text-indigo-400" />
                      在线模拟网关握手校验（直连后端 appauth 引擎）
                    </div>
                    {simResp && (
                      <span
                        className={`rounded-full px-2.5 py-0.5 font-mono text-[11px] ${
                          simResp.allowed
                            ? "bg-emerald-500/15 text-emerald-300"
                            : "bg-red-500/15 text-red-300"
                        }`}
                      >
                        {simResp.allowed ? "200 OK · ALLOWED" : `403 · ${simResp.code}`}
                      </span>
                    )}
                  </div>
                  <div className="flex gap-2">
                    <select
                      value={simPlat}
                      onChange={(e) => setSimPlat(e.target.value as PlatformType)}
                      className="rounded-md border border-zinc-700 bg-zinc-950 px-2.5 py-1.5 text-xs text-zinc-200"
                    >
                      <option value="ios">iOS</option>
                      <option value="android">Android</option>
                      <option value="macos">macOS</option>
                      <option value="windows">Windows</option>
                      <option value="web">Web Origin</option>
                    </select>
                    <input
                      value={simPkg}
                      onChange={(e) => setSimPkg(e.target.value)}
                      placeholder="输入待校验包名或 Origin..."
                      className="flex-1 rounded-md border border-zinc-700 bg-zinc-950 px-3 py-1.5 font-mono text-xs text-zinc-200 outline-none focus:border-indigo-500"
                    />
                    <button
                      type="button"
                      onClick={async () => {
                        const r = await api.simulateClient(selectedApp.app_id, simPlat, simPkg);
                        setSimResp(r);
                      }}
                      className="rounded-md bg-zinc-100 px-3.5 py-1.5 text-xs font-medium text-zinc-900 hover:bg-white"
                    >
                      执行校验
                    </button>
                  </div>
                </div>
              </div>
            )}

            {/* 7. App API Keys */}
            {page === "app_keys" && selectedApp && (
              <div className="space-y-5">
                <div className="flex items-center justify-between">
                  <div>
                    <h1 className="text-xl font-semibold">服务端 HMAC 签名凭证</h1>
                    <p className="mt-1 text-xs text-zinc-400">
                      统一使用 HMAC-SHA256 签名鉴权（Key ID + Secret），多 Key 并存可零中断轮换
                    </p>
                  </div>
                  <button
                    type="button"
                    onClick={() => setDrawer("create_key")}
                    className="inline-flex items-center gap-1.5 rounded-md bg-indigo-500 px-3 py-1.5 text-xs font-medium text-white hover:bg-indigo-400"
                  >
                    <Plus className="h-3.5 w-3.5" />
                    签发新 API Key
                  </button>
                </div>

                <div className="overflow-hidden rounded-xl border border-zinc-800">
                  <table className="w-full text-left text-xs">
                    <thead className="border-b border-zinc-800 bg-zinc-900/60 text-zinc-400">
                      <tr>
                        <th className="px-4 py-2.5 font-medium">Key ID</th>
                        <th className="px-4 py-2.5 font-medium">名称</th>
                        <th className="px-4 py-2.5 font-medium">Scopes</th>
                        <th className="px-4 py-2.5 font-medium">启用</th>
                        <th className="px-4 py-2.5 font-medium text-right">操作</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-zinc-800/70">
                      {keys.map((k) => (
                        <tr key={k.key_id} className="hover:bg-zinc-900/40">
                          <td className="px-4 py-3 font-mono text-zinc-200">{k.key_id}</td>
                          <td className="px-4 py-3 text-zinc-200">{k.name}</td>
                          <td className="px-4 py-3 font-mono text-zinc-400">{k.scopes}</td>
                          <td className="px-4 py-3">
                            <input
                              type="checkbox"
                              checked={k.enabled}
                              onChange={async (e) => {
                                await api.toggleKey(selectedApp.app_id, k.key_id, e.target.checked);
                                await loadAppDetails(selectedApp.app_id, userSearch);
                              }}
                              className="h-4 w-4 accent-indigo-500"
                            />
                          </td>
                          <td className="px-4 py-3 text-right">
                            <button
                              type="button"
                              onClick={async () => {
                                await api.deleteKey(selectedApp.app_id, k.key_id);
                                await loadAppDetails(selectedApp.app_id, userSearch);
                                notify("ok", `已吊销 ${k.key_id}`);
                              }}
                              className="text-red-400 hover:text-red-300"
                            >
                              吊销
                            </button>
                          </td>
                        </tr>
                      ))}
                      {keys.length === 0 && (
                        <tr>
                          <td colSpan={6} className="px-4 py-8 text-center text-zinc-500">
                            尚未签发服务端 API Key
                          </td>
                        </tr>
                      )}
                    </tbody>
                  </table>
                </div>
              </div>
            )}

            {/* 8. App IM Users */}
            {page === "app_users" && selectedApp && (
              <div className="space-y-5">
                <div className="flex items-center justify-between">
                  <div className="relative w-72">
                    <Search className="pointer-events-none absolute left-2.5 top-2 h-3.5 w-3.5 text-zinc-500" />
                    <input
                      value={userSearch}
                      onChange={(e) => setUserSearch(e.target.value)}
                      placeholder="搜索 UID / External ID / 昵称..."
                      className="w-full rounded-md border border-zinc-800 bg-zinc-900 py-1.5 pl-8 pr-3 text-xs text-zinc-200 outline-none focus:border-indigo-500"
                    />
                  </div>
                  <button
                    type="button"
                    onClick={() => setDrawer("import_user")}
                    className="inline-flex items-center gap-1.5 rounded-md bg-indigo-500 px-3 py-1.5 text-xs font-medium text-white hover:bg-indigo-400"
                  >
                    <Plus className="h-3.5 w-3.5" />
                    导入 IM 用户
                  </button>
                </div>

                <div className="overflow-hidden rounded-xl border border-zinc-800">
                  <table className="w-full text-left text-xs">
                    <thead className="border-b border-zinc-800 bg-zinc-900/60 text-zinc-400">
                      <tr>
                        <th className="px-4 py-2.5 font-medium">UID</th>
                        <th className="px-4 py-2.5 font-medium">External ID</th>
                        <th className="px-4 py-2.5 font-medium">昵称</th>
                        <th className="px-4 py-2.5 font-medium">在线</th>
                        <th className="px-4 py-2.5 font-medium">Token 版本</th>
                        <th className="px-4 py-2.5 font-medium text-right">操作</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-zinc-800/70">
                      {imUsers.map((u) => (
                        <tr key={u.uid} className="hover:bg-zinc-900/40">
                          <td className="px-4 py-3 font-mono text-zinc-200">{u.uid}</td>
                          <td className="px-4 py-3 font-mono text-zinc-400">{u.external_id}</td>
                          <td className="px-4 py-3 text-zinc-200">{u.nickname}</td>
                          <td className="px-4 py-3">
                            <span className="inline-flex items-center gap-1.5">
                              <StatusDot active={u.online && !u.disabled} />
                              {u.online && !u.disabled ? "在线" : "离线"}
                            </span>
                          </td>
                          <td className="px-4 py-3 font-mono text-zinc-400">v{u.token_version}</td>
                          <td className="px-4 py-3 text-right">
                            <div className="inline-flex gap-2">
                              <button
                                type="button"
                                onClick={async () => {
                                  await api.revokeUserToken(selectedApp.app_id, u.uid);
                                  await loadAppDetails(selectedApp.app_id, userSearch);
                                  notify("ok", `已吊销 UID ${u.uid} 的令牌`);
                                }}
                                className="rounded border border-zinc-700 px-2 py-1 text-zinc-300 hover:bg-zinc-800"
                              >
                                吊销 Token
                              </button>
                              <button
                                type="button"
                                onClick={async () => {
                                  await api.disableUser(selectedApp.app_id, u.uid, !u.disabled);
                                  await loadAppDetails(selectedApp.app_id, userSearch);
                                  notify("ok", u.disabled ? "已解封用户" : "已禁用并踢下线");
                                }}
                                className={`rounded border px-2 py-1 ${
                                  u.disabled
                                    ? "border-emerald-500/40 text-emerald-300"
                                    : "border-red-500/40 text-red-300"
                                }`}
                              >
                                {u.disabled ? "解封" : "禁用"}
                              </button>
                            </div>
                          </td>
                        </tr>
                      ))}
                      {imUsers.length === 0 && (
                        <tr>
                          <td colSpan={6} className="px-4 py-8 text-center text-zinc-500">
                            暂无应用内 IM 终端用户
                          </td>
                        </tr>
                      )}
                    </tbody>
                  </table>
                </div>
              </div>
            )}

            {/* 9. Quickstart */}
            {page === "app_quickstart" && selectedApp && (
              <div className="space-y-5">
                <div className="flex items-center justify-between">
                  <div>
                    <h1 className="text-xl font-semibold">快速接入指南</h1>
                    <p className="mt-1 text-xs text-zinc-400">
                      已自动填入当前应用 <code className="text-zinc-200">{selectedApp.app_id}</code>{" "}
                      的接入参数
                    </p>
                  </div>
                  <div className="flex gap-1 rounded-lg border border-zinc-800 bg-zinc-900 p-1 text-xs">
                    {(
                      [
                        ["kmp", "Android / KMP"],
                        ["ios", "iOS Swift"],
                        ["go", "Go Server SDK"],
                        ["curl", "cURL"],
                      ] as const
                    ).map(([k, lbl]) => (
                      <button
                        key={k}
                        type="button"
                        onClick={() => setCodeLang(k)}
                        className={`rounded px-2.5 py-1 ${
                          codeLang === k
                            ? "bg-zinc-800 font-medium text-zinc-100"
                            : "text-zinc-400 hover:text-zinc-200"
                        }`}
                      >
                        {lbl}
                      </button>
                    ))}
                  </div>
                </div>

                <div className="overflow-hidden rounded-xl border border-zinc-800 bg-zinc-900/60">
                  <div className="flex items-center justify-between border-b border-zinc-800 px-4 py-2 text-xs text-zinc-400">
                    <span>{codeLang.toUpperCase()}</span>
                    <button
                      type="button"
                      onClick={() => void copyText(quickstartCode[codeLang])}
                      className="inline-flex items-center gap-1 text-zinc-300 hover:text-white"
                    >
                      <Copy className="h-3.5 w-3.5" />
                      复制代码
                    </button>
                  </div>
                  <pre className="overflow-x-auto p-4 font-mono text-xs leading-6 text-zinc-200">
                    {quickstartCode[codeLang]}
                  </pre>
                </div>
              </div>
            )}
          </div>
        </main>
      </div>

      {/* Right Slide-Over Drawer */}
      {drawer && (
        <div
          className="fixed inset-0 z-50 flex justify-end bg-black/50 backdrop-blur-[1px]"
          onClick={() => setDrawer(null)}
        >
          <div
            className="flex h-full w-full max-w-md flex-col border-l border-zinc-800 bg-zinc-950"
            onClick={(e) => e.stopPropagation()}
          >
            <div className="flex items-center justify-between border-b border-zinc-800 px-5 py-4">
              <h3 className="text-sm font-semibold">
                {drawer === "create_dev"
                  ? "新建开发者账号"
                  : drawer === "create_app"
                  ? "创建新应用"
                  : drawer === "add_client"
                  ? "添加客户端包名白名单"
                  : drawer === "create_key"
                  ? "签发新 API Key"
                  : "导入 IM 终端用户"}
              </h3>
              <button
                type="button"
                onClick={() => setDrawer(null)}
                className="text-zinc-400 hover:text-zinc-100"
              >
                <X className="h-4 w-4" />
              </button>
            </div>

            <div className="flex-1 space-y-4 overflow-y-auto p-5 text-xs">
              {drawer === "create_dev" && (
                <>
                  <div>
                    <label className="mb-1.5 block text-zinc-300">邮箱 *</label>
                    <input
                      value={fDevEmail}
                      onChange={(e) => setFDevEmail(e.target.value)}
                      placeholder="dev@company.com"
                      className="w-full rounded-md border border-zinc-800 bg-zinc-900 px-3 py-2 text-zinc-100 outline-none focus:border-indigo-500"
                    />
                  </div>
                  <div>
                    <label className="mb-1.5 block text-zinc-300">昵称</label>
                    <input
                      value={fDevNick}
                      onChange={(e) => setFDevNick(e.target.value)}
                      placeholder="团队名称"
                      className="w-full rounded-md border border-zinc-800 bg-zinc-900 px-3 py-2 text-zinc-100 outline-none focus:border-indigo-500"
                    />
                  </div>
                  <div>
                    <label className="mb-1.5 block text-zinc-300">应用创建配额上限</label>
                    <input
                      type="number"
                      min={1}
                      value={fDevQuota}
                      onChange={(e) => setFDevQuota(e.target.value)}
                      className="w-full rounded-md border border-zinc-800 bg-zinc-900 px-3 py-2 text-zinc-100 outline-none focus:border-indigo-500"
                    />
                  </div>
                </>
              )}

              {drawer === "create_app" && (
                <>
                  <div>
                    <label className="mb-1.5 block text-zinc-300">应用名称 *</label>
                    <input
                      value={fAppName}
                      onChange={(e) => setFAppName(e.target.value)}
                      placeholder="例如：Paircast 同步观影"
                      className="w-full rounded-md border border-zinc-800 bg-zinc-900 px-3 py-2 text-zinc-100 outline-none focus:border-indigo-500"
                    />
                  </div>
                  <div>
                    <label className="mb-1.5 block text-zinc-300">描述</label>
                    <input
                      value={fAppDesc}
                      onChange={(e) => setFAppDesc(e.target.value)}
                      placeholder="选填"
                      className="w-full rounded-md border border-zinc-800 bg-zinc-900 px-3 py-2 text-zinc-100 outline-none focus:border-indigo-500"
                    />
                  </div>
                  <div>
                    <label className="mb-1.5 block text-zinc-300">多端登录策略</label>
                    <select
                      value={fAppMulti}
                      onChange={(e) =>
                        setFAppMulti(e.target.value as "single" | "per_platform" | "unlimited")
                      }
                      className="w-full rounded-md border border-zinc-800 bg-zinc-900 px-3 py-2 text-zinc-100"
                    >
                      <option value="per_platform">按平台并发（推荐）</option>
                      <option value="single">单设备互斥</option>
                      <option value="unlimited">多端不限</option>
                    </select>
                  </div>
                  <label className="flex items-center gap-2 text-zinc-300">
                    <input
                      type="checkbox"
                      checked={fAppReg}
                      onChange={(e) => setFAppReg(e.target.checked)}
                      className="accent-indigo-500"
                    />
                    允许客户端自助注册账号
                  </label>
                </>
              )}

              {drawer === "add_client" && (
                <>
                  <div>
                    <label className="mb-1.5 block text-zinc-300">目标平台 *</label>
                    <select
                      value={fCliPlat}
                      onChange={(e) => setFCliPlat(e.target.value as PlatformType)}
                      className="w-full rounded-md border border-zinc-800 bg-zinc-900 px-3 py-2 text-zinc-100"
                    >
                      <option value="android">Android (applicationId)</option>
                      <option value="ios">iOS (Bundle ID)</option>
                      <option value="macos">macOS (Bundle ID)</option>
                      <option value="windows">Windows</option>
                      <option value="linux">Linux</option>
                      <option value="web">Web (Origin)</option>
                    </select>
                  </div>
                  <div>
                    <label className="mb-1.5 block text-zinc-300">包名 / Origin *</label>
                    <input
                      value={fCliIdent}
                      onChange={(e) => setFCliIdent(e.target.value)}
                      placeholder={
                        fCliPlat === "web" ? "https://app.example.com" : "com.company.app"
                      }
                      className="w-full rounded-md border border-zinc-800 bg-zinc-900 px-3 py-2 font-mono text-zinc-100 outline-none focus:border-indigo-500"
                    />
                  </div>
                  <div>
                    <label className="mb-1.5 block text-zinc-300">备注</label>
                    <input
                      value={fCliRemark}
                      onChange={(e) => setFCliRemark(e.target.value)}
                      placeholder="例如：Release 正式包"
                      className="w-full rounded-md border border-zinc-800 bg-zinc-900 px-3 py-2 text-zinc-100 outline-none focus:border-indigo-500"
                    />
                  </div>
                </>
              )}

              {drawer === "create_key" && (
                <>
                  <div>
                    <label className="mb-1.5 block text-zinc-300">凭证名称 *</label>
                    <input
                      value={fKeyName}
                      onChange={(e) => setFKeyName(e.target.value)}
                      placeholder="例如：业务后端 Prod"
                      className="w-full rounded-md border border-zinc-800 bg-zinc-900 px-3 py-2 text-zinc-100 outline-none focus:border-indigo-500"
                    />
                  </div>
                  <div>
                    <label className="mb-1.5 block text-zinc-300">权限 Scopes</label>
                    <input
                      value={fKeyScopes}
                      onChange={(e) => setFKeyScopes(e.target.value)}
                      className="w-full rounded-md border border-zinc-800 bg-zinc-900 px-3 py-2 font-mono text-zinc-100 outline-none focus:border-indigo-500"
                    />
                  </div>
                </>
              )}

              {drawer === "import_user" && (
                <>
                  <div>
                    <label className="mb-1.5 block text-zinc-300">业务 External ID *</label>
                    <input
                      value={fUserExt}
                      onChange={(e) => setFUserExt(e.target.value)}
                      placeholder="user_9527"
                      className="w-full rounded-md border border-zinc-800 bg-zinc-900 px-3 py-2 font-mono text-zinc-100 outline-none focus:border-indigo-500"
                    />
                  </div>
                  <div>
                    <label className="mb-1.5 block text-zinc-300">昵称</label>
                    <input
                      value={fUserNick}
                      onChange={(e) => setFUserNick(e.target.value)}
                      placeholder="选填"
                      className="w-full rounded-md border border-zinc-800 bg-zinc-900 px-3 py-2 text-zinc-100 outline-none focus:border-indigo-500"
                    />
                  </div>
                </>
              )}
            </div>

            <div className="flex justify-end gap-2 border-t border-zinc-800 px-5 py-3.5">
              <button
                type="button"
                onClick={() => setDrawer(null)}
                className="rounded-md border border-zinc-700 px-3 py-1.5 text-xs text-zinc-300 hover:bg-zinc-900"
              >
                取消
              </button>
              <button
                type="button"
                onClick={async () => {
                  try {
                    if (drawer === "create_dev") {
                      const res = await api.createDeveloper({
                        email: fDevEmail,
                        nickname: fDevNick,
                        max_apps: Number(fDevQuota) || 5,
                      });
                      setOneTimeSecret({
                        label: `新开发者 ${res.developer.email} 初始密码`,
                        value: res.initial_password,
                      });
                      setFDevEmail("");
                      setFDevNick("");
                      await loadBootstrap();
                    } else if (drawer === "create_app") {
                      const res = await api.createApp({
                        name: fAppName,
                        description: fAppDesc,
                        multi_device: fAppMulti,
                        allow_client_register: fAppReg,
                      });
                      setFAppName("");
                      setFAppDesc("");
                      await loadBootstrap();
                      setSelectedAppId(res.app.app_id);
                      setPage("app_clients");
                      notify("ok", `已创建 ${res.app.app_id}，请添加包名白名单`);
                    } else if (drawer === "add_client" && selectedApp) {
                      await api.addClient(selectedApp.app_id, {
                        platform: fCliPlat,
                        identifier: fCliIdent,
                        remark: fCliRemark,
                      });
                      setFCliIdent("");
                      setFCliRemark("");
                      await loadAppDetails(selectedApp.app_id, userSearch);
                      await loadBootstrap();
                      notify("ok", "白名单包名已生效");
                    } else if (drawer === "create_key" && selectedApp) {
                      const res = await api.createKey(selectedApp.app_id, {
                        name: fKeyName,
                        scopes: fKeyScopes,
                      });
                      setOneTimeSecret({
                        label: `HMAC Secret（Key ID: ${res.key.key_id}）`,
                        value: res.secret,
                      });
                      setFKeyName("");
                      await loadAppDetails(selectedApp.app_id, userSearch);
                      await loadBootstrap();
                    } else if (drawer === "import_user" && selectedApp) {
                      await api.importUser(selectedApp.app_id, fUserExt, fUserNick);
                      setFUserExt("");
                      setFUserNick("");
                      await loadAppDetails(selectedApp.app_id, userSearch);
                      notify("ok", "已导入 IM 终端用户");
                    }
                    setDrawer(null);
                  } catch (e) {
                    notify("err", (e as Error).message);
                  }
                }}
                className="rounded-md bg-indigo-500 px-3.5 py-1.5 text-xs font-medium text-white hover:bg-indigo-400"
              >
                确认提交
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
