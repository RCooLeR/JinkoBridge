import com.android.apksig.ApkVerifier
import com.android.build.api.artifact.SingleArtifact
import java.io.File
import java.io.OutputStream
import java.security.KeyStore
import java.security.MessageDigest
import java.security.PrivateKey
import java.security.cert.Certificate
import java.util.HexFormat
import java.util.Locale
import java.util.Properties
import java.util.jar.JarFile

plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.plugin.compose")
}

// Keep website APK and Google Play upload identities separate and pinned by certificate SHA-256.
// A release build never falls back to a machine-local debug key or a repo-local keystore.properties.
enum class ReleaseChannel(val tasks: Set<String>, val keystore: String, val certificate: String) {
    WEBSITE(
        setOf("assembleRelease", "installRelease", "assemble", "build", "verifyReleaseApkSignature"),
        "android-website/jinkoequalizer-release.jks",
        "d8e8ccca1237c893c536573a21780aa628e5cc8f6fe40f747ec86b750bf963e5",
    ),
    PLAY(
        setOf("bundleRelease", "bundle", "verifyReleaseBundleSignature"),
        "android-play/jinkoequalizer-upload.jks",
        "db7998b7dba2e9ff01fe135f9b42863513822456266382bd9476dd9cc4374c3f",
    );

    fun requireCertificate(actual: Certificate, source: String) {
        val digest = HexFormat.of().formatHex(MessageDigest.getInstance("SHA-256").digest(actual.encoded))
        check(digest == certificate) { "$source: wrong certificate for the $name release, SHA-256 $digest." }
    }
}

data class ReleaseKey(
    val store: File,
    val storeType: String,
    val storePassword: String,
    val alias: String,
    val keyPassword: String,
)

object ReleaseSigning {
    fun loadReleaseKey(store: File, channel: ReleaseChannel): ReleaseKey {
        check(store.isFile) {
            "Missing ${channel.name.lowercase(Locale.ROOT)} keystore at $store. Configure -Pjinkoequalizer.keysDir."
        }
        val credentials = store.resolveSibling("keystore.properties")
        check(credentials.isFile) { "Missing ${channel.name.lowercase(Locale.ROOT)} signing credentials at $credentials." }
        val properties = Properties().apply { credentials.inputStream().use { load(it) } }
        val storePassword = properties.getProperty("storePassword")
        val alias = properties.getProperty("keyAlias")
        val keyPassword = properties.getProperty("keyPassword")
        check(!storePassword.isNullOrEmpty() && !alias.isNullOrEmpty() && !keyPassword.isNullOrEmpty()) {
            "Incomplete release signing credentials. Check the Jinko Equalizer signing directory."
        }
        val keyStore = try {
            KeyStore.getInstance(store, storePassword.toCharArray())
        } catch (_: Exception) {
            error("Cannot open ${channel.name.lowercase(Locale.ROOT)} keystore. Check the external signing credentials.")
        }
        val certificate = checkNotNull(keyStore.getCertificate(alias)) { "Missing release signing certificate." }
        channel.requireCertificate(certificate, store.path)
        val key = try {
            keyStore.getKey(alias, keyPassword.toCharArray())
        } catch (_: Exception) {
            error("Cannot access release signing key. Check the external signing credentials.")
        }
        check(key is PrivateKey) { "Missing private signing key." }
        return ReleaseKey(store, keyStore.type, storePassword, alias, keyPassword)
    }

    fun verifyApk(apk: File) {
        val result = ApkVerifier.Builder(apk).build().verify()
        check(result.isVerified) { "${apk.name}: invalid APK signature." }
        ReleaseChannel.WEBSITE.requireCertificate(result.signerCertificates.single(), apk.name)
    }

    fun verifyBundle(bundle: File) = JarFile(bundle, true).use { jar ->
        check(jar.getJarEntry("base/manifest/AndroidManifest.xml") != null) {
            "${bundle.name}: missing base manifest."
        }
        var signedPayloadEntries = 0
        for (entry in jar.entries().asSequence().filterNot { it.isDirectory }) {
            val upper = entry.name.uppercase(Locale.ROOT)
            if (upper == "META-INF/MANIFEST.MF" ||
                (upper.startsWith("META-INF/") && '/' !in upper.removePrefix("META-INF/") &&
                    (upper.endsWith(".SF") || upper.endsWith(".RSA") || upper.endsWith(".DSA") ||
                        upper.endsWith(".EC") || upper.startsWith("META-INF/SIG-")))
            ) continue
            jar.getInputStream(entry).use { it.transferTo(OutputStream.nullOutputStream()) }
            val signer = entry.codeSigners?.singleOrNull()
                ?: error("${bundle.name}: ${entry.name} is missing a single signature.")
            ReleaseChannel.PLAY.requireCertificate(signer.signerCertPath.certificates.first(), bundle.name)
            signedPayloadEntries++
        }
        check(signedPayloadEntries > 0) { "${bundle.name}: empty bundle." }
    }
}

val releaseChannel: ReleaseChannel? = run {
    val requested = gradle.startParameter.taskNames.map { it.substringAfterLast(':') }
    val channels = ReleaseChannel.entries.filter { channel -> requested.any { it in channel.tasks } }
    check(channels.size <= 1) { "Run assembleRelease (website) and bundleRelease (Google Play) separately." }
    channels.singleOrNull()
}

val signingKeysDir: File = providers.gradleProperty("jinkoequalizer.keysDir").orNull?.let { rootProject.file(it) } ?: run {
    val parents = generateSequence(rootDir) { it.parentFile }
    val development = parents.firstOrNull { it.name.equals("projects", ignoreCase = true) }?.parentFile
        ?: File(System.getProperty("user.home"), "Development")
    development.resolve("keys/rcooler/jinkoequalizer")
}

abstract class CheckReleaseSigningTask : DefaultTask() {
    @get:Input
    abstract val selectedChannel: Property<String>

    @get:Input
    abstract val requiredChannel: Property<ReleaseChannel>

    @get:Internal
    abstract val store: RegularFileProperty

    @TaskAction
    fun checkKey() {
        val required = requiredChannel.get()
        check(selectedChannel.get() == required.name) {
            "Use the exact assembleRelease (website) or bundleRelease (Google Play) command separately."
        }
        ReleaseSigning.loadReleaseKey(store.get().asFile, required)
    }
}

abstract class VerifyReleaseSignatureTask : DefaultTask() {
    @get:Input
    abstract val channel: Property<ReleaseChannel>

    @get:InputFiles
    @get:PathSensitive(PathSensitivity.NAME_ONLY)
    abstract val packages: ConfigurableFileCollection

    @TaskAction
    fun verify() {
        check(!packages.isEmpty) { "No ${channel.get()} release to verify." }
        packages.forEach {
            if (channel.get() == ReleaseChannel.WEBSITE) ReleaseSigning.verifyApk(it)
            else ReleaseSigning.verifyBundle(it)
        }
    }
}

val defaultBridgeUrl = Properties().apply {
    rootProject.file("local.properties").takeIf { it.exists() }?.inputStream()?.use { load(it) }
}.getProperty("equalizer.defaultBridgeUrl", "")
require(defaultBridgeUrl.matches(Regex("[A-Za-z0-9:/._~-]*"))) { "Invalid default bridge URL" }

android {
    namespace = "com.rcooler.jinkoequalizer"
    compileSdk { version = release(37) { minorApiLevel = 2 } }
    defaultConfig {
        applicationId = "com.rcooler.jinkoequalizer"
        minSdk = 26
        targetSdk = 36
        versionCode = 1
        versionName = "0.1.0"
        buildConfigField("String", "DEFAULT_BRIDGE_URL", "\"$defaultBridgeUrl\"")
    }

    signingConfigs {
        releaseChannel?.let { channel ->
            check(!gradle.startParameter.isConfigurationCacheRequested) {
                "Release signing requires --no-configuration-cache."
            }
            val key = ReleaseSigning.loadReleaseKey(signingKeysDir.resolve(channel.keystore), channel)
            create("release") {
                storeFile = key.store
                storeType = key.storeType
                storePassword = key.storePassword
                keyAlias = key.alias
                keyPassword = key.keyPassword
            }
        }
    }

    buildTypes {
        release {
            isMinifyEnabled = true
            isShrinkResources = true
            proguardFiles(getDefaultProguardFile("proguard-android-optimize.txt"))
            signingConfig = signingConfigs.findByName("release")
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    buildFeatures { compose = true; buildConfig = true }
}

dependencies {
    implementation(platform("androidx.compose:compose-bom:2026.11.01"))
    implementation("androidx.compose.ui:ui")
    implementation("androidx.compose.material3:material3")
    implementation("androidx.activity:activity-compose:1.13.0")
    implementation("androidx.lifecycle:lifecycle-runtime-compose:2.11.1")
    implementation("androidx.lifecycle:lifecycle-viewmodel-compose:2.11.1")
    testImplementation("junit:junit:4.13.2")
    testImplementation("org.json:json:20260814")
}

fun registerSigningGuard(channel: ReleaseChannel) = tasks.register<CheckReleaseSigningTask>(
    "check${channel.name.lowercase(Locale.ROOT).replaceFirstChar { it.uppercaseChar() }}ReleaseSigningKey",
) {
    group = "verification"
    selectedChannel.set(releaseChannel?.name.orEmpty())
    requiredChannel.set(channel)
    store.set(signingKeysDir.resolve(channel.keystore))
}

val websiteSigningCheck = registerSigningGuard(ReleaseChannel.WEBSITE)
val playSigningCheck = registerSigningGuard(ReleaseChannel.PLAY)

tasks.matching { it.name in setOf("assembleRelease", "packageRelease", "installRelease", "verifyReleaseApkSignature") }
    .configureEach { dependsOn(websiteSigningCheck) }
tasks.matching { it.name in setOf("bundleRelease", "packageReleaseBundle", "signReleaseBundle", "verifyReleaseBundleSignature") }
    .configureEach { dependsOn(playSigningCheck) }
tasks.matching { it.name == "validateSigningRelease" }.configureEach {
    dependsOn(if (releaseChannel == ReleaseChannel.PLAY) playSigningCheck else websiteSigningCheck)
}

androidComponents.onVariants(androidComponents.selector().withBuildType("release")) { variant ->
    val verifyApk = tasks.register<VerifyReleaseSignatureTask>("verifyReleaseApkSignature") {
        group = "verification"
        channel.set(ReleaseChannel.WEBSITE)
        packages.from(variant.artifacts.get(SingleArtifact.APK).map { it.asFileTree.matching { include("*.apk") } })
    }
    val verifyBundle = tasks.register<VerifyReleaseSignatureTask>("verifyReleaseBundleSignature") {
        group = "verification"
        channel.set(ReleaseChannel.PLAY)
        packages.from(variant.artifacts.get(SingleArtifact.BUNDLE))
    }
    tasks.matching { it.name in setOf("assembleRelease", "installRelease", "assemble", "build") }
        .configureEach { dependsOn(verifyApk) }
    tasks.matching { it.name in setOf("bundleRelease", "bundle") }
        .configureEach { dependsOn(verifyBundle) }
}

if (!gradle.startParameter.isConfigurationCacheRequested) {
    val selected = releaseChannel
    gradle.taskGraph.whenReady {
        val names = allTasks.filter { it.project.path == ":app" }.map { it.name }
        check(
            names.none { it in setOf("packageRelease", "assembleRelease", "installRelease", "verifyReleaseApkSignature") } ||
                selected == ReleaseChannel.WEBSITE,
        ) { "Use exact assembleRelease commands in a separate invocation for website APKs." }
        check(
            names.none { it in setOf("packageReleaseBundle", "signReleaseBundle", "bundleRelease", "verifyReleaseBundleSignature") } ||
                selected == ReleaseChannel.PLAY,
        ) { "Use exact bundleRelease commands in a separate invocation for Google Play AABs." }
    }
}
