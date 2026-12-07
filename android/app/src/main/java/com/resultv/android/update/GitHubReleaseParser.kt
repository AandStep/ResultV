package com.resultv.android.update

import org.json.JSONArray
import java.io.File
import java.net.URI
import java.security.MessageDigest
import java.util.Locale

internal const val GITHUB_RELEASES_API_URL =
    "https://api.github.com/repos/AandStep/ResultV/releases?per_page=20"
internal const val GITHUB_RELEASES_PAGE_URL =
    "https://github.com/AandStep/ResultV/releases"
internal const val ANDROID_TAG_PREFIX = "android-v"
internal const val UPDATE_PROXY_PORT = 18133
internal const val MAX_APK_DOWNLOAD_BYTES = 300L * 1024L * 1024L

private val ALLOWED_UPDATE_HOSTS = setOf(
    "api.github.com",
    "github.com",
    "objects.githubusercontent.com",
    "release-assets.githubusercontent.com",
    "result-proxy.ru",
    "www.result-proxy.ru",
)

private val ALLOWED_BROWSER_HOSTS = setOf(
    "github.com",
    "result-proxy.ru",
    "www.result-proxy.ru",
)

private val KNOWN_ABI_MARKERS = listOf(
    "arm64-v8a",
    "armeabi-v7a",
    "x86_64",
    "x86",
)

/**
 * Проверяет, что URL для скачивания/API использует HTTPS и принадлежит
 * доверенному списку хостов (аналог ALLOWED_DOWNLOAD_HOSTS в ПК-версии).
 */
internal fun isSafeUpdateUrl(raw: String?): Boolean = isSafeUrl(raw, ALLOWED_UPDATE_HOSTS)

/** Проверяет URL для открытия в браузере пользователя. */
internal fun isSafeBrowserUrl(raw: String?): Boolean = isSafeUrl(raw, ALLOWED_BROWSER_HOSTS)

private fun isSafeUrl(raw: String?, allowlist: Set<String>): Boolean {
    if (raw.isNullOrBlank()) return false
    val uri = runCatching { URI(raw.trim()) }.getOrNull() ?: return false
    if (!uri.scheme.equals("https", ignoreCase = true)) return false
    val host = uri.host?.lowercase(Locale.ROOT)?.trimEnd('.') ?: return false
    return host in allowlist
}

/**
 * Сравнивает семантические версии вида `1.4.2` / `v1.4.2` / `android-v1.4.2`.
 * Возвращает -1 если [a] < [b], 0 если равны, +1 если [a] > [b].
 */
internal fun compareSemver(a: String, b: String): Int {
    val pa = parseSemverParts(a)
    val pb = parseSemverParts(b)
    if (pa.isEmpty() && pb.isEmpty()) return 0
    val len = maxOf(pa.size, pb.size)
    for (i in 0 until len) {
        val va = pa.getOrElse(i) { 0 }
        val vb = pb.getOrElse(i) { 0 }
        if (va != vb) return va.compareTo(vb)
    }
    return 0
}

private fun parseSemverParts(raw: String): List<Int> {
    val cleaned = raw.trim()
        .removePrefix(ANDROID_TAG_PREFIX)
        .removePrefix("v")
        .removePrefix("V")
        .substringBefore('-')
        .substringBefore('+')
    if (cleaned.isEmpty()) return emptyList()
    val parts = cleaned.split('.')
    val nums = ArrayList<Int>(parts.size)
    for (p in parts) {
        val n = p.toIntOrNull() ?: return emptyList()
        if (n < 0) return emptyList()
        nums.add(n)
    }
    return nums
}

/** Извлекает 64-символьный hex SHA-256 из поля `digest` GitHub API (`sha256:<hex>`). */
internal fun parseSha256Digest(raw: String?): String? {
    if (raw.isNullOrBlank()) return null
    val hex = raw.trim().lowercase(Locale.ROOT).removePrefix("sha256:")
    if (hex.length != 64) return null
    if (!hex.all { it in '0'..'9' || it in 'a'..'f' }) return null
    return hex
}

/**
 * Подбирает наиболее подходящий APK из релиза под ABI текущего устройства:
 * 1) первый совпавший ABI из [supportedAbis] (`arm64-v8a`, `armeabi-v7a`, …);
 * 2) `universal`-APK;
 * 3) любой `.apk`, если он не помечен чужим ABI.
 */
internal fun selectBestApk(assets: List<ApkAsset>, supportedAbis: List<String>): ApkAsset? {
    val apks = assets.filter {
        it.name.endsWith(".apk", ignoreCase = true) && isSafeUpdateUrl(it.downloadUrl)
    }
    if (apks.isEmpty()) return null

    for (abi in supportedAbis) {
        val needle = abi.lowercase(Locale.ROOT)
        apks.firstOrNull { asset ->
            val lower = asset.name.lowercase(Locale.ROOT)
            lower.contains("-$needle-") || lower.contains("_${needle}_") || lower.contains("-$needle.")
        }?.let { return it }
    }

    apks.firstOrNull { it.name.lowercase(Locale.ROOT).contains("universal") }?.let { return it }

    val supportedSet = supportedAbis.mapTo(HashSet()) { it.lowercase(Locale.ROOT) }
    return apks.firstOrNull { asset ->
        val lower = asset.name.lowercase(Locale.ROOT)
        val mentionedAbis = KNOWN_ABI_MARKERS.filter { marker ->
            lower.contains("-$marker-") || lower.contains("_${marker}_") || lower.contains("-$marker.")
        }
        mentionedAbis.isEmpty() || mentionedAbis.any { it in supportedSet }
    }
}

/**
 * Разбирает ответ `GET /repos/AandStep/ResultV/releases` и возвращает самый
 * свежий опубликованный Android-релиз (`android-v*`) новее [currentVersion].
 * Черновики, пререлизы и ПК-релизы (`v3.*`) игнорируются.
 */
internal fun findLatestAndroidRelease(
    releasesJson: String,
    currentVersion: String,
    supportedAbis: List<String>,
): AppRelease? {
    val array = runCatching { JSONArray(releasesJson) }.getOrNull() ?: return null
    var best: AppRelease? = null
    for (i in 0 until array.length()) {
        val obj = array.optJSONObject(i) ?: continue
        if (obj.optBoolean("draft", false) || obj.optBoolean("prerelease", false)) continue

        val tag = obj.optString("tag_name", "").trim()
        if (!tag.startsWith(ANDROID_TAG_PREFIX)) continue
        val version = tag.removePrefix(ANDROID_TAG_PREFIX).trim()
        if (parseSemverParts(version).isEmpty()) continue
        if (compareSemver(currentVersion, version) >= 0) continue

        val rawHtmlUrl = obj.optString("html_url", "").trim()
        val htmlUrl = if (isSafeBrowserUrl(rawHtmlUrl)) rawHtmlUrl else GITHUB_RELEASES_PAGE_URL

        val assetsJson = obj.optJSONArray("assets")
        val assets = ArrayList<ApkAsset>()
        if (assetsJson != null) {
            for (j in 0 until assetsJson.length()) {
                val a = assetsJson.optJSONObject(j) ?: continue
                val name = a.optString("name", "").trim()
                val url = a.optString("browser_download_url", "").trim()
                val size = a.optLong("size", -1L)
                val digest = parseSha256Digest(a.optString("digest", ""))
                if (name.isNotEmpty() && url.isNotEmpty()) {
                    assets.add(ApkAsset(name = name, downloadUrl = url, size = size, sha256 = digest))
                }
            }
        }
        val candidate = AppRelease(
            version = version,
            tagName = tag,
            htmlUrl = htmlUrl,
            apk = selectBestApk(assets, supportedAbis),
        )
        if (best == null || compareSemver(best.version, candidate.version) < 0) {
            best = candidate
        }
    }
    return best
}

/** Вычисляет SHA-256 файла в нижнем регистре hex. */
internal fun computeSha256(file: File): String {
    val md = MessageDigest.getInstance("SHA-256")
    val buf = ByteArray(32 * 1024)
    file.inputStream().use { input ->
        while (true) {
            val read = input.read(buf)
            if (read <= 0) break
            md.update(buf, 0, read)
        }
    }
    val digest = md.digest()
    val sb = StringBuilder(digest.size * 2)
    for (b in digest) {
        sb.append(Character.forDigit((b.toInt() ushr 4) and 0xF, 16))
        sb.append(Character.forDigit(b.toInt() and 0xF, 16))
    }
    return sb.toString()
}

internal data class ContentRange(
    val start: Long,
    val end: Long,
    val total: Long,
)

/** Разбирает заголовок `Content-Range: bytes <start>-<end>/<total|*>`. */
internal fun parseContentRange(header: String?): ContentRange? {
    if (header.isNullOrBlank()) return null
    val trimmed = header.trim()
    if (!trimmed.startsWith("bytes ", ignoreCase = true)) return null
    val spec = trimmed.substring(6).trim()
    val slash = spec.indexOf('/')
    if (slash <= 0) return null
    val rangePart = spec.substring(0, slash)
    val totalPart = spec.substring(slash + 1)
    val dash = rangePart.indexOf('-')
    if (dash <= 0) return null
    val start = rangePart.substring(0, dash).toLongOrNull() ?: return null
    val end = rangePart.substring(dash + 1).toLongOrNull() ?: return null
    val total = if (totalPart == "*") -1L else (totalPart.toLongOrNull() ?: return null)
    if (start < 0L || end < start) return null
    if (total >= 0L && end >= total) return null
    return ContentRange(start = start, end = end, total = total)
}
