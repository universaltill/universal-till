import org.gradle.api.artifacts.component.ModuleComponentIdentifier

plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android") version "2.0.21"
}

// Release signing (ADR-0023's "still open" item, closed 2026-07-26): a
// self-signed key, not a Play Store cert — sideloaded APK distribution,
// same "no Google contact" posture as the rest of this app. Read from env
// vars (CI decodes ANDROID_KEYSTORE_BASE64 to a file and exports the path)
// rather than gradle.properties/local.properties, so the real passwords
// never touch disk in a form that could get committed by accident. PKCS12
// keystores require identical store/key passwords (keytool enforces this),
// so one password covers both.
val releaseKeystorePath = System.getenv("ANDROID_KEYSTORE_PATH")
val releaseKeystorePassword = System.getenv("ANDROID_KEYSTORE_PASSWORD")
val releaseKeyAlias = System.getenv("ANDROID_KEY_ALIAS")
val releaseSigningConfigured =
    !releaseKeystorePath.isNullOrBlank() && !releaseKeystorePassword.isNullOrBlank() && !releaseKeyAlias.isNullOrBlank()

// ut-docs#6395: the Play upload key (separate from the release key above).
val uploadKeystorePath = System.getenv("ANDROID_UPLOAD_KEYSTORE_PATH")
val uploadKeystorePassword = System.getenv("ANDROID_UPLOAD_KEYSTORE_PASSWORD")
val uploadKeyAlias = System.getenv("ANDROID_UPLOAD_KEY_ALIAS")
val uploadSigningConfigured =
    !uploadKeystorePath.isNullOrBlank() && !uploadKeystorePassword.isNullOrBlank() && !uploadKeyAlias.isNullOrBlank()

// ut-docs#1541: one APK per device ABI. The universal APK (both ABIs) was
// 150 MB because every device downloaded the other ABI's 73 MB libgojni.so
// it can never load. Each flavor bakes its OWN update URL into BuildConfig
// (installUpdate() still takes no argument, ADR via ut-docs#1246), and the
// universal build also carries the fixed per-ABI table so a till on it moves
// to its own ABI's package on the next update (UpdateLogic.updateApkUrl).
//
// release.yml publishes these stable names on every release; the universal
// one keeps the legacy name every v0.34.x till already has baked in.
//
// ut-docs#5271: the base of those names is the Gradle property
// updateApkUrlBase. An independent operator's build passes
// -PupdateApkUrlBase=https://…/ (release.yml derives it from the repository it
// releases to); unset = ours. Build-time only: nothing at runtime can move it
// (ADR via ut-docs#1246). An empty or malformed value fails the build — never
// a fallback to our releases.
val defaultUpdateApkUrlBase = "https://github.com/universaltill/universal-till/releases/latest/download/"

// ut-docs#5271: mirrors internal/releasesource's base rules (ut-docs#4080).
// A strict allow-list also keeps the value safe inside BuildConfig's Java
// string literal (no '"', '\\', '$', whitespace).
fun isValidUpdateApkUrlBase(v: String): Boolean {
    if (v.length > 512) return false
    val m = Regex(
        "^https://([a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)*)" +
            "(?::([0-9]{1,5}))?(/(?:[A-Za-z0-9_~-][A-Za-z0-9._~-]*/)*)$",
    ).matchEntire(v) ?: return false
    val (host, port, path) = m.destructured
    if (port.isNotEmpty() && port.toInt() !in 1..65535) return false
    if (host == "github.com") {
        return Regex("^/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/releases/latest/download/$").matches(path) &&
            port.isEmpty()
    }
    // Other GitHub hosts are not release-download bases (cf. #4080 Parse).
    return !(host.endsWith(".github.com") || host.endsWith(".githubusercontent.com"))
}

val updateApkUrlBase = (project.findProperty("updateApkUrlBase") as String?) ?: defaultUpdateApkUrlBase
require(isValidUpdateApkUrlBase(updateApkUrlBase)) {
    "updateApkUrlBase must be an https URL ending in '/' (lower-case host, no userinfo, " +
        "query, fragment, port 0 or dot segments; on github.com exactly " +
        "/<owner>/<repo>/releases/latest/download/), got '$updateApkUrlBase' (ut-docs#5271)"
}
val updateApkUrlArm64 = updateApkUrlBase + "unitill-pos-android-arm64-latest.apk"
val updateApkUrlArmv7 = updateApkUrlBase + "unitill-pos-android-armv7-latest.apk"
val updateApkUrlUniversal = updateApkUrlBase + "unitill-pos-android-latest.apk"

// CI passes -PversionCode=MAJOR*1000000+MINOR*1000+PATCH (release.yml). Each
// flavor's real versionCode is base*10 + an ABI digit: universal 0, armv7 1,
// arm64 2. Monotonic over every earlier release (v0.34.1 was 34001; the next
// release's universal build is ≥ 340010), and arm64 ranks highest, so a
// 64-bit device that moves off the universal build never "downgrades" onto a
// 32-bit package of the same release.
val baseVersionCode = (project.findProperty("versionCode") as String?)?.toIntOrNull() ?: 1

// ut-docs#5436 / ADR-0179: the APK signer certificates the in-app updater
// accepts. From the committed apk-signer-sha256.txt; a build may override
// with -PutApkSignerPins=<comma list> (driven tests with a test key; an
// EMPTY value builds dormant). release.yml never overrides and checks each
// built APK against the file (scripts/ci/check-apk-signer-pin.sh).
val apkSignerPinsOverride = project.findProperty("utApkSignerPins") as String?
val apkSignerPins: List<String> =
    (
        apkSignerPinsOverride?.split(',')
            ?: file("apk-signer-sha256.txt").readLines().map { it.substringBefore('#') }
    ).map { it.trim() }
        .filter { it.isNotEmpty() }
require(
    apkSignerPins.size <= 4 &&
        apkSignerPins.all { Regex("^[0-9a-f]{64}$").matches(it) } &&
        apkSignerPins.toSet().size == apkSignerPins.size,
) {
    "APK signer pins (apk-signer-sha256.txt or -PutApkSignerPins) must be 0-4 distinct 64-lowercase-hex digests"
}
require(apkSignerPinsOverride != null || apkSignerPins.isNotEmpty()) {
    "apk-signer-sha256.txt must list at least one digest (an empty pin set needs an explicit -PutApkSignerPins=)"
}

// ADR-0194 §2.3 (ut-docs#6388): the install channel (see defaultConfig). Any
// value outside the four names becomes "appstore" (fail closed).
val installChannelProp = (project.findProperty("installChannel") as String?) ?: "sideload"
val installChannel = if (installChannelProp in listOf("sideload", "play", "appstore", "direct")) installChannelProp else "appstore"

// ut-docs#7093 / ADR-0235: the `reader` flavor (on-reader app) EXISTS only when this invocation asks for it: a task
// naming it (assembleReaderDebug, testReaderDebugUnitTest, assembleReaderRelease...) or -PreaderApp=true (IDE sync).
// Same condition as settings.gradle.kts's Kotlin 2.3.21 bump (Stripe Terminal 6.0.0 metadata), so every shipped build
// keeps Kotlin 2.0.21 and has no reader variant at all.
val readerBuild =
    (project.findProperty("readerApp") as String?) == "true" ||
        gradle.startParameter.taskNames.any { Regex("Reader(Debug|Release)").containsMatchIn(it) }

// Review S7: a Play build (any assemble/bundle/publish task naming "Play", e.g.
// bundlePlayRelease) and ANY bundle* task (an AAB only goes to a store; early
// review F4: bundleUniversalRelease would ship "sideload") must carry -PinstallChannel=play, otherwise it would ship
// with plan purchase and self-update switched ON. Refuse at graph time.
gradle.taskGraph.whenReady {
    val playTask = allTasks.firstOrNull {
        it.project == project && Regex("^(assemble|bundle|publish|package).*Play|^bundle[A-Z]\\w*(Release|Debug)$", RegexOption.IGNORE_CASE).containsMatchIn(it.name)
    }
    // Review F16: the reverse. An .aab is a Play artefact only; a bundle task of
    // any other flavor (bundleUniversalRelease, ...) would be an upload candidate
    // stamped as sideload, so refuse it by task name too.
    val strayBundle = allTasks.firstOrNull {
        it.project == project && Regex("^bundle.*Release$").matches(it.name) && !it.name.contains("Play", ignoreCase = true)
    }
    if (strayBundle != null) {
        throw GradleException("Task ${strayBundle.name} builds an .aab outside the play flavor; only bundlePlayRelease is allowed (ADR-0194 §2.4).")
    }
    // ADR-0235 D3: the `reader` channel is hard-wired in its flavor block, never a -PinstallChannel value, and an
    // AAB is not a Stripe artefact: the stray-bundle check above already refuses bundle*Release for it.
    if (installChannelProp == "reader") {
        throw GradleException("-PinstallChannel=reader is not allowed: the reader flavor hard-wires its own channel (ADR-0235 D3).")
    }
    allTasks.firstOrNull { it.project == project && Regex("^bundleReader(Debug|Release)$").matches(it.name) }?.let {
        throw GradleException("Task ${it.name}: an .aab is not a Stripe artefact; the reader ships as an APK only (ADR-0235).")
    }
    // ADR-0235 D1/D10 (review R5): a reader invocation compiles the WHOLE build with Kotlin 2.3.21
    // (settings.gradle.kts). It must never also build or test a shipped flavor, e.g. `assembleRelease -PreaderApp=true`
    // or `assembleArm64Release assembleReaderRelease`: that artefact would not be the 2.0.21 build CI proves.
    if (readerBuild) {
        allTasks.firstOrNull {
            it.project == project && Regex("(Arm64|Armv7|Universal|Play)(Debug|Release)").containsMatchIn(it.name)
        }?.let {
            throw GradleException(
                "Task ${it.name} belongs to a shipped flavor, but this invocation is a reader build (Kotlin 2.3.21). " +
                    "Build the reader flavor in its own invocation, e.g. ./gradlew assembleReaderRelease (ADR-0235).",
            )
        }
    }
    if (playTask != null && installChannel != "play") {
        throw GradleException("Task ${playTask.name} builds for Google Play but installChannel is '$installChannel' (from -PinstallChannel). Pass -PinstallChannel=play (ADR-0194 §2.3).")
    }
}

// #3048 / ADR-0125 Amendment 1: Stripe Terminal Tap to Pay. COMPILE-TIME flag,
// default OFF, honoured by the arm64 flavor ONLY (the SDK is arm-only and
// Android 13+; universal carries armv7 and so is excluded on purpose). Off =
// the SDK is not on the classpath, a no-op stub is compiled, the manifest
// gains nothing and the bridge is never registered. release.yml never passes
// it (scripts/ci/guard-android-tap-to-pay-flag.sh fails any workflow that
// does, until a signed-off card adds android/tap-to-pay-release-approved.txt).
val tapToPay = (project.findProperty("tapToPay") as String?) == "true"
// ut-docs#6538 A2: reader mode (this phone as the card reader for a main till). COMPILE-TIME flag, default OFF, separate from
// tapToPay (it needs it too: the collect runs on the same Stripe engine). Off = the activity is disabled in the manifest.
val readerMode = (project.findProperty("readerMode") as String?) == "true"
val stripeTerminalVersion = "6.0.0"

android {
    namespace = "com.universaltill.pos"
    compileSdk = 36
    // ut-docs#6935: pinned, AGP's default NDK is not installed in CI. Keep in sync
    // with the `sdkmanager ndk;` lines in android-ci.yml, release.yml, play-publish.yml.
    ndkVersion = "28.2.13676358"

    defaultConfig {
        applicationId = "com.universaltill.pos"
        // Matches `gomobile bind -androidapi 24` below — keep these in sync.
        minSdk = 24
        targetSdk = 36
        // CI overrides both via -PversionName=/-PversionCode= from the real
        // release tag (see release.yml); local/unconfigured builds keep
        // these dev defaults. versionCode must strictly increase for
        // Android's own package manager to treat a new APK as an upgrade
        // (matters even for sideloading, not just Play) — release.yml
        // derives it deterministically from the semver tag.
        // The per-ABI digit is added by each product flavor below (#1541).
        versionCode = baseVersionCode * 10
        versionName = (project.findProperty("versionName") as String?) ?: "0.1.0-dev"
        buildConfigField("boolean", "READER_MODE_ENABLED", "$readerMode")
        manifestPlaceholders["readerModeEnabled"] = "$readerMode"
        // ut-docs#7093 / ADR-0235 D1: the on-reader app (Stripe S710, Apps on Devices). true ONLY in the `reader`
        // flavor; every flavor block below also sets it explicitly, never from a Gradle property.
        buildConfigField("boolean", "ON_READER_APP", "false")
        // ut-docs#3466: runs src/androidTest (connectedArm64DebugAndroidTest,
        // on a device or emulator — not part of android-ci.yml's compile-only
        // assemble gate).
        testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner"
        // The self-update fields (UPDATE_APK_URL*, APK_SIGNER_SHA256S) are NOT
        // here: only the sideload flavors define them (sideloadUpdateFields
        // below), so the play flavor's BuildConfig carries no update URL or
        // signer pin at all (ut-docs#6409).
        // ADR-0194 §2.3 (ut-docs#6388): the install channel, passed to Go once
        // before Mobile.start (TillService.kt). Build-time only. Today's three
        // abi flavors are the GitHub-release (sideload) APK, so that is the
        // default. A store flavor (e.g. a future "play" dimension) MUST set its
        // own value in its flavor block; -PinstallChannel= overrides for a CI
        // build. Any value outside the four names becomes "appstore" (fail
        // closed: no purchase, no link-out, no self-update). Signing untouched.
        buildConfigField("String", "INSTALL_CHANNEL", "\"$installChannel\"")
    }

    signingConfigs {
        // ut-docs#6395: the Play UPLOAD key, a different key from the release
        // key above (Play App Signing holds the app key). Env var NAMES only.
        if (uploadSigningConfigured) {
            create("upload") {
                storeFile = file(uploadKeystorePath!!)
                storePassword = uploadKeystorePassword
                keyAlias = uploadKeyAlias
                keyPassword = uploadKeystorePassword
            }
        }
        if (releaseSigningConfigured) {
            create("release") {
                storeFile = file(releaseKeystorePath!!)
                storePassword = releaseKeystorePassword
                keyAlias = releaseKeyAlias
                keyPassword = releaseKeystorePassword
            }
        }
    }


    // ut-docs#1541: tasks are assemble{Arm64,Armv7,Universal}{Debug,Release}.
    flavorDimensions += "abi"
    // ut-docs#1541/#5436: the self-update BuildConfig fields, sideload flavors only.
    fun com.android.build.api.dsl.ApplicationProductFlavor.sideloadUpdateFields() {
        // the fixed ABI -> package table a universal build picks from by
        // Build.SUPPORTED_ABIS[0]. Compile-time, never page input.
        buildConfigField("String", "UPDATE_APK_URL_ARM64", "\"$updateApkUrlArm64\"")
        buildConfigField("String", "UPDATE_APK_URL_ARMV7", "\"$updateApkUrlArmv7\"")
        // ADR-0179: pinned APK signer certificate digests ("" = dormant).
        buildConfigField("String", "APK_SIGNER_SHA256S", "\"${apkSignerPins.joinToString(",")}\"")
        signingConfigs.findByName("release")?.let { signingConfig = it }
    }
    productFlavors {
        create("arm64") {
            dimension = "abi"
            sideloadUpdateFields()
            ndk { abiFilters += "arm64-v8a" }
            versionCode = baseVersionCode * 10 + 2
            buildConfigField("String", "UPDATE_APK_URL", "\"$updateApkUrlArm64\"")
            buildConfigField("boolean", "UPDATE_UNIVERSAL", "false")
            buildConfigField("boolean", "TAP_TO_PAY_ENABLED", "$tapToPay")
            buildConfigField("boolean", "ON_READER_APP", "false")
        }
        create("armv7") {
            dimension = "abi"
            sideloadUpdateFields()
            ndk { abiFilters += "armeabi-v7a" }
            versionCode = baseVersionCode * 10 + 1
            buildConfigField("String", "UPDATE_APK_URL", "\"$updateApkUrlArmv7\"")
            buildConfigField("boolean", "UPDATE_UNIVERSAL", "false")
            // Hard-coded: -PtapToPay is ignored here (armv7 and Android < 13).
            buildConfigField("boolean", "TAP_TO_PAY_ENABLED", "false")
            buildConfigField("boolean", "ON_READER_APP", "false")
        }
        create("universal") {
            dimension = "abi"
            sideloadUpdateFields()
            ndk { abiFilters += listOf("arm64-v8a", "armeabi-v7a") }
            versionCode = baseVersionCode * 10
            buildConfigField("String", "UPDATE_APK_URL", "\"$updateApkUrlUniversal\"")
            buildConfigField("boolean", "UPDATE_UNIVERSAL", "true")
            // Hard-coded false on purpose: universal carries armv7 and cannot ship the arm-only SDK path.
            buildConfigField("boolean", "TAP_TO_PAY_ENABLED", "false")
            buildConfigField("boolean", "ON_READER_APP", "false")
        }
        // ADR-0194 / ut-docs#6409: the Google Play bundle (bundlePlayRelease).
        // versionCode base*10+5 (universal 0, armv7 1, arm64 2, play 5) keeps
        // it monotonic with every sideload release. 64-bit is included: both
        // ABIs ship in the one bundle and Play serves each device its own.
        // The channel is hard-wired here, never taken from -PinstallChannel,
        // so a Play bundle cannot be stamped as anything else. No update URL,
        // no signer pin, no install permission (src/play has no update code,
        // see AndroidManifest in src/sideload). Signed with the UPLOAD key
        // only; Play App Signing re-signs with the app key (#6395).
        create("play") {
            dimension = "abi"
            ndk {
                abiFilters += listOf("arm64-v8a", "armeabi-v7a")
                // ut-docs#6935: ship the native symbol table in the bundle so Play
                // can symbolicate native crashes (check-aab.sh asserts it).
                debugSymbolLevel = "SYMBOL_TABLE"
            }
            versionCode = baseVersionCode * 10 + 5
            buildConfigField("String", "INSTALL_CHANNEL", "\"play\"")
            buildConfigField("String", "UPDATE_APK_URL", "\"\"")
            buildConfigField("boolean", "UPDATE_UNIVERSAL", "false")
            // #3048: Tap to Pay is dark on Play too (the stub, no Stripe SDK).
            buildConfigField("boolean", "TAP_TO_PAY_ENABLED", "false")
            buildConfigField("boolean", "ON_READER_APP", "false")
            signingConfigs.findByName("upload")?.let { signingConfig = it }
        }
        // ut-docs#7093 / ADR-0235: the on-reader app for the Stripe S710 (Apps on Devices). Default OFF in the sense
        // that nothing publishes it: release.yml never names it (scripts/ci/guard-android-reader-flag.sh), Stripe
        // deploys it from their Dashboard. Own application id (never installs over a shop tablet), channel hard-wired
        // "reader" (never -PinstallChannel), arm64 only, minSdk 29 for this flavor ONLY, versionCode base*10+6.
        // No self-update code, no update URL, no signer pin: src/sideload is NOT added (src/play stand-in instead).
        // Everything that needs the real device is blocked:env (android/README.md "On-reader app").
        if (readerBuild) create("reader") {
            dimension = "abi"
            applicationIdSuffix = ".reader"
            // Per-flavor override: the global minSdk (24) stays for every other flavor (ADR-0235 D9).
            minSdk = 29
            ndk { abiFilters += "arm64-v8a" }
            versionCode = baseVersionCode * 10 + 6
            buildConfigField("String", "INSTALL_CHANNEL", "\"reader\"")
            buildConfigField("String", "UPDATE_APK_URL", "\"\"")
            buildConfigField("boolean", "UPDATE_UNIVERSAL", "false")
            // The phone Tap to Pay SDK is not on this flavor's classpath; ON_READER_APP selects the Apps on Devices engine.
            buildConfigField("boolean", "TAP_TO_PAY_ENABLED", "false")
            buildConfigField("boolean", "ON_READER_APP", "true")
            // #6538 phone-as-reader mode is independent and forced off here (a -PreaderMode build must not leak in).
            buildConfigField("boolean", "READER_MODE_ENABLED", "false")
            manifestPlaceholders["readerModeEnabled"] = "false"
        }
    }

    // ut-docs#6409: the in-app updater (code, manifest permission, FileProvider,
    // its unit tests) is a sideload-only source set. The play flavor compiles
    // src/play instead, an inert stand-in.
    sourceSets {
        for (f in listOf("arm64", "armv7", "universal")) {
            getByName(f) {
                java.srcDir("src/sideload/java")
                res.srcDir("src/sideload/res")
                manifest.srcFile("src/sideload/AndroidManifest.xml")
            }
            getByName("test${f.replaceFirstChar { it.uppercase() }}") {
                java.srcDir("src/testSideload/java")
            }
        }
    }

    // The app switches language in-app (AppCompatDelegate per-app locales), so
    // the bundle must NOT split by language or a device would only get its OS
    // language.
    bundle {
        language { enableSplit = false }
    }

    // #3048: one `abi` dimension, so flavor source sets only. The stub is what
    // every shipped build compiles; the real Stripe adapter and its manifest
    // overlay exist only for arm64 with -PtapToPay=true.
    sourceSets {
        getByName("armv7").java.srcDir("src/ttpStub/java")
        getByName("universal").java.srcDir("src/ttpStub/java")
        getByName("play").java.srcDir("src/ttpStub/java")
        getByName("arm64").java.srcDir(if (tapToPay) "src/ttpReal/java" else "src/ttpStub/java")
        if (tapToPay) {
            // The overlay merges ON TOP of src/sideload (a source set has one manifest file; putting it on
            // the arm64 flavor replaced the sideload manifest, ut-docs#126).
            for (v in listOf("arm64Debug", "arm64Release")) maybeCreate(v).manifest.srcFile("src/ttpReal/AndroidManifest.xml")
        }
        // ut-docs#7093 / ADR-0235: reader = the real Apps on Devices side + the inert stand-ins it needs
        // (play: SelfUpdateActivity, ttpStub: TapToPayPlatform); NOT src/sideload. Everyone else gets the stub twin,
        // so no Apps on Devices class is in their dex. The reader manifest overlay is src/reader/AndroidManifest.xml
        // (picked up by the flavor name).
        if (readerBuild) {
            getByName("reader") {
                java.srcDir("src/readerReal/java")
                java.srcDir("src/play/java")
                java.srcDir("src/ttpStub/java")
            }
        }
        for (f in listOf("arm64", "armv7", "universal", "play")) getByName(f).java.srcDir("src/readerStub/java")
    }

    // ut-docs#1541: compress libgojni.so inside the APK (74.5 MB -> ~35 MB per
    // ABI). The modern default stores it uncompressed so it can be mmapped
    // straight from the APK; the cost of compressing is that Android extracts
    // it at install (~75 MB on disk), which a till has room for — the download
    // size is what every shop pays on every update.
    packaging {
        jniLibs {
            useLegacyPackaging = true
        }
    }

    buildTypes {
        // ut-docs#7327: the DEBUG build installs side by side with the shop's
        // real release app (com.universaltill.pos), never over it: a different
        // application id, so a different data dir, FileProvider authorities
        // (${applicationId}.updates / .captures) and launcher entry, and a
        // distinct label (src/debug/AndroidManifest.xml). Release, play and
        // sideload variants are untouched. The debug key differs from the
        // release key, so a same-id install would be refused or force an
        // uninstall that wipes the till's data.
        debug {
            applicationIdSuffix = ".sbs"
            versionNameSuffix = "-sbs"
        }
        release {
            isMinifyEnabled = false
            // Unconfigured (no ANDROID_KEYSTORE_* env vars — the local/dev
            // default): leave unsigned rather than silently falling back to
            // the debug key, so an accidental `assembleRelease` on a dev
            // machine can't produce something that LOOKS like a real signed
            // release build but isn't (an unsigned APK simply refuses to
            // install, a clear/loud failure instead of a quiet trust gap).
            // Signing is per flavor (sideload: release key; play: upload key),
            // set where each flavor is declared.
        }
    }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    // ut-docs#412: BuildConfig generation is opt-in as of AGP 8.0 — without
    // this, MainActivity's BuildConfig.DEBUG check (gating the debug-only
    // status bar) fails to compile with "unresolved reference: BuildConfig"
    // in every build, debug and release alike (caught by independent
    // review before merge, 2026-08-07).
    buildFeatures {
        buildConfig = true
    }
    // CaptureShotTest reads the merged manifest and the xml resources.
    testOptions { unitTests.isIncludeAndroidResources = true }
}

// #3048: the compilerOptions DSL (kotlinOptions.jvmTarget is a hard error from Kotlin 2.2+,
// which the -PtapToPay=true build uses; the same JVM 17 target as before).
kotlin {
    compilerOptions {
        jvmTarget.set(org.jetbrains.kotlin.gradle.dsl.JvmTarget.JVM_17)
    }
}

// The version CI stamps into defaultConfig.versionName above, read from the
// same -PversionName=$VERSION Gradle property that block reads ("0.1.0-dev"
// for an unconfigured local build), so the Go library and the APK manifest
// can never report different versions for the same build.
//
// Read from the project property rather than back out of
// android.defaultConfig.versionName purely to keep this Exec task
// independent of AGP's extension model — NOT for configuration-ordering
// reasons: the android { } block above is evaluated before this line (build
// scripts run top-to-bottom), and commandLine(...) below runs later still,
// inside tasks.register's lazy configuration action. Either read would work.
//
// The one cost of that choice is that the "0.1.0-dev" fallback is spelled
// twice; keep it identical to defaultConfig.versionName's above. Only
// unconfigured local builds can ever observe a drift — every CI/release
// build passes -PversionName explicitly, and verify-versions in
// .github/workflows/release.yml fails the release if the .so's stamped
// version is not exactly the release version.
val goVersionForLdflags = (project.findProperty("versionName") as String?) ?: "0.1.0-dev"

// ADR-0158: release builds compile the marketplace plugin-signing key in.
// CI exports UT_MARKETPLACE_KEY_HEX (scripts/ci/resolve-marketplace-key.sh);
// the -X is appended only when it is set, so a local build stays a source
// build (env/lazy-fetch key). verify-versions in release.yml fails a release
// whose .so lacks it.
val marketplaceKeyHex = System.getenv("UT_MARKETPLACE_KEY_HEX").orEmpty()
// ADR-0178: the release-signing public keys (comma list, scripts/ci/
// resolve-release-keys.sh); empty keeps the SHA-256-only updater check.
val releaseKeysHex = System.getenv("UT_RELEASE_KEYS_HEX").orEmpty()
require(Regex("^([0-9a-f]{64}(,[0-9a-f]{64}){0,3})?$").matches(releaseKeysHex)) {
    "UT_RELEASE_KEYS_HEX must be empty or 1-4 comma-separated 64-hex keys"
}
// ut-docs#8428: Universal Till's first-party plugin-publisher key
// (scripts/ci/resolve-publisher-key.sh), stamped beside the marketplace key
// (guard-publisher-key-stamped.sh); empty = no plugin is first-party.
// verify-versions in release.yml fails a release whose .so lacks it.
val firstPartyPublisherKeyHex = System.getenv("UT_FIRST_PARTY_PUBLISHER_KEY_HEX").orEmpty()
require(Regex("^([0-9a-f]{64})?$").matches(firstPartyPublisherKeyHex)) {
    "UT_FIRST_PARTY_PUBLISHER_KEY_HEX must be empty or 64 lowercase hex characters"
}
val marketplaceKeyLdflag = if (marketplaceKeyHex.isEmpty()) "" else {
    require(Regex("^[0-9a-f]{64}$").matches(marketplaceKeyHex)) {
        "UT_MARKETPLACE_KEY_HEX must be 64 lowercase hex characters"
    }
    // ut-docs#8428: play-publish.yml has no post-build check, so refuse here.
    require(firstPartyPublisherKeyHex.isNotEmpty()) {
        "UT_MARKETPLACE_KEY_HEX is set but UT_FIRST_PARTY_PUBLISHER_KEY_HEX is empty"
    }
    " -X github.com/universaltill/universal-till/internal/buildinfo.MarketplacePublicKey=$marketplaceKeyHex -X github.com/universaltill/universal-till/internal/buildinfo.FirstPartyPublisherKey=$firstPartyPublisherKeyHex -X github.com/universaltill/universal-till/internal/buildinfo.ReleasePublicKeys=$releaseKeysHex"
}

// ADR-0160 §6: internal/buildinfo.BuildDate is the source commit's time, so a
// first-party language bundle generated after it beats the built-in strings.
// Empty outside a git checkout or without git on PATH (a source build: every
// dated bundle is newer) — isIgnoreExitValue covers the first, runCatching the
// second (a missing executable throws instead of exiting non-zero).
val buildDate = runCatching {
    providers.exec {
        commandLine("git", "show", "-s", "--format=%cI", "HEAD")
        isIgnoreExitValue = true
    }.standardOutput.asText.get().trim()
}.getOrDefault("")

// Regenerates libs/unitill-mobile.aar from the Go source (../mobile) on every
// build, via `gomobile bind` — the .aar itself is NOT committed to git (it
// was a ~90MB build artifact when this task built all 4 gomobile-default
// ABIs; expect meaningfully smaller now that -target below is restricted
// to just arm64/arm — not yet re-measured on a real build, no Android
// SDK/NDK available to build+verify from the session that made that
// change, 2026-07-28); see .gitignore. This generated .aar is the actual
// source of truth. Needs the Android SDK/NDK (ANDROID_HOME) and `gomobile`/`gobind` on
// PATH — see ut-docs/adr/0023-android-ios-till-strategy.md for setup.
// -androidapi MUST match defaultConfig.minSdk above.
//
// Deliberately NEVER considered up-to-date (outputs.upToDateWhen { false }):
// internal/app.Run (what ./mobile actually wraps) transitively imports a
// large fan-out of other internal/* packages (config, db, pages, plugins,
// server, ...) that live outside both directories gomobile itself touches.
// Tracking real Gradle `inputs` would mean tracking Go's whole transitive
// import graph, which Gradle's file-based staleness checking can't express
// — an incomplete `inputs.dir` set here would silently package a STALE
// .aar (independent review, 2026-07-25, caught this exact gap in the first
// draft). gomobile bind takes well under a minute; always running it is a
// correctness-over-speed tradeoff worth making for a build task whose
// whole job is being "the source of truth."
val generateAar =
    tasks.register<Exec>("generateAar") {
        workingDir = file("../..")
        doFirst {
            // A build that fails partway through (the preflight check right
            // below, or gomobile bind itself failing) must never leave a
            // stale .aar sitting in libs/ for a later task to package as if
            // it were fresh (ut-docs#1240) — delete it FIRST, before any
            // check that could throw, so a failure and a stale-but-present
            // artifact can never be confused with success. (Deleting after
            // the preflight check would skip this on exactly the failure
            // mode the issue is named after — the check itself throwing.)
            file("libs/unitill-mobile.aar").delete()
            // gomobile bind shells out to `gobind` as its own separate PATH
            // lookup, not a `go tool` invocation — after a Go toolchain
            // upgrade, `gobind` can still resolve via `go tool gobind` while
            // being completely invisible to gomobile, which never looks
            // there. Fail here with the actual fix instead of letting Exec
            // fail with Gradle's generic "A problem occurred starting
            // process 'command gomobile'" (ut-docs#1240).
            val pathDirs = (System.getenv("PATH") ?: "").split(":")
            for (bin in listOf("gomobile", "gobind")) {
                val onPath = pathDirs.any { dir -> file("$dir/$bin").let { it.isFile && it.canExecute() } }
                if (!onPath) {
                    throw GradleException(
                        "generateAar: `$bin` not found on PATH. Install both with:\n" +
                            "  go install golang.org/x/mobile/cmd/gomobile golang.org/x/mobile/cmd/gobind\n" +
                            "See adr/0023-android-ios-till-strategy.md (ut-docs) for setup."
                    )
                }
            }
        }
        commandLine(
            "gomobile", "bind",
            // Bare "-target=android" builds shared libraries for ALL
            // instruction sets gomobile supports (arm, arm64, 386, amd64) —
            // confirmed via `gomobile bind -h`, not assumed — even though
            // any single phone only ever uses one. 386/amd64 are
            // effectively emulator-only; no real phone ships with them.
            // Restricting to the two real-phone ABIs (arm64-v8a for
            // anything reasonably recent, armeabi-v7a for older 32-bit
            // devices still within minSdk 24's "Android 7.0+" range) is
            // the single biggest lever on the ~90MB unstripped .aar this
            // task produces (flagged after the app was reported as a
            // 180MB install on a real device, 2026-07-28).
            "-target=android/arm64,android/arm",
            "-androidapi", "24",
            // ut-docs#1260: without this, internal/buildinfo.Version keeps its
            // hardcoded "dev" default in every Android build — including
            // signed release APKs, which have shipped that way on every
            // release to date. Same -X path desktop/goreleaser already stamps
            // (.goreleaser.yaml, internal/buildinfo/buildinfo.go) via the same
            // versionName property release.yml's android-app job passes as
            // -PversionName="$VERSION".
            //
            // ut-docs#1538: "-s -w" strips the Go symbol table and DWARF
            // debug data. Per the issue's own local `gomobile bind` build
            // against NDK 28.2 (not re-verified from this environment — no
            // Android SDK/NDK available here either, same gap as the
            // -target restriction's own comment above): 63,946,288 ->
            // 49,535,368 bytes, ~22.5% (14.4 MB) off libgojni.so — the
            // single biggest remaining lever after that -target
            // architecture restriction. Panic tracebacks are NOT affected: Go's
            // runtime unwinder reads pclntab (the function/line lookup
            // table used by runtime.Callers/debug.Stack), which is separate
            // from and untouched by -s (drops the symbol table) and -w
            // (drops DWARF) — verified independently with a standalone
            // recovered-panic and an uncaught-panic repro built with these
            // exact flags, both producing full function-name+file:line
            // stacks. The bug-report feature (which captures Go panics) is
            // unaffected.
            // ADR-0229 Decision 6 (ut-docs#7327 review I5): the `release` tag makes
            // tse.ReleaseBuild true and the TSE simulator/driver packages fail to
            // compile. Every AAR this build produces is a shippable build.
            "-tags", "release",
            "-ldflags", "-X github.com/universaltill/universal-till/internal/buildinfo.Channel=sideload -X github.com/universaltill/universal-till/internal/buildinfo.ChannelStamp=ut-channel:sideload -X github.com/universaltill/universal-till/internal/buildinfo.Version=$goVersionForLdflags -X github.com/universaltill/universal-till/internal/buildinfo.BuildDate=$buildDate$marketplaceKeyLdflag -s -w",
            "-o", "android/app/libs/unitill-mobile.aar",
            "./mobile",
        )
        outputs.file(file("libs/unitill-mobile.aar"))
        outputs.upToDateWhen { false }
    }

tasks.named("preBuild") {
    dependsOn(generateAar)
}

// Robolectric would fetch its Android jar in the middle of the tests, where
// gradle-net-retry.sh cannot ask again. Here it is a download of its own, and
// the tests read it from a folder, offline. resolveBuildDependencies must NOT
// take it (release.yml and play-publish.yml run that, and no unit test): its
// name must not end in RuntimeClasspath.
val robolectricAndroidJar: Configuration by configurations.creating {
    isCanBeConsumed = false
    isTransitive = false
}
val robolectricJars by tasks.registering(Sync::class) {
    from(robolectricAndroidJar)
    into(layout.buildDirectory.dir("robolectric"))
}
tasks.withType<Test>().configureEach {
    dependsOn(robolectricJars)
    systemProperty("robolectric.offline", "true")
    systemProperty("robolectric.dependency.dir", layout.buildDirectory.dir("robolectric").get().asFile.path)
}

// Downloads the libraries of every variant and the compiler, and builds
// nothing. CI runs it in a step of its own (scripts/ci/gradle-net-retry.sh),
// so a repository that answers 429 or 5xx is asked again before the build, not
// in the middle of it. Not part of any other task. The Android plugin fetches
// one tool of its own (aapt2) only when it runs, so CI wraps the build too.
tasks.register("resolveBuildDependencies") {
    val wanted = Regex("(Compile|Runtime)Classpath$|^kotlin.*Classpath|^_internal.*aapt2", RegexOption.IGNORE_CASE)
    val artifacts = configurations.matching { it.isCanBeResolved && wanted.containsMatchIn(it.name) }
        .map { c ->
            // Downloaded libraries only: the app's own variants (a test's
            // classpath names them) have no single file to choose here.
            c.name to c.incoming.artifactView {
                lenient(true)
                componentFilter { it is ModuleComponentIdentifier }
            }.artifacts
        }
    doLast {
        // Every failure is reported, with its cause (Gradle prints "Received
        // status code 429 ..." there), after all others were tried.
        val failures = artifacts.flatMap { (_, a) -> a.failures }
        val files = artifacts.flatMap { (_, a) -> a.artifactFiles.files }.toSet()
        if (failures.isNotEmpty()) {
            failures.forEach { f -> generateSequence(f) { it.cause }.forEach { logger.error("> ${it.message}") } }
            throw GradleException("${failures.size} dependencies could not be resolved")
        }
        check(files.isNotEmpty()) { "resolveBuildDependencies found nothing to resolve" }
        logger.lifecycle("resolved ${artifacts.size} classpaths, ${files.size} files")
    }
}

dependencies {
    implementation(files("libs/unitill-mobile.aar"))
    implementation("androidx.appcompat:appcompat:1.7.0")
    implementation("androidx.webkit:webkit:1.12.1")
    implementation("androidx.activity:activity-ktx:1.9.3")
    implementation("androidx.core:core-ktx:1.15.0")
    // ut-docs#6538 A2: the reader link (WebSocket) and the pairing calls, both with an SPKI-pin-only trust manager.
    implementation("com.squareup.okhttp3:okhttp:4.12.0")

    // ut-docs#3466 (ADR-0142, #1508 AC3): the instrumented remote-unlock
    // regression test. Device/emulator only (connectedArm64DebugAndroidTest).
    // ut-docs#1541/#4312: JVM unit tests for the pure update decisions
    // (UpdateLogic, UpdateSourceBuildConfigTest) — `./gradlew testArm64DebugUnitTest`, no device needed.
    testImplementation("junit:junit:4.13.2")
    // #3048: the Android org.json is a stub on the JVM; the tap bridge's JSON tests need a real one.
    testImplementation("org.json:json:20240303")
    testImplementation("com.squareup.okhttp3:okhttp-tls:4.12.0")
    // CaptureShotTest: Android's own code and the merged manifest on the JVM, so "Take a Photo" is proved in CI.
    testImplementation("org.robolectric:robolectric:4.16")
    // Android 14, as CaptureShotTest asks for; the exact file Robolectric 4.16 names.
    robolectricAndroidJar("org.robolectric:android-all-instrumented:14-robolectric-10818077-i7")
    testImplementation("androidx.test:core:1.6.1")

    // #3048: Stripe Terminal, arm64 + -PtapToPay=true ONLY. Exact versions, no ranges.
    if (tapToPay) {
        add("arm64Implementation", "com.stripe:stripeterminal-taptopay:$stripeTerminalVersion")
        add("arm64Implementation", "com.stripe:stripeterminal-core:$stripeTerminalVersion")
    }

    // ut-docs#7093 / ADR-0235: Apps on Devices, `reader` flavor ONLY. Exact version, the same single constant as Tap
    // to Pay; the per-feature artifacts, never the top-level `stripeterminal` one; NO stripeterminal-taptopay here
    // (scripts/ci/guard-android-reader-source.sh enforces all three).
    if (readerBuild) {
        add("readerImplementation", "com.stripe:stripeterminal-core:$stripeTerminalVersion")
        add("readerImplementation", "com.stripe:stripeterminal-appsondevices:$stripeTerminalVersion")
    }

    androidTestImplementation("androidx.test:core:1.6.1")
    androidTestImplementation("androidx.test:runner:1.6.2")
    androidTestImplementation("androidx.test.ext:junit:1.2.1")
}
