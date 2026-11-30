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
    security unlock-keychain "$IOS_KEYCHAIN" 2>/dev/null || true
    # shellcheck disable=SC2086
    security list-keychains -d user -s "$IOS_KEYCHAIN" $ORIG_KEYCHAINS
    SIGN_KC="$IOS_KEYCHAIN"
fi

IDENTITY=$(security find-identity -v -p codesigning "$SIGN_KC" \
    | sed -n 's/.*"\(Apple Distribution: .*\)"$/\1/p' | head -1)
[ -n "$IDENTITY" ] || { echo "钥匙串里没有 Apple Distribution 证书：$SIGN_KC" >&2; exit 1; }
echo "签名身份：$IDENTITY"

echo "==> 下载 / 安装 App Store 描述文件"
if [ -z "$PROFILE_ID" ]; then
    PROFILE_ID=$(asc profiles list --paginate --output json | python3 -c "
import json, sys
name = sys.argv[1]
items = json.load(sys.stdin)
if isinstance(items, dict):
    items = items.get('data', [])
for x in items:
    a = x.get('attributes', {})
    if (a.get('name') == name and a.get('profileType') == 'IOS_APP_STORE'
            and a.get('profileState') == 'ACTIVE'):
        print(x['id'])
        break
" "$PROFILE_NAME")
fi
[ -n "$PROFILE_ID" ] || { echo "找不到描述文件：$PROFILE_NAME" >&2; exit 1; }
PROFILE_PATH="$WORK/appstore.mobileprovision"
asc profiles download --id "$PROFILE_ID" --output "$PROFILE_PATH" >/dev/null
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
