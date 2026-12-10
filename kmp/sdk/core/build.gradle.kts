import org.jetbrains.kotlin.gradle.plugin.mpp.KotlinNativeTarget
import org.jetbrains.kotlin.gradle.plugin.mpp.apple.XCFramework
import org.jetbrains.kotlin.konan.target.Family

plugins {
    alias(libs.plugins.goim.kmp.library)
    alias(libs.plugins.kotlinSerialization)
    alias(libs.plugins.ksp)
    alias(libs.plugins.room)
    alias(libs.plugins.wire)
}

wire {
    sourcePath {
        srcDir(rootProject.file("../api/proto"))
        include("message.proto")
    }
    kotlin {}
}

// iOS 原生（Swift/Xcode）接入用的静态 XCFramework
val sdkCoreXcframework = XCFramework("GoImSdkCore")

kotlin {
    targets.withType<KotlinNativeTarget>().configureEach {
        if (konanTarget.family == Family.IOS) {
            binaries.framework {
                baseName = "GoImSdkCore"
                isStatic = true
                sdkCoreXcframework.add(this)
                export(libs.kotlinx.coroutines.core)
            }
        }
    }

    sourceSets {
        commonMain.dependencies {
            api(libs.kotlinx.coroutines.core)
            api(libs.kermit)
            api(libs.ktor.client.core)
            api(libs.okio)
            api(libs.room.runtime)
            api(libs.wire.runtime)
            implementation(libs.kotlinx.serialization.json)
            implementation(libs.ktor.client.websockets)
            implementation(libs.ktor.client.content.negotiation)
            implementation(libs.ktor.serialization.kotlinx.json)
            implementation(libs.ktor.network)
            implementation(libs.multiplatform.settings)
            implementation(libs.sqlite.bundled)
        }
        androidMain.dependencies {
            implementation(libs.ktor.client.okhttp)
            implementation(libs.androidx.security.crypto)
            implementation(libs.androidx.exifinterface)
        }
        getByName("desktopMain").dependencies {
            implementation(libs.ktor.client.okhttp)
        }
        iosMain.dependencies {
            implementation(libs.ktor.client.darwin)
        }
        commonTest.dependencies {
            implementation(libs.kotlinx.coroutines.test)
            implementation(libs.ktor.client.mock)
        }
        getByName("desktopTest").dependencies {
            implementation(libs.sqlite.bundled)
            implementation(libs.ktor.client.mock)
            implementation(libs.okio.fakefilesystem)
        }
    }
}

room {
    schemaDirectory("$projectDir/schemas")
}

dependencies {
    listOf("kspAndroid", "kspDesktop", "kspIosArm64", "kspIosSimulatorArm64").forEach {
        add(it, libs.room.compiler)
    }
}

val zipSdkCoreXcframework by tasks.registering(Zip::class) {
    dependsOn("assembleGoImSdkCoreReleaseXCFramework")
    from(layout.buildDirectory.dir("XCFrameworks/release"))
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
