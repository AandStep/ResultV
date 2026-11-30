package com.resultv.android.vpn

import android.content.Context
import android.util.Log
import android.widget.Toast
import com.resultv.android.R
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.MainScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import mobile.Mobile
import org.json.JSONArray
import org.json.JSONObject

private const val TAG = "ResultV/DeepLink"

/**
 * One-shot import path triggered by `resultv://` intents. The Go side
 * (`Mobile.decodeDeepLink`) handles the RVSUB1 AES-GCM ciphertext that
 * arrives in `resultv://import/<base64>` and friends; we just need to
 * interpret the *plaintext* it returns:
 *
 *   - a subscription URL → fetch the subscription.
 *   - a proxy URI or endpoint → one standalone profile.
 *   - a multi-line text body → parse each line, accumulate profiles.
 *
 * Errors surface as toasts so a bad link never silently no-ops or crashes
 * launch. SubscriptionRepository / ProfileRepository writes are
 * synchronous so the user sees imported entries immediately when the
 * Proxies tab next collects.
 */
object DeepLinkImporter {

    fun import(context: Context, rawUrl: String) {
        val appCtx = context.applicationContext
        ensureReposReady(appCtx)
        // Ветка маршрутизации отделяется ДО расшифровки: routing-ссылка не
        // шифруется (профиль публичен, и требовать ключ RVSUB1 значило бы, что
        // сторонняя панель не может его опубликовать), поэтому decodeDeepLink
        // на ней споткнулся бы.
        //
        // Разделение делает Go: префиксов три, и копия их списка на Kotlin
        // разъехалась бы с парсером. Ошибись она в разрешающую сторону — и
        // импорт подписок умер бы молча.
        if (runCatching { Mobile.isRoutingDeepLink(rawUrl) }.getOrDefault(false)) {
            previewRouting(appCtx, rawUrl)
            return
        }
        MainScope().launch {
            val decoded = withContext(Dispatchers.IO) {
                runCatching { Mobile.decodeDeepLink(rawUrl) }
            }
            if (decoded.isFailure) {
                toast(appCtx, R.string.deeplink_err_decode)
                Log.w(TAG, "decode failed", decoded.exceptionOrNull())
                AppLog.error(R.string.log_import_decode_failed,
                    decoded.exceptionOrNull()?.message ?: "decode error")
                return@launch
            }
            val payload = JSONObject(decoded.getOrNull()!!)
            val plain = payload.optString("plain").trim()
            val source = payload.optString("source")
            if (plain.isEmpty()) {
                toast(appCtx, R.string.deeplink_err_empty)
                return@launch
            }
            dispatch(appCtx, plain, source)
        }
    }

    /**
     * Import an already-plaintext payload (no RVSUB1 decryption). Used by
     * the QR scanner — what comes off the camera is whatever the QR encodes
     * (share-link, subscription URL, or a `resultv://…` deep-link). For the
     * latter we fall back into [import] so the AES-GCM ciphertext path still
     * runs; everything else goes through the same dispatch logic as a
     * decoded deep-link.
     */
    fun importPlain(context: Context, raw: String) {
        val appCtx = context.applicationContext
        ensureReposReady(appCtx)
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) {
            toast(appCtx, R.string.deeplink_err_empty)
            return
        }
        if (trimmed.lowercase().startsWith("resultv:")) {
            import(appCtx, trimmed)
            return
        }
        MainScope().launch { dispatch(appCtx, trimmed, sourceTag = "") }
    }

    /**
     * Показать, что принесла ссылка, и ждать решения.
     *
     * Ничего не сохраняется и ничего не качается: `previewRoutingDeepLink`
     * только разбирает payload. Молча не применяется ничего — это то же
     * обещание, что даёт документ для панелей.
     */
    private fun previewRouting(ctx: Context, rawUrl: String) {
        val decoded = runCatching { Mobile.previewRoutingDeepLink(rawUrl) }
        val json = decoded.getOrNull()
        if (json == null) {
            val why = decoded.exceptionOrNull()?.message ?: "decode error"
            Log.w(TAG, "routing preview failed", decoded.exceptionOrNull())
            toast(ctx, R.string.routing_import_failed, why)
            AppLog.error(R.string.log_routing_compile_failed, "—", why)
            return
        }
        val profile = runCatching { routingProfileFromJson(JSONObject(json)) }.getOrNull()
        if (profile == null || profile.name.isBlank()) {
            toast(ctx, R.string.routing_import_failed, "bad payload")
            return
        }
        PendingRoutingImport.offer(profile)
    }

    /**
     * Shared dispatch for the deep-link and QR paths.
     */
    private suspend fun dispatch(ctx: Context, plain: String, sourceTag: String) {
        if (!NativeCore.available) {
            toast(ctx, R.string.native_core_unavailable)
            return
        }
        val explicitSubscription = sourceTag == "rvsub" &&
            !plain.contains('\n') && !plain.contains('\r') &&
            (plain.startsWith("http://", ignoreCase = true) || plain.startsWith("https://", ignoreCase = true))
        if (explicitSubscription || Mobile.isSubscriptionURL(plain, false)) {
            importSubscription(ctx, plain.trim(), sourceTag)
        } else {
            importInlineUris(ctx, plain)
        }
    }

    /**
     * Subscription URL path — re-uses Mobile.fetchSubscriptionV2 so we get
     * the same Subscription-Userinfo / Profile-Title metadata as the
     * AddScreen flow.
     */
    private suspend fun importSubscription(ctx: Context, subUrl: String, sourceTag: String) {
        val dataDir = ctx.filesDir.absolutePath
        val responseJson = withContext(Dispatchers.IO) {
            runCatching {
                BuildOptionsBuilder.fetchSubscription(subUrl, dataDir)
            }
        }
        if (responseJson.isFailure) {
            toast(ctx, R.string.deeplink_err_fetch)
            Log.w(TAG, "fetch failed", responseJson.exceptionOrNull())
            AppLog.warning(R.string.log_import_fetch_failed,
                responseJson.exceptionOrNull()?.message ?: "network error")
            return
        }
        val response = JSONObject(responseJson.getOrThrow())
        val fallbackName = subUrl.substringAfter("://").substringBefore('/')
        val saved = saveFetchedSubscription(subUrl, response, sourceTag, fallbackName)
        SubscriptionRouting.accept(
            routingJson = response.optString("routing"),
            subId = saved.id,
            subName = saved.title.ifBlank { subUrl },
            dataDir = dataDir,
            activate = true,
        )
        val imported = saved.profiles.count { !it.isSection }
        toast(ctx, R.string.deeplink_imported_subscription, imported)
        AppLog.success(R.string.log_sub_imported, saved.title.ifBlank { fallbackName }, imported)
    }

    internal data class SavedSubscription(val id: String, val title: String, val profiles: List<Profile>)

    internal fun saveFetchedSubscription(
        subUrl: String,
        response: JSONObject,
        sourceTag: String,
        fallbackName: String,
    ): SavedSubscription {
        val arr = response.optJSONArray("entries") ?: JSONArray()
        val title = response.optString("title")
        val userInfo = response.optString("userInfo")
        val supportUrl = response.optString("supportUrl")

        // Re-importing the same URL updates the existing record in place
        // rather than spawning a duplicate; a fresh URL inserts a new one.
        val subId = SubscriptionRepository.upsert(
            url = subUrl,
            name = title.ifBlank { fallbackName },
            title = title,
            userInfo = userInfo,
            supportUrl = supportUrl,
            source = sourceTag,
        )
        val profiles = (0 until arr.length()).map { i ->
            val o = arr.getJSONObject(i)
            val type = o.optString("type")
            val name = o.optString("name").ifBlank { "Profile ${i + 1}" }
            if (type.equals("SECTION", ignoreCase = true)) {
                Profile.section(name, subscriptionId = subId)
            } else {
                val uri = o.optString("uri")
                if (uri.isNotBlank())
                    Profile.fromUri(name, uri, subscriptionId = subId)
                else
                    Profile.fromEntryJson(name, o.toString(), subscriptionId = subId)
            }
        }
        ProfileRepository.replaceForSubscription(subId, profiles)
        return SavedSubscription(subId, title, profiles)
    }

    /**
     * Inline URI list — each non-empty line is parsed as a share-link and,
     * if it validates, becomes a standalone profile (subscriptionId="").
     */
    private fun importInlineUris(ctx: Context, body: String) {
        var added = 0
        body.lineSequence().forEach { raw ->
            val trimmed = raw.trim()
            if (trimmed.isEmpty()) return@forEach
            runCatching {
                val parsed = JSONObject(Mobile.parseProxyURI(trimmed))
                val profile = when (parsed.optString("type")) {
                    "HTTP", "HTTPS", "SOCKS4", "SOCKS4A", "SOCKS5" ->
                        Profile.fromEntryJson(parsed.optString("name"), parsed.toString())
                    else -> Profile.fromUri(nameFromShareUri(trimmed), trimmed)
                }
                ProfileRepository.add(profile)
                added++
            }
        }
        if (added == 0) {
            toast(ctx, R.string.deeplink_err_no_uris)
            AppLog.warning(R.string.log_import_no_uris)
        } else {
            toast(ctx, R.string.deeplink_imported_profiles, added)
            AppLog.success(R.string.log_profiles_imported, added)
        }
    }

    /** Best-effort: pull a friendly name from the URI fragment, fall back to scheme. */
    private fun nameFromShareUri(uri: String): String {
        val frag = uri.substringAfter('#', "").trim()
        if (frag.isNotEmpty()) {
            return runCatching { java.net.URLDecoder.decode(frag, "UTF-8") }
                .getOrDefault(frag)
        }
        val scheme = uri.substringBefore("://", "").ifBlank { return "Profile" }
        return scheme.uppercase()
    }

    private fun ensureReposReady(ctx: Context) {
        AppLog.init(ctx)
        ProfileRepository.init(ctx)
        SubscriptionRepository.init(ctx)
        SettingsRepository.init(ctx)
        RoutingRulesRepository.init(ctx)
        RoutingProfileRepository.init(ctx)
        AppRoutingRepository.init(ctx)
    }

    private fun toast(ctx: Context, resId: Int, vararg args: Any) {
        val msg = if (args.isEmpty()) ctx.getString(resId) else ctx.getString(resId, *args)
        Toast.makeText(ctx, msg, Toast.LENGTH_LONG).show()
    }
}

/**
 * Разобранный профиль маршрутизации, ждущий решения пользователя.
 *
 * Отдельным объектом, потому что путь диплинка начинается там, где спрашивать
 * некому: intent может прийти в сервис или в ещё не отрисованную активность.
 * MainActivity подписывается и показывает лист, когда сможет.
 */
object PendingRoutingImport {
    private val _pending = MutableStateFlow<RoutingProfile?>(null)
    val pending: StateFlow<RoutingProfile?> = _pending.asStateFlow()

    fun offer(p: RoutingProfile) {
        _pending.value = p
    }

    fun clear() {
        _pending.value = null
    }
}
