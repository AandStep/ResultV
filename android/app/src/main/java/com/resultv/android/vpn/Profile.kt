package com.resultv.android.vpn

import android.content.Context
import android.util.Log
import com.resultv.android.R
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.util.UUID

private const val TAG = "ResultV/Profiles"
private const val FILE_NAME = "profiles.json"

/**
 * A profile carries either a source URI (URL-pasted imports, share links)
 * or a parsed sing-box ProxyEntry JSON (subscription imports built from
 * Xray JSON, where there is no original URI to round-trip). At least one
 * is populated; Connect prefers entryJson when present.
 */
data class Profile(
    val id: String,
    val name: String,
    val uri: String = "",
    val entryJson: String = "",
    val isFavorite: Boolean = false,
    /** Non-empty when this profile came from a subscription import. */
    val subscriptionId: String = "",
    /** SECTION rows are labels (impVPN "выберите конфиг ниже"), not real outbounds. */
    val isSection: Boolean = false,
) {
    // Cached derived metadata — body-properties are computed once at
    // construction time and aren't part of equals/hashCode/copy/toString.
    // A .copy() reparses for the new instance (happens on rename / favourite
    // toggle, never in render paths).

    private val parsedEntry: JSONObject? = if (entryJson.isBlank()) null
        else runCatching { JSONObject(entryJson) }.getOrNull()

    /** Raw `type` from entryJson (e.g. "VLESS", "AUTO"). Empty if no entry. */
    val rawType: String = parsedEntry?.optString("type").orEmpty()

    /** True when this is an AUTO multi-target entry. */
    val isAuto: Boolean = rawType.equals("AUTO", ignoreCase = true)

    /** True when this concrete server carries failover relay endpoints (dual-relay cascade). */
    val hasRelayEndpoints: Boolean = !isAuto &&
        (parsedEntry?.optJSONObject("extra")?.optJSONArray("relay_endpoints")?.length() ?: 0) >= 2

    /** True when connect can pick between multiple endpoints and fail over on error. */
    val supportsFailover: Boolean get() = isAuto || hasRelayEndpoints

    /** Older AUTO entries only carried their flag in the display name. */
    val country: String? = if (isSection) null
        else parsedEntry?.optString("country")?.takeIf { it.length == 2 }
            ?: if (isAuto) leadingFlagCode(name) else null

    /** Normalised protocol code for the filter chips (SS→SHADOWSOCKS, WG/AWG aliases collapsed, AUTO→""). */
    val protocol: String = computeProtocol(isSection, rawType, uri)

    /**
     * Бейджи протокола для строки списка: тип, затем `security`, затем
     * `network` — перенос `getProtocolLabel` с ПК. У авто-группы и у
     * SECTION-строки бейджей нет: «Авто» рисует строка ресурсов, а
     * разделителю показывать нечего.
     */
    val badges: List<String> = computeBadges(isSection, isAuto, rawType, uri, parsedEntry)

    fun toJson(): JSONObject = JSONObject()
        .put("id", id)
        .put("name", name)
        .put("uri", uri)
        .put("entryJson", entryJson)
        .put("isFavorite", isFavorite)
        .put("subscriptionId", subscriptionId)
        .put("isSection", isSection)

    /** PingRepository reads this to avoid re-parsing entryJson on every probe. */
    internal fun cachedEntry(): JSONObject? = parsedEntry

    companion object {
        fun fromJson(o: JSONObject) = Profile(
            id = o.getString("id"),
            name = o.getString("name"),
            uri = o.optString("uri"),
            entryJson = o.optString("entryJson"),
            isFavorite = o.optBoolean("isFavorite", false),
            subscriptionId = o.optString("subscriptionId"),
            isSection = o.optBoolean("isSection", false),
        )

        fun fromUri(name: String, uri: String, subscriptionId: String = "") = Profile(
            id = UUID.randomUUID().toString(),
            name = name.ifBlank { "Untitled" },
            uri = uri,
            subscriptionId = subscriptionId,
        )

        fun fromEntryJson(name: String, entryJson: String, subscriptionId: String = "") = Profile(
            id = UUID.randomUUID().toString(),
            name = name.ifBlank { "Untitled" },
            entryJson = entryJson,
            subscriptionId = subscriptionId,
        )

        /** SECTION row — a visual separator imported from a subscription. */
        fun section(name: String, subscriptionId: String) = Profile(
            id = UUID.randomUUID().toString(),
            name = name.ifBlank { "—" },
            subscriptionId = subscriptionId,
            isSection = true,
        )
    }
}

private fun computeProtocol(isSection: Boolean, rawType: String, uri: String): String {
    if (isSection) return ""
    val raw = rawType.ifBlank { protocolFromUri(uri).orEmpty() }
    val up = raw.uppercase()
    if (up == "AUTO") return ""
    return when (up) {
        "SS", "SHADOWSOCKS" -> "SHADOWSOCKS"
        "WG", "WIREGUARD" -> "WIREGUARD"
        "AWG", "AMNEZIAWG", "AMNEZIA-WG" -> "AMNEZIAWG"
        else -> up
    }
}

private fun protocolFromUri(uri: String): String? {
    val schemeEnd = uri.indexOf("://")
    if (schemeEnd <= 0) return null
    return uri.substring(0, schemeEnd).uppercase()
}

/*
 * Ведущий флаг в имени — пара символов regional indicator (U+1F1E6…U+1F1FF).
 * `\x{...}` в java.util.regex работает по кодовым точкам, суррогатные пары
 * руками собирать не нужно.
 */
private val FLAG_EMOJI_PREFIX = Regex("^[\\x{1F1E6}-\\x{1F1FF}]{2}\\s*")

private fun leadingFlagCode(name: String): String? {
    val flag = FLAG_EMOJI_PREFIX.find(name.trimStart())?.value ?: return null
    fun letter(offset: Int) = 'a' + (flag.codePointAt(offset) - 0x1F1E6)
    return "${letter(0)}${letter(2)}"
}

/**
 * Имя сервера так, как оно показывается в списке: без ведущего флага и без
 * ведущего кода страны. Перенос `formatProxyDisplayName` с ПК
 * (`ResultVPC/frontend/src/utils/proxyParser.js`).
 *
 * Флаг уже стоит слева своей плиткой, и в имени он повторяется. Код страны
 * снимается только когда совпадает с тем, что мы и так знаем о профиле, и
 * только отдельным словом: иначе «NLD Server» превратился бы в «D Server».
 *
 * Если после чистки не осталось ничего — возвращается исходное имя: пустая
 * строка в списке хуже повторённого флага.
 */
fun serverDisplayName(name: String, countryCode: String?): String {
    if (name.isBlank()) return name
    var s = name.trim().replace(FLAG_EMOJI_PREFIX, "")
    val cc = countryCode?.trim()?.lowercase().orEmpty()
    if (cc.length == 2 && cc.all { it in 'a'..'z' }) {
        val next = s.replaceFirst(Regex("^$cc\\s+", RegexOption.IGNORE_CASE), "").trim()
        if (next.isNotEmpty()) s = next
    }
    return s.trim().ifEmpty { name }
}

/*
 * Типы, у которых читается поле `extra` для доп. бейджей (security, network).
 * Копия VPN_TYPES из ResultVPC/frontend/src/utils/proxyParser.js:847.
 * У остальных типов (TUIC, ANYTLS, HYSTERIA v1, SOCKS, SOCKS5, HTTP, HTTPS, SSH)
 * на ПК `extra` не читается — их бейджи состоят только из самого типа. Это
 * ограничивает шум в списке и соответствует тому, что на ПК показывают.
 */
private val VPN_TYPES = setOf("SS", "VMESS", "VLESS", "TROJAN", "WIREGUARD", "AMNEZIAWG", "HYSTERIA2", "NAIVEPROXY", "AUTO")

private fun computeBadges(
    isSection: Boolean,
    isAuto: Boolean,
    rawType: String,
    uri: String,
    entry: JSONObject?,
): List<String> {
    if (isSection || isAuto) return emptyList()
    val type = rawType.ifBlank { protocolFromUri(uri).orEmpty() }
    if (type.isBlank()) return emptyList()

    val out = mutableListOf(protocolCase(type))

    // Читаем `extra` только для VPN-типов, как на ПК (getProtocolLabel).
    // Остальным протоколам доп. бейджи не полагаются.
    if (!VPN_TYPES.contains(type.uppercase())) return out

    // Подписки отдают `extra` то объектом, то строкой с JSON внутри —
    // на ПК разбираются оба случая, здесь тоже.
    val extra = entry?.let { e ->
        e.optJSONObject("extra")
            ?: e.optString("extra").takeIf { it.isNotBlank() }
                ?.let { runCatching { JSONObject(it) }.getOrNull() }
    }
    if (extra != null) {
        when (extra.optString("security").lowercase()) {
            "reality" -> out += "Reality"
            "tls" -> out += "TLS"
        }
        when (extra.optString("network").ifBlank { "tcp" }.lowercase()) {
            "ws", "websocket" -> out += "WS"
            "grpc" -> out += "gRPC"
            "xhttp" -> out += "XHTTP"
            "h2", "http" -> out += "H2"
        }
    }
    return out
}

/*
 * Приложение отдаёт протокол капсом, а в макете он набран как имя продукта.
 * Правится только голова: хвост («Reality», «gRPC») уже в нужном виде.
 * Список — копия PROTOCOL_CASE из ResultVPC/frontend/src/views/redesign/format.js.
 */
internal fun protocolCase(type: String): String = when (type.uppercase()) {
    "HYSTERIA2" -> "Hysteria2"
    "HYSTERIA" -> "Hysteria"
    "VLESS" -> "VLESS"
    "VMESS" -> "VMess"
    "TROJAN" -> "Trojan"
    "SS", "SHADOWSOCKS" -> "Shadowsocks"
    "WG", "WIREGUARD" -> "WireGuard"
    "AWG", "AMNEZIAWG", "AMNEZIA-WG" -> "AmneziaWG"
    "TUIC" -> "TUIC"
    "ANYTLS" -> "AnyTLS"
    "NAIVEPROXY", "NAIVE" -> "NaiveProxy"
    "AUTO" -> "Auto"
    "SOCKS", "SOCKS5" -> type.uppercase()
    "HTTP", "HTTPS", "SSH" -> type.uppercase()
    else -> type.uppercase()
}

private fun Profile.subscriptionIdentity(): String = when {
    isSection -> "section:$name"
    isAuto -> "auto:$name"
    uri.isNotBlank() -> "uri:${uri.substringBefore('#')}"
    else -> {
        val entry = cachedEntry()
        val host = entry?.optString("ip").orEmpty()
        val port = entry?.optInt("port") ?: 0
        if (host.isBlank() || port == 0) "entry:$entryJson" else "$protocol|$host|$port"
    }
}

private fun Profile.subscriptionConnection(): Any? {
    if (uri.isNotBlank()) return uri.substringBefore('#')
    val entry = cachedEntry() ?: return null
    return listOf(entry.optString("username"), entry.optString("password"), jsonValue(entry.opt("extra")))
}

private fun jsonValue(value: Any?): Any? = when (value) {
    is JSONObject -> value.keys().asSequence().associateWith { jsonValue(value.opt(it)) }
    is JSONArray -> (0 until value.length()).map { jsonValue(value.opt(it)) }
    else -> value
}

internal fun Profile.connectionRevision() = Triple(id, uri, entryJson)

data class ProfilesState(
    val profiles: List<Profile> = emptyList(),
    val activeId: String? = null,
) {
    val active: Profile? get() = profiles.firstOrNull { !it.isSection && it.id == activeId }
}

/**
 * Single-process JSON-backed profile store. All access is synchronized; the
 * file is small (URIs + names) so we always write the whole document.
 */
object ProfileRepository {
    private val _state = MutableStateFlow(ProfilesState())
    val state: StateFlow<ProfilesState> = _state.asStateFlow()

    @Volatile private var file: File? = null

    @Synchronized
    fun init(ctx: Context) {
        if (file != null) return
        val f = File(ctx.filesDir, FILE_NAME)
        file = f
        _state.value = load(f)
    }

    @Synchronized
    fun add(profile: Profile) = mutate { s ->
        val list = s.profiles + profile
        s.copy(profiles = list, activeId = s.activeId ?: profile.id)
    }

    @Synchronized
    fun remove(id: String) = mutate { s ->
        val list = s.profiles.filterNot { it.id == id }
        val active = s.activeId?.takeUnless { it == id }
        s.copy(profiles = list, activeId = active)
    }

    /**
     * Drop every profile tagged with [subscriptionId]. Used by
     * SubscriptionRepository.delete to cascade. SECTION rows go away too.
     */
    @Synchronized
    fun removeBySubscriptionId(subscriptionId: String) = mutate { s ->
        val list = s.profiles.filterNot { it.subscriptionId == subscriptionId }
        val active = s.activeId?.takeIf { id -> list.any { !it.isSection && it.id == id } }
        s.copy(profiles = list, activeId = active)
    }

    @Synchronized
    fun replaceForSubscription(subscriptionId: String, fresh: List<Profile>): List<Profile> {
        val before = _state.value
        val (old, kept) = before.profiles.partition { it.subscriptionId == subscriptionId }
        val oldByKey = old.groupBy { it.subscriptionIdentity() }
        val freshByName = fresh.groupingBy { it.subscriptionIdentity() to it.name }.eachCount()
        val usedIds = kept.mapTo(mutableSetOf()) { it.id }
        val retainedIds = mutableSetOf<String>()
        val refreshed = fresh.map { incoming ->
            val key = incoming.subscriptionIdentity()
            val candidates = oldByKey[key].orEmpty()
            val connection = incoming.subscriptionConnection()
            val exact = candidates.filter { it.id !in usedIds && it.subscriptionConnection() == connection }
            val match = exact.firstOrNull { it.name == incoming.name }
                ?: candidates.filter { it.name == incoming.name }.singleOrNull()?.takeIf {
                    it.id !in usedIds && freshByName[key to incoming.name] == 1
                }
                ?: exact.singleOrNull()
            if (match == null) {
                val id = if (incoming.id in usedIds) UUID.randomUUID().toString() else incoming.id
                usedIds.add(id)
                incoming.copy(id = id)
            } else {
                usedIds.add(match.id)
                retainedIds.add(match.id)
                incoming.copy(id = match.id, isFavorite = match.isFavorite)
            }
        }
        val activeId = when {
            before.profiles.isEmpty() -> refreshed.firstOrNull { !it.isSection }?.id
            before.activeId in retainedIds || kept.any { !it.isSection && it.id == before.activeId } -> before.activeId
            else -> null
        }
        mutate { before.copy(profiles = kept + refreshed, activeId = activeId) }
        return refreshed
    }

    @Synchronized
    fun setActive(id: String) = mutate { s ->
        val target = s.profiles.firstOrNull { it.id == id } ?: return@mutate s
        // SECTION rows are labels, never selectable. Guard here too so a
        // stale UI tap can't poison activeId.
        if (target.isSection) return@mutate s
        s.copy(activeId = id)
    }

    @Synchronized
    fun toggleFavorite(id: String) = mutate { s ->
        val list = s.profiles.map {
            if (it.id == id) it.copy(isFavorite = !it.isFavorite) else it
        }
        s.copy(profiles = list)
    }

    @Synchronized
    fun rename(id: String, newName: String) = mutate { s ->
        val trimmed = newName.trim().ifBlank { return@mutate s }
        val list = s.profiles.map {
            if (it.id == id) it.copy(name = trimmed) else it
        }
        s.copy(profiles = list)
    }

    /**
     * Replace a standalone profile's name + share-URI in place (used by the
     * full "Edit" sheet). Keeps id / favourite / subscription so the row's
     * identity, ordering and active-selection survive the edit. entryJson is
     * cleared because the new URI is the source of truth for these profiles.
     */
    @Synchronized
    fun updateUri(id: String, newName: String, newUri: String) = mutate { s ->
        val name = newName.trim().ifBlank { return@mutate s }
        val uri = newUri.trim().ifBlank { return@mutate s }
        val list = s.profiles.map {
            if (it.id == id && it.canEditConnection()) it.copy(name = name, uri = uri, entryJson = "") else it
        }
        s.copy(profiles = list)
    }

    @Synchronized
    fun updateEntry(id: String, name: String, entryJson: String) = mutate { s ->
        val list = s.profiles.map {
            if (it.id == id && it.canEditConnection()) it.copy(name = name, uri = "", entryJson = entryJson) else it
        }
        s.copy(profiles = list)
    }

    /**
     * Swap the profile with id [id] one step up (delta=-1) or down (delta=+1)
     * inside its own "bucket": same [Profile.subscriptionId] and excluding
     * SECTION rows (those are visual labels and stay where they are).
     * Sub-imported groups therefore reorder within their group; standalone
     * profiles reorder within the standalone bucket. No-op at the edges.
     */
    @Synchronized
    fun move(id: String, delta: Int) = mutate { s ->
        if (delta == 0) return@mutate s
        val list = s.profiles.toMutableList()
        val idx = list.indexOfFirst { it.id == id }
        if (idx < 0) return@mutate s
        val target = list[idx]
        if (target.isSection) return@mutate s
        // Walk in the direction of delta until we land on another profile
        // in the same bucket (non-section, same subscriptionId). Sections
        // between us and the next sibling are skipped, not crossed.
        val swapIdx = idx + if (delta < 0) -1 else 1
        if (swapIdx !in list.indices) return@mutate s
        val neighbor = list[swapIdx]
        // Reorder never crosses a section label or a different subscription
        // bucket — those are visual boundaries.
        if (neighbor.isSection || neighbor.subscriptionId != target.subscriptionId) {
            return@mutate s
        }
        list[idx] = neighbor
        list[swapIdx] = target
        s.copy(profiles = list)
    }

    private fun mutate(block: (ProfilesState) -> ProfilesState) {
        val next = block(_state.value)
        if (next === _state.value) return
        _state.value = next
        file?.let { save(it, next) }
    }

    private fun load(f: File): ProfilesState = readRepositoryJson(
        f,
        ::decode,
        onRecovered = { error ->
            Log.w(TAG, "restored ${f.name} from backup", error)
            AppLog.warning(R.string.log_recovered_backup, f.name,
                source = AppLog.resolve(R.string.log_source_config))
        },
        onUnreadable = { error ->
            Log.w(TAG, "failed to read $f, starting empty", error)
            AppLog.warning(R.string.log_read_failed, f.name,
                source = AppLog.resolve(R.string.log_source_config))
        },
    ) ?: ProfilesState()

    private fun decode(text: String): ProfilesState {
        val root = JSONObject(text)
        val arr = root.getJSONArray("profiles")
        val list = (0 until arr.length()).map { Profile.fromJson(arr.getJSONObject(it)) }
        return ProfilesState(list, root.optString("activeId").takeIf { id -> list.any { !it.isSection && it.id == id } })
    }

    private fun save(f: File, s: ProfilesState) {
        try {
            val arr = JSONArray()
            s.profiles.forEach { arr.put(it.toJson()) }
            val root = JSONObject()
                .put("profiles", arr)
                .put("activeId", s.activeId ?: JSONObject.NULL)
            replaceRepositoryJson(f, root.toString(), ::decode)
        } catch (t: Throwable) {
            Log.e(TAG, "failed to persist profiles", t)
            AppLog.error(R.string.log_persist_failed, f.name,
                source = AppLog.resolve(R.string.log_source_config))
        }
    }
}
