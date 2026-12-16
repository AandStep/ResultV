package com.resultv.android.vpn

import android.app.Application
import android.content.Intent
import androidx.core.net.toUri
import androidx.lifecycle.AndroidViewModel
import androidx.lifecycle.viewModelScope
import com.resultv.android.R
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import mobile.Mobile
import mobile.TelegramLogin
import org.json.JSONArray
import org.json.JSONObject

internal data class TelegramChoice(
    val url: String,
    val name: String,
    val expiresAt: Long,
    val active: Boolean,
    val added: Boolean = false,
    val counts: Map<String, Int>? = null,
) {
    fun available(now: Long = System.currentTimeMillis() / 1000) =
        active && (expiresAt <= 0 || expiresAt > now)
}

internal data class TelegramConnectState(
    val connecting: Boolean = false,
    val importing: Boolean = false,
    val choices: List<TelegramChoice> = emptyList(),
    val selected: Set<String> = emptySet(),
    val imported: Int = 0,
    val error: Int? = null,
)

internal class TelegramConnectViewModel(private val app: Application) : AndroidViewModel(app) {
    private val dataDir = app.filesDir.absolutePath
    private val _state = MutableStateFlow(TelegramConnectState())
    val state = _state.asStateFlow()
    private var attempt: TelegramLogin? = null
    private var browserUrl: String? = null
    private var previews: Job? = null
    private var importedUsable = false

    fun start(language: String) {
        if (attempt != null || _state.value.importing) return
        if (!NativeCore.available) {
            _state.value = TelegramConnectState(error = R.string.native_core_unavailable)
            return
        }
        previews?.cancel()
        importedUsable = false
        val login = Mobile.newTelegramLogin()
        attempt = login
        _state.value = TelegramConnectState(connecting = true)
        viewModelScope.launch {
            try {
                val reply = withContext(Dispatchers.IO) {
                    login.connect(language) { url ->
                        viewModelScope.launch {
                            if (attempt === login) {
                                browserUrl = url
                                openBrowser()
                            }
                        }
                    }
                }
                if (attempt !== login) return@launch
                val choices = parseChoices(reply)
                attempt = null
                browserUrl = null
                _state.value = TelegramConnectState(choices = choices)
                when {
                    choices.isEmpty() -> _state.value = TelegramConnectState(error = R.string.telegram_not_found)
                    choices.size == 1 && choices[0].available() -> importChoices(setOf(choices[0].url))
                    choices.size == 1 -> _state.value = TelegramConnectState(error = R.string.telegram_inactive)
                    else -> loadPreviews(choices)
                }
            } catch (error: CancellationException) {
                throw error
            } catch (error: Exception) {
                if (attempt === login) {
                    attempt = null
                    browserUrl = null
                    _state.value = TelegramConnectState(error = loginError(error.message))
                }
            } finally {
                login.cancel()
            }
        }
    }

    private fun openBrowser() {
        val url = browserUrl ?: return
        try {
            app.startActivity(Intent(Intent.ACTION_VIEW, url.toUri()).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
        } catch (_: Exception) {
            cancel()
            _state.value = TelegramConnectState(error = R.string.telegram_browser_missing)
        }
    }

    fun cancel() {
        if (_state.value.importing) return
        attempt?.cancel()
        attempt = null
        browserUrl = null
        previews?.cancel()
        _state.value = TelegramConnectState()
    }

    fun toggle(choice: TelegramChoice) {
        val current = _state.value
        if (current.importing || choice.added || !choice.available()) return
        val selected = current.selected
        _state.value = current.copy(selected = if (choice.url in selected) selected - choice.url else selected + choice.url)
    }

    fun importSelected() = importChoices(_state.value.selected)

    private fun importChoices(urls: Set<String>) {
        val current = _state.value
        val selected = current.choices.filter { it.url in urls }
        if (current.importing || selected.isEmpty()) return
        previews?.cancel()
        _state.value = current.copy(importing = true, error = null)
        viewModelScope.launch {
            val added = mutableSetOf<String>()
            for (choice in selected) {
                if (!choice.available()) continue
                try {
                    var profiles = installedProfiles(choice)
                    if (profiles.isEmpty()) {
                        // The bridge may return a subscription with provider notices only.
                        val response = fetch(choice)
                        if (!choice.available()) continue
                        profiles = installedProfiles(choice)
                        if (profiles.isEmpty()) {
                            val saved = DeepLinkImporter.saveFetchedSubscription(choice.url, response, "telegram", choice.name)
                            SubscriptionRouting.acceptAsync(
                                response.optString("routing"), saved.id, saved.title.ifBlank { choice.name }, dataDir, activate = false,
                            )
                            profiles = saved.profiles
                        }
                    }
                    if (profiles.isNotEmpty()) {
                        added += choice.url
                        importedUsable = importedUsable || profiles.any { !it.isSection }
                    }
                } catch (error: CancellationException) {
                    throw error
                } catch (_: Exception) {
                    // A failed download stays selected so it can be retried.
                }
            }
            val pending = urls - added
            val imported = current.imported + added.size
            if (pending.isEmpty()) {
                if (importedUsable) dropTemporaryAccess()
                _state.value = TelegramConnectState(imported = imported)
            } else {
                val choices = current.choices.map { if (it.url in added) it.copy(added = true) else it }
                _state.value = TelegramConnectState(
                    choices = choices,
                    selected = choices.filter { it.url in pending && it.available() }.map { it.url }.toSet(),
                    imported = imported,
                    error = R.string.telegram_import_failed,
                )
                loadPreviews(choices)
            }
        }
    }

    private fun parseChoices(reply: String): List<TelegramChoice> {
        val rows = JSONArray(reply)
        return (0 until rows.length()).map { index ->
            val row = rows.getJSONObject(index)
            val choice = TelegramChoice(
                url = row.getString("url"),
                name = row.optString("name").ifBlank { "ResultV" },
                expiresAt = row.optLong("expireUnix"),
                active = row.optBoolean("active"),
            )
            val installed = installedProfiles(choice)
            if (installed.isEmpty()) choice else choice.copy(
                added = true,
                counts = installed.groupingBy { if (it.isSection) "SECTION" else it.rawType.ifBlank { it.protocol } }.eachCount(),
            )
        }.distinctBy { Mobile.telegramSubscriptionKey(it.url) }
    }

    private fun installedProfiles(choice: TelegramChoice): List<Profile> {
        val key = Mobile.telegramSubscriptionKey(choice.url)
        val profiles = ProfileRepository.state.value.profiles.groupBy { it.subscriptionId }
        return SubscriptionRepository.state.value.subs.firstNotNullOfOrNull { sub ->
            if (sub.url == choice.url || key.isNotEmpty() && Mobile.telegramSubscriptionKey(sub.url) == key) {
                profiles[sub.id]
            } else null
        }.orEmpty()
    }

    private fun loadPreviews(choices: List<TelegramChoice>) {
        previews?.cancel()
        val pending = choices.filter { !it.added && it.available() && it.counts == null }
        if (pending.isEmpty()) return
        previews = viewModelScope.launch {
            coroutineScope {
                for (choice in pending) {
                    launch {
                        val counts = try {
                            val entries = fetch(choice).getJSONArray("entries")
                            (0 until entries.length()).groupingBy { entries.getJSONObject(it).getString("type") }.eachCount()
                        } catch (error: CancellationException) {
                            throw error
                        } catch (_: Exception) {
                            emptyMap()
                        }
                        val latest = _state.value
                        _state.value = latest.copy(
                            choices = latest.choices.map { if (it.url == choice.url) it.copy(counts = counts) else it },
                        )
                    }
                }
            }
        }
    }

    private suspend fun fetch(choice: TelegramChoice): JSONObject = withContext(Dispatchers.IO) {
        JSONObject(BuildOptionsBuilder.fetchSubscription(choice.url, dataDir, preview = true))
    }

    private fun dropTemporaryAccess() {
        val access = SubscriptionRepository.state.value.subs.filter { Mobile.isTelegramAccessSubscription(it.url) }
        val active = ProfileRepository.state.value.active
        if (access.any { it.id == active?.subscriptionId } &&
            (VpnState.status.value is VpnStatus.Connected || VpnState.status.value is VpnStatus.Connecting)) {
            app.stopService(Intent(app, ResultVpnService::class.java))
        }
        for (subscription in access) {
            SubscriptionRepository.delete(subscription.id)
            SubscriptionRouting.forget(subscription.id, dataDir)
        }
    }

    override fun onCleared() {
        attempt?.cancel()
        super.onCleared()
    }
}

private fun loginError(code: String?): Int = when (code) {
    "telegram_cancelled" -> R.string.telegram_cancelled
    "telegram_timeout" -> R.string.telegram_timeout
    "telegram_auth_failed" -> R.string.telegram_auth_failed
    "telegram_subscription_not_found" -> R.string.telegram_not_found
    "telegram_subscription_inactive" -> R.string.telegram_inactive
    "telegram_subscription_ambiguous" -> R.string.telegram_ambiguous
    else -> R.string.telegram_unavailable
}
