#!/usr/bin/env bash
# 在 go-im-test 写入推送配置与密钥（于 Jenkins node('docker') + k8s-deployer-kubeconfig 下运行）。
# 环境变量：
#   GOIM_APNS_P12         APNs .p12/.pfx 全文（可选）
#   GOIM_APNS_P12_PASSWORD APNs 证书密码（可选）
#   GOIM_FCM_CREDENTIALS  Firebase 服务账号 JSON 全文（可选）
#   APNS_TOPIC / APNS_PRODUCTION（可选，有默认）
set -euo pipefail
NS="${K8S_NS:-go-im-test}"
k() { kubectl -n "$NS" "$@"; }

export APNS_TOPIC="${APNS_TOPIC:-com.goim.kmp}"
# 测试环境默认 sandbox（Xcode 开发描述文件）；TestFlight / 生产包连生产网关并设 APNS_PRODUCTION=true
export APNS_PRODUCTION="${APNS_PRODUCTION:-false}"

tmpdir=$(mktemp -d)
trap 'rm -rf "$tmpdir"' EXIT

# 合并写入 goim-push：只更新提供的键，避免只传 FCM 时把 APNs p12 冲掉
if [[ -n "${GOIM_APNS_P12:-}" || -n "${GOIM_APNS_P12_PASSWORD:-}" || -n "${GOIM_FCM_CREDENTIALS:-}" ]]; then
  args=()
  # 先导出已有 secret 的键（没有则空）
  if k get secret goim-push >/dev/null 2>&1; then
    k get secret goim-push -o json >"$tmpdir/existing-push.json"
    python3 - "$tmpdir" <<'PY'
import base64, json, os, pathlib, sys
td = pathlib.Path(sys.argv[1])
d = json.load(open(td / "existing-push.json"))
data = d.get("data") or {}
for k, v in data.items():
    (td / k).write_bytes(base64.b64decode(v))
print("existing keys:", sorted(data))
PY
    [[ -f "$tmpdir/GOIM_APNS_P12" ]] && args+=(--from-file=GOIM_APNS_P12="$tmpdir/GOIM_APNS_P12")
    [[ -f "$tmpdir/GOIM_APNS_P12_PASSWORD" ]] && args+=(--from-file=GOIM_APNS_P12_PASSWORD="$tmpdir/GOIM_APNS_P12_PASSWORD")
    [[ -f "$tmpdir/GOIM_FCM_CREDENTIALS" ]] && args+=(--from-file=GOIM_FCM_CREDENTIALS="$tmpdir/GOIM_FCM_CREDENTIALS")
  fi
  [[ -n "${GOIM_APNS_P12:-}" ]] && printf '%s' "$GOIM_APNS_P12" >"$tmpdir/apns.p12" && args+=(--from-file=GOIM_APNS_P12="$tmpdir/apns.p12")
  [[ -n "${GOIM_APNS_P12_PASSWORD:-}" ]] && args+=(--from-literal=GOIM_APNS_P12_PASSWORD="$GOIM_APNS_P12_PASSWORD")
  [[ -n "${GOIM_FCM_CREDENTIALS:-}" ]] && printf '%s' "$GOIM_FCM_CREDENTIALS" >"$tmpdir/fcm.json" && args+=(--from-file=GOIM_FCM_CREDENTIALS="$tmpdir/fcm.json")
  # kubectl 同名 key 后者覆盖前者
  k create secret generic goim-push "${args[@]}" --dry-run=client -o yaml | k apply -f -
  echo "goim-push secret applied (merged)"
else
  echo "WARN: no GOIM_APNS_P12 / GOIM_APNS_P12_PASSWORD / GOIM_FCM_CREDENTIALS; skip goim-push secret"
fi

k get secret goim-config -o jsonpath='{.data.config\.json}' | base64 -d >"$tmpdir/config.json"
python3 - "$tmpdir/config.json" <<'PY'
import json, os, sys
path = sys.argv[1]
with open(path) as f:
    cfg = json.load(f)
gw = cfg.setdefault("gateway", {})
push = gw.setdefault("push", {})
push["enabled"] = True
push["include_body"] = False
push["debounce_sec"] = int(os.environ.get("PUSH_DEBOUNCE_SEC", "30"))
push["rate_per_min"] = int(os.environ.get("PUSH_RATE_PER_MIN", "60"))
push["fcm_project_id"] = os.environ.get("FCM_PROJECT_ID", push.get("fcm_project_id") or "")
push.pop("apns_key_id", None)
push.pop("apns_team_id", None)
push["apns_topic"] = os.environ["APNS_TOPIC"]
push["apns_production"] = os.environ.get("APNS_PRODUCTION", "false").lower() in ("1", "true", "yes")
with open(path, "w") as f:
    json.dump(cfg, f, indent=4, ensure_ascii=False)
    f.write("\n")
print("push.enabled=", push["enabled"], "apns_topic=", push["apns_topic"], "production=", push["apns_production"])
PY

k create secret generic goim-config --from-file=config.json="$tmpdir/config.json" --dry-run=client -o yaml | k apply -f -
echo "goim-config updated"

k get deploy gateway -o json >"$tmpdir/gw.json"
python3 - "$tmpdir/gw.json" <<'PY'
import json, sys
path = sys.argv[1]
with open(path) as f:
    d = json.load(f)
c = d["spec"]["template"]["spec"]["containers"][0]
env_from = c.setdefault("envFrom", [])
env_from[:] = [e for e in env_from if ((e.get("secretRef") or {}).get("name")) != "goim-push"]
names = {((e.get("secretRef") or {}).get("name")) for e in env_from}
changed = False
for name in ("goim-apps",):
    if name not in names:
        env_from.append({"secretRef": {"name": name, "optional": True}})
        changed = True
env = c.setdefault("env", [])
by_name = {e.get("name"): e for e in env if isinstance(e, dict) and e.get("name")}
def ensure(name, value=None, secret_key=None):
    global changed
    want = {"name": name}
    if secret_key is None:
        want["value"] = value
    else:
        want["valueFrom"] = {"secretKeyRef": {"name": "goim-push", "key": secret_key, "optional": True}}
    if by_name.get(name) != want:
        by_name[name] = want
        changed = True
ensure("GOIM_FCM_CREDENTIALS_FILE", "/etc/im-push/GOIM_FCM_CREDENTIALS")
ensure("GOIM_APNS_P12_FILE", "/etc/im-push/GOIM_APNS_P12")
ensure("GOIM_APNS_P12_PASSWORD", secret_key="GOIM_APNS_P12_PASSWORD")
others = [e for e in env if not (isinstance(e, dict) and e.get("name") in by_name)]
c["env"] = others + [by_name[k] for k in sorted(by_name)]
vols = d["spec"]["template"]["spec"].setdefault("volumes", [])
if not any(v.get("name") == "push-secret" for v in vols):
    vols.append({"name": "push-secret", "secret": {"secretName": "goim-push", "optional": True}})
    changed = True
mounts = c.setdefault("volumeMounts", [])
want_mount = {"name": "push-secret", "mountPath": "/etc/im-push", "readOnly": True}
if not any(m.get("name") == "push-secret" for m in mounts):
    mounts.append(want_mount)
    changed = True
with open(path, "w") as f:
    json.dump(d, f)
print("envFrom_changed=", changed)
PY
k apply -f "$tmpdir/gw.json"

k rollout restart deployment/gateway
k rollout status deployment/gateway --timeout=5m
echo "--- push-related logs ---"
k logs deploy/gateway --tail=80 | grep -E '\[push\]|\[main\] push' || echo "(no push log lines yet)"
echo "configure-push-test done"
