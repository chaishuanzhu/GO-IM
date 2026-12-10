import org.gradle.api.Plugin
import org.gradle.api.Project
import org.gradle.api.publish.PublishingExtension
import org.gradle.api.publish.maven.MavenPublication
import org.gradle.kotlin.dsl.configure
import org.gradle.kotlin.dsl.withType
import org.jetbrains.kotlin.gradle.dsl.KotlinMultiplatformExtension

/**
 * 将 `:sdk:core` 与 `:sdk:uikit` 两个 KMP SDK 模块发布到 Maven（本机 + 可选 GitHub Packages）。
 *
 * 所有内部代码已收拢进 `:sdk:core` 与 `:sdk:uikit`，直接走标准 KMP `maven-publish`，
 * Android / Desktop / iOS 均无需 fat 包合并。
 */
class GoImPublishConventionPlugin : Plugin<Project> {
    override fun apply(target: Project) = with(target) {
        pluginManager.apply("maven-publish")

        group = "com.goim"
        val sdkVersion = rootProject.findProperty("goim.sdk.version")?.toString()?.takeIf { it.isNotBlank() }
            ?: "0.1.0-SNAPSHOT"
        version = sdkVersion

        val baseArtifact = path.removePrefix(":").replace(':', '-')

        pluginManager.withPlugin("org.jetbrains.kotlin.multiplatform") {
            extensions.configure<KotlinMultiplatformExtension> {
                androidTarget {
                    publishLibraryVariants("release")
                }
            }
        }

        afterEvaluate {
            extensions.configure<PublishingExtension> {
                publications.withType<MavenPublication>().configureEach {
                    groupId = "com.goim"
                    version = sdkVersion
                    artifactId = when {
                        name.contains("kotlinMultiplatform", ignoreCase = true) -> baseArtifact
                        name.equals("androidRelease", ignoreCase = true) -> "$baseArtifact-android"
                        else -> "$baseArtifact-${name.lowercase()}"
                    }
                    pom {
                        name.set(baseArtifact)
                        description.set("GO-IM KMP SDK artifact $baseArtifact")
                        url.set("https://github.com/chaishuanzhu/GO-IM")
                    }
                }
            }
        }

        extensions.configure<PublishingExtension> {
            val token = System.getenv("GITHUB_TOKEN")
                ?: System.getenv("GH_TOKEN")
                ?: ""
            val actor = System.getenv("GITHUB_ACTOR") ?: ""
            if (token.isNotBlank() && actor.isNotBlank()) {
                repositories {
                    maven {
                        name = "GitHubPackages"
                        url = uri("https://maven.pkg.github.com/chaishuanzhu/GO-IM")
                        credentials {
                            username = actor
                            password = token
                        }
                    }
                }
            }
        }
    }
}

/** 仅库模块发布（跳过 app）。 */
internal fun Project.applyGoImPublishIfLibrary() {
    if (path.startsWith(":app")) return
    pluginManager.apply("goim.kmp.publish")
}
