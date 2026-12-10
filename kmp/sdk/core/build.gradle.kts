import org.jetbrains.kotlin.gradle.plugin.mpp.KotlinNativeTarget
import org.jetbrains.kotlin.gradle.plugin.mpp.apple.XCFramework
import org.jetbrains.kotlin.konan.target.Family

plugins {
    alias(libs.plugins.goim.kmp.library)
}

// iOS：把内部模块静态链接进一个 GoImSdkCore.xcframework（与 Android/Desktop 的 fat 包一致，只发一个入口）。
val sdkCoreXcframework = XCFramework("GoImSdkCore")

kotlin {
    targets.withType<KotlinNativeTarget>().configureEach {
        if (konanTarget.family == Family.IOS) {
            binaries.framework {
                baseName = "GoImSdkCore"
                isStatic = true
                sdkCoreXcframework.add(this)
                // 对 Swift 暴露的 API 面；其余内部模块代码仍会被静态链接进 framework。
                export(projects.core.model)
                export(projects.core.domain)
                export(projects.data.repository)
                export(libs.kotlinx.coroutines.core)
            }
        }
    }

    sourceSets {
        commonMain.dependencies {
            // Public API surface hosts compile against.
            api(projects.core.model)
            api(projects.core.domain)
            api(projects.data.repository)
            api(libs.kotlinx.coroutines.core)

            // Implementation details (fat AAR/JAR embeds project code; POM keeps third-party).
            implementation(projects.data.network)
            implementation(projects.data.storage)
        }
        commonTest.dependencies {
            implementation(libs.kotlinx.coroutines.test)
        }
        getByName("desktopTest").dependencies {
            implementation(libs.sqlite.bundled)
            implementation(libs.okio.fakefilesystem)
        }
    }
}

// zip 形式的 XCFramework，发布为 Maven 工件 sdk-core-xcframework。
val zipSdkCoreXcframework by tasks.registering(Zip::class) {
    dependsOn("assembleGoImSdkCoreXCFramework")
    from(sdkCoreXcframework.outputDirectory)
    archiveBaseName.set("sdk-core-xcframework")
    destinationDirectory.set(layout.buildDirectory.dir("distributions"))
}

publishing {
    publications.withType<MavenPublication>().configureEach {
        pom {
            name.set("GO-IM SDK Core")
            description.set(
                "GO-IM Core SDK (no UI): session, messages, conversations, groups, friends, media. " +
                    "Hosts supply account login UI and push vendor SDKs.",
            )
        }
    }
}
