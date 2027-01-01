pluginManagement {
    // #3048 spike result: Stripe Terminal 6.0.0 is compiled with Kotlin 2.3 and
    // pulls kotlin-stdlib 2.3.x; the app's compiler (2.0.21) cannot read that
    // metadata. The bump is applied ONLY to a -PtapToPay=true build, so every
    // shipped build keeps compiling with 2.0.21 exactly as before.
    val tapToPayBuild = providers.gradleProperty("tapToPay").orNull == "true"
    // ut-docs#7093 / ADR-0235: the on-reader app (`reader` flavor) needs the same SDK, so the same bump. It applies
    // only to an invocation that names a reader task (assembleReaderDebug, testReaderDebugUnitTest, ...) or passes
    // -PreaderApp=true (IDE sync); app/build.gradle.kts creates the flavor under the SAME condition, so a shipped
    // build (assembleArm64Release, bundlePlayRelease, even a bare assembleDebug) never sees the flavor and keeps 2.0.21.
    val readerTask = Regex("Reader(Debug|Release)")
    val readerBuild =
        providers.gradleProperty("readerApp").orNull == "true" ||
            gradle.startParameter.taskNames.any { readerTask.containsMatchIn(it) }
    resolutionStrategy {
        eachPlugin {
            if ((tapToPayBuild || readerBuild) && requested.id.id == "org.jetbrains.kotlin.android") useVersion("2.3.21")
        }
    }
    repositories {
        google()
        mavenCentral()
        gradlePluginPortal()
    }
}
dependencyResolutionManagement {
    repositoriesMode.set(RepositoriesMode.FAIL_ON_PROJECT_REPOS)
    repositories {
        google()
        mavenCentral()
        // One 151 MB file, for CaptureShotTest only: Maven Central answers 429
        // for it, so it comes from Google's mirror of Maven Central. No other
        // library is asked there.
        exclusiveContent {
            forRepository {
                maven("https://maven-central.storage-download.googleapis.com/maven2/") { name = "mavenCentralMirror" }
            }
            filter { includeModule("org.robolectric", "android-all-instrumented") }
        }
    }
}

rootProject.name = "unitill-android"
include(":app")
