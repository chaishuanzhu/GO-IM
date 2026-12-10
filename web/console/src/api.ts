export interface ConsoleUser {
  id: number;
  email: string;
  nickname: string;
  role: "super_admin" | "developer";
  status: number;
  max_apps: number;
  must_change_password: boolean;
  created_at: number;
  used_apps?: number;
}

export interface AppRecord {
  app_id: string;
  owner_id: number;
  name: string;
  description: string;
  status: number;
  allow_client_register: boolean;
  multi_device: "single" | "per_platform" | "unlimited";
  webhook_url: string;
  webhook_events?: string;
  before_send_url?: string;
  webhook_secret_set?: boolean; // 密钥只写不读，仅告知是否已设置
  created_at: number;
  enabled_clients?: number;
  enabled_keys?: number;
}

export type PlatformType = "android" | "ios" | "macos" | "windows" | "linux" | "web";

export interface ClientIdentity {
  id: number;
  app_id: string;
  platform: PlatformType;
  identifier: string;
  remark: string;
  enabled: boolean;
  created_at: number;
}

export interface ApiKeyItem {
  key_id: string;
  app_id: string;
  name: string;
  scopes: string;
  enabled: boolean;
  last_used_at: number;
  expires_at: number;
  created_at: number;
}

export interface ImUserView {
  uid: string;
  app_id: string;
  external_id: string;
  nickname: string;
  online: boolean;
  disabled: boolean;
  token_version: number;
  created_at: number;
}

export interface AuditLog {
  id: number;
  category: string;
  actor: string;
  action: string;
  app_id: string;
  target: string;
  result: string;
  detail: string;
  created_at: number;
}

export interface OverviewStats {
  total_developers: number;
  active_developers: number;
  total_apps: number;
  active_apps: number;
  online_im_users: number;
  rejected_24h: number;
  total_audit_logs: number;
  app_auth_mode: string;
}

const TOKEN_KEY = "goim_console_token";

export function getToken(): string {
  return localStorage.getItem(TOKEN_KEY) || "";
}

export function setToken(tok: string) {
  if (tok) localStorage.setItem(TOKEN_KEY, tok);
  else localStorage.removeItem(TOKEN_KEY);
}

async function req<T>(path: string, init: RequestInit = {}): Promise<T> {
  const token = getToken();
  const headers: Record<string, string> = {
    "Content-Type": "application/json",
    ...(init.headers as Record<string, string> | undefined),
  };
  if (token) {
    headers["Authorization"] = `Bearer ${token}`;
  }
  const res = await fetch(`/console/v1/${path}`, { ...init, headers });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) {
    throw new Error(data.error || `HTTP ${res.status}`);
  }
  return data as T;
}

export const api = {
  login: (email: string, password: string) =>
    req<{ token: string; user: ConsoleUser }>("auth/login", {
      method: "POST",
      body: JSON.stringify({ email, password }),
    }),
  me: () =>
    req<{ user: ConsoleUser; used_apps: number; app_auth_mode: string }>("auth/me"),
  changePassword: (old_password: string, new_password: string) =>
    req<{ ok: boolean }>("auth/change-password", {
      method: "POST",
      body: JSON.stringify({ old_password, new_password }),
    }),
  overview: () => req<OverviewStats>("overview"),
  listDevelopers: () => req<{ developers: ConsoleUser[] }>("developers"),
  createDeveloper: (payload: {
    email: string;
    nickname: string;
    max_apps: number;
    password?: string;
  }) =>
    req<{ developer: ConsoleUser; initial_password: string }>("developers", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  updateDeveloper: (id: number, payload: { status?: number; max_apps?: number }) =>
    req<{ developer: ConsoleUser }>(`developers/${id}`, {
      method: "PATCH",
      body: JSON.stringify(payload),
    }),
  listAuditLogs: (category = "", limit = 50) =>
    req<{ logs: AuditLog[]; total: number }>(
      `audit-logs?limit=${limit}${category ? `&category=${encodeURIComponent(category)}` : ""}`
    ),
  listApps: () => req<{ apps: AppRecord[] }>("apps"),
  createApp: (payload: {
    name: string;
    description: string;
    multi_device: string;
    allow_client_register: boolean;
  }) =>
    req<{ app: AppRecord }>("apps", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  updateApp: (
    appId: string,
    payload: Partial<AppRecord> & { webhook_secret?: string }
  ) =>
    req<{ app: AppRecord }>(`apps/${encodeURIComponent(appId)}`, {
      method: "PATCH",
      body: JSON.stringify(payload),
    }),
  listClients: (appId: string) =>
    req<{ clients: ClientIdentity[] }>(`apps/${encodeURIComponent(appId)}/clients`),
  addClient: (
    appId: string,
    payload: { platform: PlatformType; identifier: string; remark: string }
  ) =>
    req<{ client: ClientIdentity }>(`apps/${encodeURIComponent(appId)}/clients`, {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  toggleClient: (appId: string, id: number, enabled: boolean) =>
    req<{ ok: boolean }>(`apps/${encodeURIComponent(appId)}/clients/${id}`, {
      method: "PATCH",
      body: JSON.stringify({ enabled }),
    }),
  deleteClient: (appId: string, id: number) =>
    req<{ ok: boolean }>(`apps/${encodeURIComponent(appId)}/clients/${id}`, {
      method: "DELETE",
    }),
  simulateClient: (appId: string, platform: PlatformType, identifier: string) =>
    req<{ allowed: boolean; code: string }>(
      `apps/${encodeURIComponent(appId)}/clients/simulate`,
      { method: "POST", body: JSON.stringify({ platform, identifier }) }
    ),
  listKeys: (appId: string) =>
    req<{ keys: ApiKeyItem[] }>(`apps/${encodeURIComponent(appId)}/keys`),
  createKey: (
    appId: string,
    payload: { name: string; scopes: string }
  ) =>
    req<{ key: ApiKeyItem; secret: string }>(`apps/${encodeURIComponent(appId)}/keys`, {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  toggleKey: (appId: string, keyId: string, enabled: boolean) =>
    req<{ ok: boolean }>(
      `apps/${encodeURIComponent(appId)}/keys/${encodeURIComponent(keyId)}`,
      { method: "PATCH", body: JSON.stringify({ enabled }) }
    ),
  deleteKey: (appId: string, keyId: string) =>
    req<{ ok: boolean }>(
      `apps/${encodeURIComponent(appId)}/keys/${encodeURIComponent(keyId)}`,
      { method: "DELETE" }
    ),
  listUsers: (appId: string, q = "") =>
    req<{ users: ImUserView[]; total: number }>(
      `apps/${encodeURIComponent(appId)}/users${q ? `?q=${encodeURIComponent(q)}` : ""}`
    ),
  importUser: (appId: string, external_id: string, nickname: string) =>
    req<{ user: ImUserView }>(`apps/${encodeURIComponent(appId)}/users`, {
      method: "POST",
      body: JSON.stringify({ external_id, nickname }),
    }),
  disableUser: (appId: string, uid: string, disabled: boolean) =>
    req<{ ok: boolean }>(
      `apps/${encodeURIComponent(appId)}/users/${encodeURIComponent(uid)}/disable`,
      { method: "POST", body: JSON.stringify({ disabled }) }
    ),
  revokeUserToken: (appId: string, uid: string) =>
    req<{ token_version: number }>(
      `apps/${encodeURIComponent(appId)}/users/${encodeURIComponent(uid)}/revoke-token`,
      { method: "POST" }
    ),
};
