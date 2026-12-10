#!/usr/bin/env bash
# 签名打出 App Store IPA，并可选上传到 TestFlight。
#
# 用法：ios-testflight.sh <输出 .ipa>
# 在 kmp/ 目录调用；本脚本负责 tuist generate → archive → export →（可选）asc builds upload。
#
# 环境变量：
#   VERSION、BUILD_NUMBER 必填
#   签名二选一：
#     1) IOS_DIST_P12 + IOS_DIST_P12_PASSWORD → 导入临时钥匙串（推荐给 Jenkins）
#     2) 未设 P12 时用 IOS_KEYCHAIN（默认 ~/Library/Keychains/iOSDevKeychain-db）里的
#        Apple Distribution 身份（node-mac 本机已有证时可直接用）
#   ASC_KEY_ID、ASC_ISSUER_ID、ASC_PRIVATE_KEY_PATH 必填（下载描述文件 + 上传）
#   ASC_APP_ID / GOIM_IOS_ASC_APP_ID：默认 6840840914（com.goim.kmp）
#   UPLOAD_TESTFLIGHT 默认 true；TEAM_ID 默认 8PHCHYD8X3；BUNDLE_ID 默认 com.goim.kmp
#   PROFILE_NAME 默认 "GO-IM KMP App Store"；PROFILE_ID 可选
set -euo pipefail

IPA_OUT="${1:?用法：$0 <输出 .ipa>}"
: "${VERSION:?}" "${BUILD_NUMBER:?}"
: "${ASC_KEY_ID:?}" "${ASC_ISSUER_ID:?}" "${ASC_PRIVATE_KEY_PATH:?}"

TEAM_ID="${TEAM_ID:-8PHCHYD8X3}"
BUNDLE_ID="${BUNDLE_ID:-com.goim.kmp}"
PROFILE_NAME="${PROFILE_NAME:-GO-IM KMP App Store}"
PROFILE_ID="${PROFILE_ID:-}"
UPLOAD_TESTFLIGHT="${UPLOAD_TESTFLIGHT:-true}"
# GO-IM（com.goim.kmp）在 App Store Connect 的数字 ID
ASC_APP_ID="${ASC_APP_ID:-${GOIM_IOS_ASC_APP_ID:-6840840914}}"
export ASC_BYPASS_KEYCHAIN="${ASC_BYPASS_KEYCHAIN:-1}"
IOS_KEYCHAIN="${IOS_KEYCHAIN:-$HOME/Library/Keychains/iOSDevKeychain-db}"

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

WORK=$(mktemp -d)
ORIG_KEYCHAINS=$(security list-keychains -d user | tr -d '"')
KC=""
KC_PASSWORD=""
cleanup() {
    # shellcheck disable=SC2086
    security list-keychains -d user -s $ORIG_KEYCHAINS || true
    if [ -n "$KC" ]; then
        security delete-keychain "$KC" 2>/dev/null || true
    fi
    rm -rf "$WORK"
}
trap cleanup EXIT

if [ -n "${IOS_DIST_P12:-}" ]; then
    : "${IOS_DIST_P12_PASSWORD:?IOS_DIST_P12 已设时需要 IOS_DIST_P12_PASSWORD}"
    echo "==> 导入 Apple Distribution 证书到临时钥匙串"
    KC="$WORK/signing.keychain-db"
    KC_PASSWORD=$(uuidgen)
    security create-keychain -p "$KC_PASSWORD" "$KC"
    security set-keychain-settings -lut 3600 "$KC"
    security unlock-keychain -p "$KC_PASSWORD" "$KC"
    security import "$IOS_DIST_P12" -k "$KC" -f pkcs12 -P "$IOS_DIST_P12_PASSWORD" \
        -T /usr/bin/codesign -T /usr/bin/security -T /usr/bin/xcodebuild
    security set-key-partition-list -S apple-tool:,apple:,codesign: -s -k "$KC_PASSWORD" "$KC" >/dev/null
    # shellcheck disable=SC2086
    security list-keychains -d user -s "$KC" $ORIG_KEYCHAINS
    SIGN_KC="$KC"
else
    [ -f "$IOS_KEYCHAIN" ] || { echo "未设 IOS_DIST_P12，且找不到 IOS_KEYCHAIN=$IOS_KEYCHAIN" >&2; exit 1; }
    echo "==> 使用本机钥匙串：$IOS_KEYCHAIN"
    # 自动解锁：优先用 IOS_KEYCHAIN_PASSWORD 显式解锁（失败即报错）；
    # 未设密码时沿用钥匙串已有的解锁状态（不要覆盖本机钥匙串的 no-timeout 设置）。
    if [ -n "${IOS_KEYCHAIN_PASSWORD:-}" ]; then
        security unlock-keychain -p "$IOS_KEYCHAIN_PASSWORD" "$IOS_KEYCHAIN" \
            || { echo "解锁钥匙串失败：$IOS_KEYCHAIN（检查 IOS_KEYCHAIN_PASSWORD）" >&2; exit 1; }
    else
        security unlock-keychain "$IOS_KEYCHAIN" 2>/dev/null || true
    fi
    # shellcheck disable=SC2086
    security list-keychains -d user -s "$IOS_KEYCHAIN" $ORIG_KEYCHAINS
    SIGN_KC="$IOS_KEYCHAIN"
fi

IDENTITY_LINE=$(security find-identity -v -p codesigning "$SIGN_KC" \
    | grep '"Apple Distribution: ' | head -1 || true)
IDENTITY_SHA1=$(printf '%s\n' "$IDENTITY_LINE" | awk '{print $2}')
IDENTITY=$(printf '%s\n' "$IDENTITY_LINE" | sed -n 's/.*"\(Apple Distribution: .*\)"$/\1/p')
if [ -z "$IDENTITY" ]; then
    # 区分「没有证书」与「证书已过期」（过期证书不会出现在 -v 列表里）
    EXPIRED=$(security find-identity -p codesigning "$SIGN_KC" 2>/dev/null \
        | grep 'Apple Distribution: ' | grep -c 'CSSMERR_TP_CERT_EXPIRED' || true)
    if [ "$EXPIRED" -gt 0 ]; then
        echo "Apple Distribution 证书已过期（$SIGN_KC），需在开发者后台或通过 asc certificates create 续签并更新钥匙串 / IOS_DIST_P12" >&2
    else
        echo "钥匙串里没有可用的 Apple Distribution 证书：$SIGN_KC" >&2
    fi
    exit 1
fi
echo "签名身份：$IDENTITY ($IDENTITY_SHA1)"

echo "==> 下载 / 安装 App Store 描述文件"
PROFILE_PATH="$WORK/appstore.mobileprovision"
profile_matches_cert() {
    python3 - "$1" "$2" <<'PY'
import hashlib, plistlib, subprocess, sys
raw = subprocess.check_output(['security', 'cms', '-D', '-i', sys.argv[1]])
pl = plistlib.loads(raw)
want = sys.argv[2].upper()
certs = [hashlib.sha1(c).hexdigest().upper() for c in pl.get('DeveloperCertificates', [])]
sys.exit(0 if want in certs else 1)
PY
}

if [ -z "$PROFILE_ID" ]; then
    PROFILE_ID=$(asc profiles list --paginate --output json | python3 -c "
import datetime, json, sys
name = sys.argv[1]
now = datetime.datetime.now(datetime.timezone.utc)
items = json.load(sys.stdin)
if isinstance(items, dict):
    items = items.get('data', [])
for x in items:
    a = x.get('attributes', {})
    if a.get('name') != name or a.get('profileType') != 'IOS_APP_STORE' or a.get('profileState') != 'ACTIVE':
        continue
    exp = a.get('expirationDate', '')
    if exp:
        try:
            dt = datetime.datetime.fromisoformat(exp.replace('Z', '+00:00'))
            if dt <= now:
                continue
        except ValueError:
            pass
    print(x['id'])
    break
" "$PROFILE_NAME")
fi

NEED_RECREATE=false
if [ -n "$PROFILE_ID" ]; then
    asc profiles download --id "$PROFILE_ID" --output "$PROFILE_PATH" >/dev/null
    if ! profile_matches_cert "$PROFILE_PATH" "$IDENTITY_SHA1"; then
        echo "描述文件 $PROFILE_NAME ($PROFILE_ID) 未包含当前证书 $IDENTITY_SHA1，将自动重建"
        NEED_RECREATE=true
    fi
else
    echo "未找到有效描述文件：$PROFILE_NAME，将自动重建"
    NEED_RECREATE=true
fi

if [ "$NEED_RECREATE" = "true" ]; then
    # 清理同名的过期/失效 App Store 描述文件
    STALE_IDS=$(asc profiles list --paginate --output json | python3 -c "
import json, sys
name = sys.argv[1]
items = json.load(sys.stdin)
if isinstance(items, dict):
    items = items.get('data', [])
for x in items:
    a = x.get('attributes', {})
    if a.get('name') == name and a.get('profileType') == 'IOS_APP_STORE':
        print(x['id'])
" "$PROFILE_NAME")
    for sid in $STALE_IDS; do
        asc profiles delete --id "$sid" --confirm >/dev/null || true
    done

    BUNDLE_RES_ID=$(asc bundle-ids list --paginate --output json | python3 -c "
import json, sys
bid = sys.argv[1]
items = json.load(sys.stdin)
if isinstance(items, dict):
    items = items.get('data', [])
for x in items:
    if x.get('attributes', {}).get('identifier') == bid:
        print(x['id'])
        break
" "$BUNDLE_ID")
    [ -n "$BUNDLE_RES_ID" ] || { echo "ASC 中找不到 Bundle ID：$BUNDLE_ID" >&2; exit 1; }

    CERT_RES_ID=$(asc certificates list --paginate --output json | python3 -c "
import base64, hashlib, json, sys
want = sys.argv[1].upper()
items = json.load(sys.stdin)
if isinstance(items, dict):
    items = items.get('data', [])
for x in items:
    c = x.get('attributes', {}).get('certificateContent', '')
    if not c:
        continue
    if hashlib.sha1(base64.b64decode(c)).hexdigest().upper() == want:
        print(x['id'])
        break
" "$IDENTITY_SHA1")
    [ -n "$CERT_RES_ID" ] || { echo "ASC 中找不到与本地证书 $IDENTITY_SHA1 匹配的证书记录" >&2; exit 1; }

    PROFILE_ID=$(asc profiles create \
        --name "$PROFILE_NAME" \
        --profile-type IOS_APP_STORE \
        --bundle "$BUNDLE_RES_ID" \
        --certificate "$CERT_RES_ID" \
        --output json | python3 -c "
import json, sys
d = json.load(sys.stdin)
print(d.get('data', d)['id'])
")
    [ -n "$PROFILE_ID" ] || { echo "自动重建描述文件失败：$PROFILE_NAME" >&2; exit 1; }
    rm -f "$PROFILE_PATH"
    asc profiles download --id "$PROFILE_ID" --output "$PROFILE_PATH" >/dev/null
fi

PROFILE_UUID=$(python3 -c "
import plistlib, subprocess, sys
raw = subprocess.check_output(['security', 'cms', '-D', '-i', sys.argv[1]])
print(plistlib.loads(raw)['UUID'])
" "$PROFILE_PATH")
DEST="$HOME/Library/MobileDevice/Provisioning Profiles/${PROFILE_UUID}.mobileprovision"
mkdir -p "$(dirname "$DEST")"
cp -f "$PROFILE_PATH" "$DEST"
echo "描述文件：$PROFILE_NAME ($PROFILE_ID) UUID=$PROFILE_UUID"

echo "==> tuist generate"
(cd iosApp && tuist generate --no-open)

ARCHIVE="$WORK/GOIMKMP.xcarchive"
EXPORT_DIR="$WORK/export"
EXPORT_PLIST="$WORK/ExportOptions.plist"
mkdir -p "$EXPORT_DIR"
cat > "$EXPORT_PLIST" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>method</key>
	<string>app-store-connect</string>
	<key>teamID</key>
	<string>${TEAM_ID}</string>
	<key>signingStyle</key>
	<string>manual</string>
	<key>signingCertificate</key>
	<string>Apple Distribution</string>
	<key>provisioningProfiles</key>
	<dict>
		<key>${BUNDLE_ID}</key>
		<string>${PROFILE_NAME}</string>
	</dict>
	<key>destination</key>
	<string>export</string>
	<key>stripSwiftSymbols</key>
	<true/>
	<key>uploadSymbols</key>
	<true/>
</dict>
</plist>
EOF

ARCHIVE_FLAGS=(
    -workspace iosApp/iosApp.xcworkspace
    -scheme GOIMKMP
    -configuration Release
    -sdk iphoneos
    -destination 'generic/platform=iOS'
    -archivePath "$ARCHIVE"
    DEVELOPMENT_TEAM="$TEAM_ID"
    CODE_SIGN_STYLE=Manual
    CODE_SIGN_IDENTITY="$IDENTITY"
    PROVISIONING_PROFILE="$PROFILE_UUID"
    PROVISIONING_PROFILE_SPECIFIER="$PROFILE_NAME"
    MARKETING_VERSION="$VERSION"
    CURRENT_PROJECT_VERSION="$BUILD_NUMBER"
    OTHER_CODE_SIGN_FLAGS="--keychain $SIGN_KC"
)

echo "==> archive (${VERSION} / ${BUILD_NUMBER})"
xcodebuild "${ARCHIVE_FLAGS[@]}" archive

echo "==> export IPA"
xcodebuild -exportArchive \
    -archivePath "$ARCHIVE" \
    -exportPath "$EXPORT_DIR" \
    -exportOptionsPlist "$EXPORT_PLIST"

EXPORTED=$(find "$EXPORT_DIR" -maxdepth 1 -name '*.ipa' | head -1)
[ -n "$EXPORTED" ] || { echo "export 未产出 IPA：$EXPORT_DIR" >&2; ls -la "$EXPORT_DIR" >&2; exit 1; }
mkdir -p "$(dirname "$IPA_OUT")"
cp -f "$EXPORTED" "$IPA_OUT"
echo "IPA：$IPA_OUT ($(du -h "$IPA_OUT" | awk '{print $1}'))"

if [ "$UPLOAD_TESTFLIGHT" != "true" ]; then
    echo "跳过 TestFlight 上传 (UPLOAD_TESTFLIGHT=${UPLOAD_TESTFLIGHT})"
    exit 0
fi
[ -n "$ASC_APP_ID" ] || { echo "上传 TestFlight 需要 ASC_APP_ID" >&2; exit 1; }

echo "==> 上传 TestFlight (app ${ASC_APP_ID})"
asc builds upload \
    --app "$ASC_APP_ID" \
    --ipa "$IPA_OUT" \
    --version "$VERSION" \
    --build-number "$BUILD_NUMBER" \
    --wait \
    --output json --pretty
echo "TestFlight 上传完成：${VERSION} (${BUILD_NUMBER})"
