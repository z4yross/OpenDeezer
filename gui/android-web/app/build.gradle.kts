plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
}

// The release number has one home: internal/version. This app follows it and
// adds its own revision, because it is released from a fork between upstream
// releases:
//
//   versionName = <upstream>-web.<revision>        e.g. 3.1.4-web.2
//   versionCode = major*1_000_000 + minor*10_000 + patch*100 + revision
//
// The revision (0..99) comes from -PwebRevision, which the release workflow
// takes from the tag (web-3.1.4-web.2). Every release must raise the version
// code, or Android (and Obtainium) will not see it as an update.
val upstreamVersion: String = run {
    val src = rootProject.file("../../internal/version/version.go").readText()
    Regex("""const\s+Number\s*=\s*"(\d+\.\d+\.\d+)"""").find(src)?.groupValues?.get(1)
        ?: throw GradleException("no release number (const Number = \"x.y.z\") in internal/version/version.go")
}
val webRevision: Int = (providers.gradleProperty("webRevision").orNull ?: "0").toIntOrNull()
    ?.takeIf { it in 0..99 }
    ?: throw GradleException("webRevision must be a number from 0 to 99")
val webVersionCode: Int = upstreamVersion.split(".").map { it.toInt() }.let { (major, minor, patch) ->
    if (minor > 99 || patch > 99) throw GradleException("version $upstreamVersion does not fit the versionCode scheme")
    major * 1_000_000 + minor * 10_000 + patch * 100 + webRevision
}

android {
    namespace = "io.github.z4yross.opendeezer"
    compileSdk = 35
    // The version the SDK on the build machine is expected to have; without
    // it the Android Gradle plugin downloads its own default.
    buildToolsVersion = "35.0.0"

    defaultConfig {
        // Not the upstream id (fr.cyclooo.opendeezer): this app installs next
        // to the upstream one and is signed with its own key.
        applicationId = "io.github.z4yross.opendeezer"
        minSdk = 24
        targetSdk = 34
        versionCode = webVersionCode
        versionName = "$upstreamVersion-web.$webRevision"
    }

    // Release signing is driven by environment variables, set by CI from the
    // fork's secrets (see README.md). The keystore is PKCS12; its single
    // password is used for both store and key. Without them a release build
    // is left unsigned, so it still compiles on a machine without the key.
    signingConfigs {
        create("release") {
            val ksPath = System.getenv("ANDROID_KEYSTORE_FILE")
            if (ksPath != null && file(ksPath).exists()) {
                storeFile = file(ksPath)
                storeType = "PKCS12"
                storePassword = System.getenv("ANDROID_KEYSTORE_PASSWORD")
                keyAlias = System.getenv("ANDROID_KEY_ALIAS")
                keyPassword = System.getenv("ANDROID_KEY_PASSWORD")
                enableV1Signing = true
                enableV2Signing = true
                enableV3Signing = true
            }
        }
    }

    buildTypes {
        debug {
            // A debug build is signed with the machine's debug key. Its own id
            // lets it sit next to a release install instead of clashing with
            // it over the signature.
            applicationIdSuffix = ".debug"
            versionNameSuffix = "-debug"
            resValue("string", "app_name", "OpenDeezer Web (debug)")
        }
        release {
            isMinifyEnabled = false
            resValue("string", "app_name", "OpenDeezer Web")
            if (System.getenv("ANDROID_KEYSTORE_FILE") != null) {
                signingConfig = signingConfigs.getByName("release")
            }
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    kotlinOptions {
        jvmTarget = "17"
    }

    buildFeatures {
        buildConfig = true
    }

    packaging {
        jniLibs {
            // The engine library is built by Go, already stripped (-s -w).
            keepDebugSymbols += "**/libopendeezer.so"
        }
    }
}

// The engine (corelib built for Android, with the web UI embedded) is not
// compiled by Gradle: build.ps1 / build.sh put it in src/main/jniLibs first.
val checkEngineLibrary = tasks.register("checkEngineLibrary") {
    val jniLibs = layout.projectDirectory.dir("src/main/jniLibs")
    doLast {
        val libs = jniLibs.asFileTree.matching { include("*/libopendeezer.so") }
        if (libs.isEmpty) {
            throw GradleException(
                "no engine library in ${jniLibs.asFile}: run build.ps1 (Windows) or build.sh, which build it before Gradle",
            )
        }
    }
}
tasks.named("preBuild") { dependsOn(checkEngineLibrary) }

dependencies {
    implementation("androidx.core:core-ktx:1.13.1")
    // MediaSessionCompat + MediaStyle notification for the playback service.
    implementation("androidx.media:media:1.7.0")
    testImplementation("junit:junit:4.13.2")
}
