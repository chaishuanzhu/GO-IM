import ProjectDescription

// Xcode 未继承 shell 的 JAVA_HOME 时回退到 Android Studio 自带 JBR（Gradle 8.14 不支持 JDK 25）。
let embedSharedFramework = """
set -e
if [ -z "$JAVA_HOME" ] && [ -d "/Applications/Android Studio.app/Contents/jbr/Contents/Home" ]; then
  export JAVA_HOME="/Applications/Android Studio.app/Contents/jbr/Contents/Home"
fi
cd "$SRCROOT/.."
./gradlew :app:shared:embedAndSignAppleFrameworkForXcode
"""

let project = Project(
    name: "iosApp",
    organizationName: "GOIM",
    targets: [
        .target(
            name: "GOIMKMP",
            destinations: .iOS,
            product: .app,
            bundleId: "com.goim.kmp",
            deploymentTargets: .iOS("16.0"),
            infoPlist: .extendingDefault(
                with: [
                    "CFBundleDisplayName": "GO-IM",
                    "CFBundleShortVersionString": "$(MARKETING_VERSION)",
                    "CFBundleVersion": "$(CURRENT_PROJECT_VERSION)",
                    "CFBundleIconName": "AppIcon",
                    "UILaunchScreen": [:],
                    "CADisableMinimumFrameDurationOnPhone": true,
                    "NSMicrophoneUsageDescription": "发送语音消息需要使用麦克风",
                    "NSCameraUsageDescription": "拍照发送图片需要使用相机",
                    "NSPhotoLibraryUsageDescription": "发送图片和视频需要访问相册",
                    "NSAppTransportSecurity": [
                        "NSAllowsLocalNetworking": true,
                    ],
                ]
            ),
            sources: ["Sources/**"],
            resources: ["Resources/**"],
            scripts: [
                .pre(
                    script: embedSharedFramework,
                    name: "Compile Kotlin Framework",
                    basedOnDependencyAnalysis: false
                ),
            ],
            settings: .settings(
                base: [
                    "DEVELOPMENT_TEAM": "8PHCHYD8X3",
                    "CODE_SIGN_ENTITLEMENTS": "GOIMKMP.entitlements",
                    "SWIFT_VERSION": "5.0",
                    "ENABLE_USER_SCRIPT_SANDBOXING": "NO",
                    "MARKETING_VERSION": "1.0.0",
                    "CURRENT_PROJECT_VERSION": "1",
                    "ASSETCATALOG_COMPILER_APPICON_NAME": "AppIcon",
                    "FRAMEWORK_SEARCH_PATHS": "$(inherited) $(SRCROOT)/../app/shared/build/xcode-frameworks/$(CONFIGURATION)/$(SDK_NAME)",
                    "OTHER_LDFLAGS": "$(inherited) -framework Shared",
                ],
                configurations: [
                    .debug(name: "Debug", settings: ["APS_ENVIRONMENT": "development"]),
                    .release(name: "Release", settings: ["APS_ENVIRONMENT": "production"]),
                ]
            )
        ),
    ]
)
