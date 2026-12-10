plugins {
    alias(libs.plugins.goim.kmp.compose)
    alias(libs.plugins.kotlinSerialization)
}

kotlin {
    sourceSets {
        commonMain.dependencies {
            // Same-version Core is required; hosts depending on UIKit need not declare Core.
            api(projects.sdk.core)
            api(libs.compose.material.icons.core)
            api(libs.androidx.navigation.compose)
            api(libs.androidx.lifecycle.viewmodel.compose)
            api(libs.androidx.lifecycle.runtime.compose)
            api(libs.coil.compose)

            implementation(libs.kotlinx.datetime)
            implementation(libs.kotlinx.serialization.json)
            implementation(libs.filekit.dialogs.compose)
            implementation(libs.koin.core)
            implementation(libs.koin.compose)
            implementation(libs.kermit)
        }
        androidMain.dependencies {
            implementation(libs.coil.gif)
            implementation(libs.androidx.activity.compose)
        }
        getByName("desktopMain").dependencies {
            implementation(libs.pdfbox)
        }
        commonTest.dependencies {
            implementation(libs.kotlinx.coroutines.test)
        }
        getByName("desktopTest").dependencies {
            implementation(compose.desktop.currentOs)
        }
    }
}

publishing {
    publications.withType<MavenPublication>().configureEach {
        pom {
            name.set("GO-IM SDK UIKit")
            description.set(
                "GO-IM UIKit: default Compose Multiplatform chat UI and replaceable slots on top of sdk-core. " +
                    "Does not include host account login/registration.",
            )
        }
    }
}
