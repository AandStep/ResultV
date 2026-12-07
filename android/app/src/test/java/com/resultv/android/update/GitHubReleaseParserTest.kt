package com.resultv.android.update

import com.resultv.android.ui.components.formatUpdateBytes
import com.resultv.android.ui.components.formatUpdateSpeed
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File

class GitHubReleaseParserTest {

    @Test
    fun compareSemverHandlesPrefixesAndMultiDigitParts() {
        assertEquals(-1, compareSemver("1.4.2", "1.4.3"))
        assertEquals(-1, compareSemver("1.4.9", "1.4.10"))
        assertEquals(-1, compareSemver("1.4.2", "android-v1.5.0"))
        assertEquals(0, compareSemver("v1.4.2", "1.4.2"))
        assertEquals(1, compareSemver("2.0.0", "1.9.9"))
    }

    @Test
    fun safeUrlChecksEnforceHttpsAndAllowlist() {
        assertTrue(isSafeUpdateUrl("https://api.github.com/repos/AandStep/ResultV/releases"))
        assertTrue(isSafeUpdateUrl("https://github.com/AandStep/ResultV/releases/download/android-v1.5.0/app.apk"))
        assertTrue(isSafeUpdateUrl("https://objects.githubusercontent.com/github-production-release-asset-123/app.apk"))
        assertTrue(isSafeUpdateUrl("https://release-assets.githubusercontent.com/github-production-release-asset-123/app.apk"))
        assertTrue(isSafeBrowserUrl("https://github.com/AandStep/ResultV/releases/tag/android-v1.5.0"))
        assertTrue(isSafeBrowserUrl("https://result-proxy.ru/"))

        assertFalse(isSafeUpdateUrl("http://github.com/AandStep/ResultV/releases"))
        assertFalse(isSafeUpdateUrl("https://evil.example/app.apk"))
        assertFalse(isSafeUpdateUrl("javascript:alert(1)"))
        assertFalse(isSafeBrowserUrl("https://objects.githubusercontent.com/file.apk"))
    }

    @Test
    fun parseSha256DigestNormalizesValidDigests() {
        val hex = "925446E3D21A71AC28A922F2924CD090AFB63CF14149F91C6319A7D4FB7EAC08"
        assertEquals(hex.lowercase(), parseSha256Digest("sha256:$hex"))
        assertEquals(hex.lowercase(), parseSha256Digest(hex))
        assertNull(parseSha256Digest(""))
        assertNull(parseSha256Digest("sha256:tooshort"))
        assertNull(parseSha256Digest("md5:$hex"))
    }

    @Test
    fun computeSha256MatchesKnownVector() {
        val file = File.createTempFile("resultv-sha256-", ".tmp")
        try {
            // Standard NIST FIPS 180-4 SHA-256 vector for "abc"
            file.writeText("abc")
            assertEquals(
                "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
                computeSha256(file),
            )
        } finally {
            file.delete()
        }
    }

    @Test
    fun findLatestAndroidReleaseIgnoresDesktopDraftsPrereleasesAndSelectsBestAbi() {
        val shaArm64 = "925446e3d21a71ac28a922f2924cd090afb63cf14149f91c6319a7d4fb7eac08"
        val shaArmv7 = "848c5de37536b68625f161adadfe6787f2ab3bb132c6ba6726b7340bb9ccb95f"
        val shaUniv = "458230b7c51c12bce877ecce663ea7b03df04d22efcb9998e106f1ef216e13b5"
        val json = """
            [
              {
                "tag_name": "v3.7.0",
                "draft": false,
                "prerelease": false,
                "html_url": "https://github.com/AandStep/ResultV/releases/tag/v3.7.0",
                "assets": [
                  {"name": "ResultV.exe", "size": 63000000, "browser_download_url": "https://github.com/AandStep/ResultV/releases/download/v3.7.0/ResultV.exe"}
                ]
              },
              {
                "tag_name": "android-v1.6.0",
                "draft": true,
                "prerelease": false,
                "html_url": "https://github.com/AandStep/ResultV/releases/tag/android-v1.6.0",
                "assets": []
              },
              {
                "tag_name": "android-v1.5.1-beta",
                "draft": false,
                "prerelease": true,
                "html_url": "https://github.com/AandStep/ResultV/releases/tag/android-v1.5.1-beta",
                "assets": []
              },
              {
                "tag_name": "android-v1.5.0",
                "draft": false,
                "prerelease": false,
                "html_url": "https://github.com/AandStep/ResultV/releases/tag/android-v1.5.0",
                "assets": [
                  {
                    "name": "app-full-arm64-v8a-release.apk",
                    "size": 131499864,
                    "digest": "sha256:$shaArm64",
                    "browser_download_url": "https://github.com/AandStep/ResultV/releases/download/android-v1.5.0/app-full-arm64-v8a-release.apk"
                  },
                  {
                    "name": "app-full-armeabi-v7a-release.apk",
                    "size": 123815648,
                    "digest": "sha256:$shaArmv7",
                    "browser_download_url": "https://github.com/AandStep/ResultV/releases/download/android-v1.5.0/app-full-armeabi-v7a-release.apk"
                  },
                  {
                    "name": "app-full-universal-release.apk",
                    "size": 249251711,
                    "digest": "sha256:$shaUniv",
                    "browser_download_url": "https://github.com/AandStep/ResultV/releases/download/android-v1.5.0/app-full-universal-release.apk"
                  }
                ]
              },
              {
                "tag_name": "android-v1.4.1",
                "draft": false,
                "prerelease": false,
                "html_url": "https://github.com/AandStep/ResultV/releases/tag/android-v1.4.1",
                "assets": []
              }
            ]
        """.trimIndent()

        val arm64 = findLatestAndroidRelease(json, "1.4.2", listOf("arm64-v8a", "armeabi-v7a"))
        assertNotNull(arm64)
        assertEquals("1.5.0", arm64!!.version)
        assertEquals("app-full-arm64-v8a-release.apk", arm64.apk?.name)
        assertEquals(shaArm64, arm64.apk?.sha256)

        val armv7 = findLatestAndroidRelease(json, "1.4.2", listOf("armeabi-v7a"))
        assertEquals("app-full-armeabi-v7a-release.apk", armv7?.apk?.name)
        assertEquals(shaArmv7, armv7?.apk?.sha256)

        val emulator = findLatestAndroidRelease(json, "1.4.2", listOf("x86_64"))
        assertEquals("app-full-universal-release.apk", emulator?.apk?.name)
        assertEquals(shaUniv, emulator?.apk?.sha256)

        // Already up to date -> null
        assertNull(findLatestAndroidRelease(json, "1.5.0", listOf("arm64-v8a")))
        assertNull(findLatestAndroidRelease(json, "1.6.0", listOf("arm64-v8a")))
    }

    @Test
    fun selectBestApkRejectsUntrustedHostsAndMismatchedSingleAbi() {
        val evil = ApkAsset(
            name = "app-full-arm64-v8a-release.apk",
            downloadUrl = "https://evil.example/app.apk",
            size = 1000,
            sha256 = null,
        )
        assertNull(selectBestApk(listOf(evil), listOf("arm64-v8a")))

        val armv7Only = ApkAsset(
            name = "app-full-armeabi-v7a-release.apk",
            downloadUrl = "https://github.com/AandStep/ResultV/releases/download/android-v1.5.0/app-full-armeabi-v7a-release.apk",
            size = 1000,
            sha256 = null,
        )
        assertNull(selectBestApk(listOf(armv7Only), listOf("x86_64")))
    }

    @Test
    fun updateStateVisibilityAndLockRulesMirrorDesktop() {
        val release = AppRelease("1.5.0", "android-v1.5.0", GITHUB_RELEASES_PAGE_URL, null)
        val idle = AppUpdateState("1.4.2", release, UpdatePhase.Idle)
        assertTrue(idle.visible)
        assertTrue(idle.canClose)
        assertFalse(idle.busy)

        val dismissed = idle.copy(dismissedVersion = "1.5.0")
        assertFalse(dismissed.visible)

        val downloading = idle.copy(phase = UpdatePhase.Downloading(1024, 2048, 512.0))
        assertFalse(downloading.canClose)
        assertFalse(downloading.busy)

        val verifying = idle.copy(phase = UpdatePhase.Verifying)
        assertFalse(verifying.canClose)
        assertTrue(verifying.busy)

        val failed = idle.copy(phase = UpdatePhase.Failed(UpdateFailureStage.DOWNLOAD, "timeout"))
        assertTrue(failed.canClose)
        assertFalse(failed.busy)
    }

    @Test
    fun byteAndSpeedFormattingMatchesUnits() {
        assertEquals("512.0 кб", formatUpdateBytes(512 * 1024L, "кб", "Мб"))
        assertEquals("2.5 Мб", formatUpdateBytes((2.5 * 1024 * 1024).toLong(), "кб", "Мб"))
        assertEquals("250.0 кб/с", formatUpdateSpeed(250 * 1024.0, "кб/с", "Мб/с"))
        assertEquals("4.0 Мб/с", formatUpdateSpeed(4.0 * 1024 * 1024, "кб/с", "Мб/с"))
    }

    @Test
    fun parseContentRangeValidatesPartialResponses() {
        assertEquals(
            ContentRange(1024L, 2047L, 131499864L),
            parseContentRange("bytes 1024-2047/131499864"),
        )
        assertEquals(
            ContentRange(0L, 99L, -1L),
            parseContentRange("bytes 0-99/*"),
        )
        assertNull(parseContentRange(null))
        assertNull(parseContentRange("items 0-10/20"))
        assertNull(parseContentRange("bytes 200-100/500"))
        assertNull(parseContentRange("bytes 0-500/500"))
    }
}
