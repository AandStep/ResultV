package com.resultv.android.vpn

import android.graphics.Bitmap
import android.graphics.Color
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.asImageBitmap
import com.google.zxing.BarcodeFormat
import com.google.zxing.EncodeHintType
import com.google.zxing.qrcode.QRCodeWriter
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import org.json.JSONArray
import org.json.JSONObject
import java.io.BufferedInputStream
import java.io.ByteArrayOutputStream
import java.net.Inet4Address
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.NetworkInterface
import java.net.ServerSocket
import java.net.Socket
import java.net.URI
import java.net.URLDecoder
import java.security.SecureRandom
import java.util.Locale

private const val PAIR_PATH_PREFIX = "/tv-pair/"
private const val MAX_BODY_BYTES = 256 * 1024

data class TvPairTarget(
    val host: String,
    val port: Int,
    val token: String,
) {
    val url: String get() = "http://$host:$port$PAIR_PATH_PREFIX$token"
}

data class TvTransferPayload(
    val subscriptionUrls: List<String> = emptyList(),
    val rawUris: List<String> = emptyList(),
) {
    val isEmpty: Boolean get() = subscriptionUrls.isEmpty() && rawUris.isEmpty()

    fun toJson(): String = JSONObject().apply {
        put("subscriptions", JSONArray(subscriptionUrls))
        put("uris", JSONArray(rawUris))
    }.toString()

    companion object {
        fun fromJson(json: String): TvTransferPayload? = runCatching {
            val obj = JSONObject(json)
            val subs = obj.optJSONArray("subscriptions").toStringList()
            val uris = obj.optJSONArray("uris").toStringList()
            TvTransferPayload(subs, uris)
        }.getOrNull()

        private fun JSONArray?.toStringList(): List<String> {
            if (this == null) return emptyList()
            return buildList {
                for (i in 0 until length()) {
                    val v = optString(i).trim()
                    if (v.isNotEmpty()) add(v)
                }
            }
        }
    }
}

/**
 * Parses a TV pairing URL (`http://<lan-ip>:<port>/tv-pair/<token>`).
 * Strictly restricts hosts to private/local LAN IPv4 addresses so a scanned QR
 * can never exfiltrate subscriptions to a public internet server.
 */
fun parseTvPairUrl(raw: String): TvPairTarget? {
    val trimmed = raw.trim()
    if (!trimmed.startsWith("http://", ignoreCase = true)) return null
    val uri = runCatching { URI(trimmed) }.getOrNull() ?: return null
    val host = uri.host?.trim().orEmpty()
    val port = uri.port
    val path = uri.path.orEmpty()
    if (host.isEmpty() || port !in 1..65535) return null
    if (!path.startsWith(PAIR_PATH_PREFIX)) return null
    val token = path.removePrefix(PAIR_PATH_PREFIX).trim()
    if (token.length < 16 || !token.all { it.isLetterOrDigit() }) return null
    if (!isPrivateLanIpv4(host)) return null
    return TvPairTarget(host = host, port = port, token = token)
}

internal fun isPrivateLanIpv4(host: String): Boolean {
    val parts = host.split('.')
    if (parts.size != 4) return false
    val octets = parts.map { it.toIntOrNull() ?: return false }
    if (octets.any { it !in 0..255 }) return false
    val (a, b, _, _) = octets
    return when {
        a == 10 -> true
        a == 192 && b == 168 -> true
        a == 172 && b in 16..31 -> true
        a == 100 && b in 64..127 -> true
        else -> false
    }
}

/**
 * Finds the best local LAN IPv4 address for this device (preferring Wi-Fi /
 * Ethernet interfaces over VPN TUN or cellular interfaces).
 */
fun findLocalLanIpv4(): String? {
    val candidates = mutableListOf<Pair<Int, String>>()
    val interfaces = runCatching { NetworkInterface.getNetworkInterfaces() }.getOrNull() ?: return null
    for (ni in interfaces) {
        if (!ni.isUp || ni.isLoopback || ni.isVirtual) continue
        val name = ni.name.orEmpty().lowercase()
        if (name.startsWith("tun") || name.startsWith("ppp") || name.startsWith("rmnet") || name.startsWith("dummy")) {
            continue
        }
        val priority = when {
            name.startsWith("wlan") || name.startsWith("eth") || name.startsWith("en") -> 0
            else -> 1
        }
        for (addr in ni.inetAddresses) {
            if (addr is Inet4Address && !addr.isLoopbackAddress) {
                val ip = addr.hostAddress ?: continue
                if (isPrivateLanIpv4(ip)) {
                    val subnetBonus = if (ip.startsWith("192.168.")) 0 else 1
                    candidates += (priority * 10 + subnetBonus) to ip
                }
            }
        }
    }
    return candidates.minByOrNull { it.first }?.second
}

fun generateQrBitmap(content: String, sizePx: Int = 512): ImageBitmap {
    val hints = mapOf(
        EncodeHintType.MARGIN to 1,
        EncodeHintType.CHARACTER_SET to "UTF-8",
    )
    val matrix = QRCodeWriter().encode(content, BarcodeFormat.QR_CODE, sizePx, sizePx, hints)
    val pixels = IntArray(sizePx * sizePx)
    for (y in 0 until sizePx) {
        val offset = y * sizePx
        for (x in 0 until sizePx) {
            pixels[offset + x] = if (matrix[x, y]) Color.BLACK else Color.WHITE
        }
    }
    val bmp = Bitmap.createBitmap(sizePx, sizePx, Bitmap.Config.ARGB_8888)
    bmp.setPixels(pixels, 0, sizePx, 0, 0, sizePx, sizePx)
    return bmp.asImageBitmap()
}

/**
 * Sends a [TvTransferPayload] directly to the TV's local LAN HTTP listener
 * using a raw TCP socket (bypasses Android cleartext policy and system proxies).
 */
suspend fun sendPayloadToTv(target: TvPairTarget, payload: TvTransferPayload): Result<Unit> =
    withContext(Dispatchers.IO) {
        runCatching {
            val bodyBytes = payload.toJson().toByteArray(Charsets.UTF_8)
            Socket().use { socket ->
                socket.connect(InetSocketAddress(InetAddress.getByName(target.host), target.port), 5_000)
                socket.soTimeout = 5_000
                val out = socket.getOutputStream()
                val req = buildString {
                    append("POST ").append(PAIR_PATH_PREFIX).append(target.token).append(" HTTP/1.1\r\n")
                    append("Host: ").append(target.host).append(':').append(target.port).append("\r\n")
                    append("Content-Type: application/json; charset=utf-8\r\n")
                    append("Content-Length: ").append(bodyBytes.size).append("\r\n")
                    append("Connection: close\r\n\r\n")
                }
                out.write(req.toByteArray(Charsets.US_ASCII))
                out.write(bodyBytes)
                out.flush()

                val statusLine = socket.getInputStream().bufferedReader(Charsets.UTF_8).readLine().orEmpty()
                if (!statusLine.contains(" 200 ")) {
                    error("TV returned: ${statusLine.ifBlank { "no response" }}")
                }
            }
        }
    }

/**
 * Lightweight local LAN HTTP server started on the TV while the pairing QR
 * dialog is visible. Accepts either a JSON POST from the ResultV Android app
 * or a plain form POST from any phone browser.
 */
class TvQrTransferServer(
    private val isRussian: Boolean = Locale.getDefault().language.equals("ru", ignoreCase = true),
    private val onReceived: (TvTransferPayload) -> Unit,
) : AutoCloseable {

    private val token: String = ByteArray(16).also { SecureRandom().nextBytes(it) }
        .joinToString("") { "%02x".format(it) }
    private var serverSocket: ServerSocket? = null
    @Volatile private var running = false

    fun start(): TvPairTarget? {
        val ip = findLocalLanIpv4() ?: return null
        val ss = runCatching { ServerSocket(0) }.getOrNull() ?: return null
        serverSocket = ss
        running = true
        val target = TvPairTarget(host = ip, port = ss.localPort, token = token)

        Thread({
            while (running) {
                val client = runCatching { ss.accept() }.getOrNull() ?: break
                handleClient(client)
            }
        }, "ResultV-TvQrServer").apply { isDaemon = true }.start()

        return target
    }

    override fun close() {
        running = false
        runCatching { serverSocket?.close() }
        serverSocket = null
    }

    private fun handleClient(socket: Socket) {
        socket.use { s ->
            runCatching {
                s.soTimeout = 5_000
                val input = BufferedInputStream(s.getInputStream())
                val headerBytes = readUntilHeadersEnd(input) ?: return
                val headerText = headerBytes.toString(Charsets.ISO_8859_1)
                val lines = headerText.split("\r\n")
                val requestLine = lines.firstOrNull().orEmpty().split(' ')
                if (requestLine.size < 2) return
                val method = requestLine[0].uppercase()
                val path = requestLine[1].substringBefore('?')

                val expectedPath = "$PAIR_PATH_PREFIX$token"
                if (path != expectedPath) {
                    writeHttp(s, 403, "text/plain; charset=utf-8", "Forbidden")
                    return
                }

                if (method == "GET") {
                    writeHttp(s, 200, "text/html; charset=utf-8", buildFallbackHtml(expectedPath))
                    return
                }

                if (method == "POST") {
                    val contentLength = lines.drop(1)
                        .firstOrNull { it.startsWith("Content-Length:", ignoreCase = true) }
                        ?.substringAfter(':')
                        ?.trim()
                        ?.toIntOrNull()
                        ?.coerceIn(0, MAX_BODY_BYTES)
                        ?: 0
                    val body = if (contentLength > 0) readExact(input, contentLength) else ByteArray(0)
                    val bodyText = body.toString(Charsets.UTF_8).trim()
                    val contentType = lines.drop(1)
                        .firstOrNull { it.startsWith("Content-Type:", ignoreCase = true) }
                        ?.substringAfter(':')
                        ?.lowercase()
                        .orEmpty()

                    val payload = parseIncomingBody(bodyText, contentType)
                    if (payload == null || payload.isEmpty) {
                        writeHttp(s, 400, "application/json; charset=utf-8", """{"ok":false,"error":"empty"}""")
                        return
                    }
                    if (contentType.contains("application/x-www-form-urlencoded")) {
                        writeHttp(s, 200, "text/html; charset=utf-8", buildDoneHtml())
                    } else {
                        writeHttp(s, 200, "application/json; charset=utf-8", """{"ok":true}""")
                    }
                    onReceived(payload)
                    return
                }

                writeHttp(s, 405, "text/plain; charset=utf-8", "Method Not Allowed")
            }
        }
    }

    private fun parseIncomingBody(body: String, contentType: String): TvTransferPayload? {
        if (body.isBlank()) return null
        TvTransferPayload.fromJson(body)?.takeIf { !it.isEmpty }?.let { return it }
        val text = if (contentType.contains("application/x-www-form-urlencoded")) {
            body.split('&')
                .firstOrNull { it.startsWith("text=") }
                ?.removePrefix("text=")
                ?.let { runCatching { URLDecoder.decode(it, "UTF-8") }.getOrDefault(it) }
                ?.trim()
                .orEmpty()
        } else {
            body
        }
        if (text.isBlank()) return null
        return if (text.startsWith("http://", ignoreCase = true) || text.startsWith("https://", ignoreCase = true)) {
            TvTransferPayload(subscriptionUrls = listOf(text))
        } else {
            TvTransferPayload(rawUris = listOf(text))
        }
    }

    private fun readUntilHeadersEnd(input: BufferedInputStream): ByteArray? {
        val buf = ByteArrayOutputStream()
        var state = 0
        while (buf.size() < 16 * 1024) {
            val b = input.read()
            if (b < 0) return null
            buf.write(b)
            state = when (state) {
                0 -> if (b == '\r'.code) 1 else 0
                1 -> if (b == '\n'.code) 2 else 0
                2 -> if (b == '\r'.code) 3 else 0
                3 -> if (b == '\n'.code) return buf.toByteArray() else 0
                else -> 0
            }
        }
        return null
    }

    private fun readExact(input: BufferedInputStream, count: Int): ByteArray {
        val out = ByteArray(count)
        var offset = 0
        while (offset < count) {
            val n = input.read(out, offset, count - offset)
            if (n <= 0) break
            offset += n
        }
        return if (offset == count) out else out.copyOf(offset)
    }

    private fun writeHttp(socket: Socket, status: Int, contentType: String, body: String) {
        val bytes = body.toByteArray(Charsets.UTF_8)
        val statusText = when (status) {
            200 -> "OK"
            400 -> "Bad Request"
            403 -> "Forbidden"
            405 -> "Method Not Allowed"
            else -> "Error"
        }
        val resp = buildString {
            append("HTTP/1.1 ").append(status).append(' ').append(statusText).append("\r\n")
            append("Content-Type: ").append(contentType).append("\r\n")
            append("Content-Length: ").append(bytes.size).append("\r\n")
            append("Connection: close\r\n\r\n")
        }
        val out = socket.getOutputStream()
        out.write(resp.toByteArray(Charsets.US_ASCII))
        out.write(bytes)
        out.flush()
    }

    private fun buildFallbackHtml(actionPath: String): String {
        val subtitle = if (isRussian) {
            "Вставьте ссылку подписки или сервера и нажмите «Отправить»."
        } else {
            "Paste a subscription or server link and tap Send."
        }
        val placeholder = if (isRussian) "https://... или vless://..." else "https://... or vless://..."
        val buttonLabel = if (isRussian) "Отправить на телевизор" else "Send to TV"
        return """
        <!doctype html><html><head><meta charset="utf-8">
        <meta name="viewport" content="width=device-width,initial-scale=1">
        <title>ResultV TV</title>
        <style>
        body{background:#121212;color:#fff;font-family:system-ui,sans-serif;margin:0;padding:24px}
        .card{max-width:460px;margin:0 auto;background:#1c1c1c;border-radius:20px;padding:20px}
        h2{margin:0 0 8px;font-size:20px}
        p{margin:0 0 16px;color:#9ca3af;font-size:14px}
        textarea{width:100%;height:120px;box-sizing:border-box;border-radius:14px;border:1px solid #333;background:#141414;color:#fff;padding:12px;font-size:14px}
        button{margin-top:12px;width:100%;height:48px;border:0;border-radius:14px;background:#16a34a;color:#fff;font-weight:700;font-size:15px}
        </style></head><body><div class="card">
        <h2>ResultV TV</h2>
        <p>$subtitle</p>
        <form method="POST" action="$actionPath">
        <textarea name="text" placeholder="$placeholder"></textarea>
        <button type="submit">$buttonLabel</button>
        </form></div></body></html>
    """.trimIndent()
    }

    private fun buildDoneHtml(): String {
        val text = if (isRussian) "Отправлено на телевизор ✓" else "Sent to TV ✓"
        return """
        <!doctype html><html><head><meta charset="utf-8">
        <meta name="viewport" content="width=device-width,initial-scale=1">
        <title>ResultV TV</title>
        <style>body{background:#121212;color:#22c55e;font-family:system-ui,sans-serif;display:flex;align-items:center;justify-content:center;height:100vh;margin:0;font-size:18px;font-weight:700}</style>
        </head><body>$text</body></html>
    """.trimIndent()
    }
}
