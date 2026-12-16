package com.resultv.android.ui.screens

import android.util.Base64
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBars
import androidx.compose.foundation.layout.windowInsetsPadding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Close
import androidx.compose.material.icons.outlined.Edit
import androidx.compose.material3.BottomSheetDefaults
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Text
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.annotation.StringRes
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.setValue
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.rotate
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.input.VisualTransformation
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.resultv.android.R
import com.resultv.android.theme.RvCategory
import com.resultv.android.theme.RvColor
import com.resultv.android.theme.RvSpace
import com.resultv.android.theme.SegoeUi
import com.resultv.android.theme.rvBorder
import com.resultv.android.ui.components.ClearFocusOnImeHide
import com.resultv.android.ui.components.RvButtonLabel
import com.resultv.android.ui.components.RvButtonVariant
import com.resultv.android.ui.components.RvKitButton
import com.resultv.android.ui.components.RvSelectMenu
import com.resultv.android.ui.components.SheetSystemBars
import com.resultv.android.vpn.Profile
import com.resultv.android.vpn.ProfileRepository
import com.resultv.android.vpn.applyRawProxyEntryEdit
import com.resultv.android.vpn.applyStandardProxyEdit
import com.resultv.android.vpn.standardProxyEditUri
import com.resultv.android.vpn.standardProxyType
import com.resultv.android.vpn.standardProxyTypes
import mobile.Mobile
import org.json.JSONObject
import java.net.URLDecoder
import java.net.URLEncoder

private val EditorHeaderTitle = TextStyle(fontFamily = SegoeUi, fontSize = 14.sp, lineHeight = 18.sp, fontWeight = FontWeight.Bold)
private val EditorHeaderSub = TextStyle(fontFamily = SegoeUi, fontSize = 10.sp, lineHeight = 13.sp, fontWeight = FontWeight.SemiBold)
private val EditorSectionStyle = TextStyle(fontFamily = SegoeUi, fontSize = 12.sp, lineHeight = 15.sp, fontWeight = FontWeight.Bold)
private val EditorLabelStyle = TextStyle(fontFamily = SegoeUi, fontSize = 11.sp, lineHeight = 14.sp, fontWeight = FontWeight.SemiBold)
private val EditorFieldStyle = TextStyle(fontFamily = SegoeUi, fontSize = 12.sp, lineHeight = 16.8.sp, fontWeight = FontWeight.SemiBold)
private val EditorMonoStyle = TextStyle(fontFamily = FontFamily.Monospace, fontSize = 12.sp, lineHeight = 17.sp)

@Composable
private fun FieldRow(
    field: Field,
    value: String,
    onValue: (String) -> Unit,
) {
    field.sectionRes?.let {
        Text(
            text = stringResource(it),
            style = EditorSectionStyle,
            color = RvColor.whiteA50,
            modifier = Modifier.padding(top = RvSpace.nest3),
        )
    }
    val label = stringResource(field.labelRes)
    val placeholder = when {
        field.placeholderRes != null -> stringResource(field.placeholderRes)
        field.placeholderLiteral != null -> field.placeholderLiteral
        else -> null
    }
    val boxShape = RoundedCornerShape(16.dp)
    when (field.kind) {
        FieldKind.Text, FieldKind.Number, FieldKind.Password -> {
            Column(
                modifier = Modifier.fillMaxWidth(),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Text(
                    text = if (field.required) "$label *" else label,
                    style = EditorLabelStyle,
                    color = RvColor.description,
                )
                BasicTextField(
                    value = value,
                    onValueChange = onValue,
                    singleLine = true,
                    textStyle = EditorFieldStyle.copy(color = RvColor.White),
                    cursorBrush = SolidColor(RvColor.whiteA50),
                    visualTransformation = if (field.kind == FieldKind.Password) {
                        PasswordVisualTransformation()
                    } else {
                        VisualTransformation.None
                    },
                    keyboardOptions = when (field.kind) {
                        FieldKind.Number -> KeyboardOptions(keyboardType = KeyboardType.Number)
                        FieldKind.Password -> KeyboardOptions(keyboardType = KeyboardType.Password)
                        else -> KeyboardOptions.Default
                    },
                    modifier = Modifier.fillMaxWidth().heightIn(min = 44.dp),
                    decorationBox = { inner ->
                        Box(
                            modifier = Modifier
                                .fillMaxWidth()
                                .heightIn(min = 44.dp)
                                .clip(boxShape)
                                .background(RvColor.DarkGrey)
                                .padding(horizontal = 14.dp, vertical = 10.dp),
                            contentAlignment = Alignment.CenterStart,
                        ) {
                            if (value.isEmpty() && placeholder != null) {
                                Text(
                                    text = placeholder,
                                    style = EditorFieldStyle,
                                    color = RvColor.whiteA20,
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis,
                                )
                            }
                            inner()
                        }
                    },
                )
            }
        }
        FieldKind.Toggle -> {
            val checked = awgSwitchOn(value)
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .heightIn(min = 48.dp)
                    .clip(boxShape)
                    .background(RvColor.DarkGrey)
                    .toggleable(value = checked, role = Role.Switch) {
                        onValue(if (it) "on" else "off")
                    }
                    .padding(horizontal = 14.dp, vertical = 10.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(RvSpace.nest2),
            ) {
                Text(
                    text = label,
                    style = EditorFieldStyle,
                    color = RvColor.White,
                    modifier = Modifier.weight(1f),
                )
                RvSwitch(checked = checked)
            }
        }
        FieldKind.Choice -> {
            ChoiceField(
                label = label,
                value = value,
                options = field.options,
                onValue = onValue,
            )
        }
    }
}

@Composable
private fun ChoiceField(
    label: String,
    value: String,
    options: List<String>,
    onValue: (String) -> Unit,
) {
    var expanded by remember { mutableStateOf(false) }
    val none = stringResource(R.string.manual_choice_none)
    val boxShape = RoundedCornerShape(16.dp)
    Box(modifier = Modifier.fillMaxWidth()) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .heightIn(min = 48.dp)
                .clip(boxShape)
                .background(RvColor.DarkGrey)
                .clickable(role = Role.DropdownList) { expanded = true }
                .padding(horizontal = 14.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(RvSpace.nest2),
        ) {
            Text(
                text = label,
                style = EditorLabelStyle,
                color = RvColor.description,
                modifier = Modifier.weight(1f),
            )
            Text(
                text = value.ifBlank { none },
                style = RvButtonLabel,
                fontWeight = FontWeight.Bold,
                color = RvColor.White,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            Icon(
                painter = painterResource(R.drawable.ic_menu_arrow),
                contentDescription = null,
                tint = RvColor.whiteA50,
                modifier = Modifier.size(18.dp).rotate(180f),
            )
        }
        RvSelectMenu(
            expanded = expanded,
            onDismissRequest = { expanded = false },
            options = options.map { it to it.ifBlank { none } },
            selected = value,
            onSelect = onValue,
        )
    }
}

// ───────────────────────────── Spec model ─────────────────────────────

private enum class FieldKind { Text, Number, Password, Choice, Toggle }

/** Как Go читает выключатели AWG 3.1 (awgBoolFromAny): on/true/1/yes — включено. */
private fun awgSwitchOn(value: String): Boolean =
    value.trim().lowercase() in setOf("on", "true", "1", "yes")

private data class Field(
    val key: String,
    @StringRes val labelRes: Int,
    val kind: FieldKind = FieldKind.Text,
    val required: Boolean = false,
    val default: String = "",
    @StringRes val placeholderRes: Int? = null,
    val placeholderLiteral: String? = null,
    val options: List<String> = emptyList(),
    /** Заголовок группы, который рисуется над этим полем. */
    @StringRes val sectionRes: Int? = null,
)

private data class ProtocolSpec(
    val id: String,
    val title: String,
    val scheme: String,
    val fields: List<Field>,
    val build: (Map<String, String>) -> String,
)

// ───────────────────────────── Builders ─────────────────────────────

private val NameField = Field("name", R.string.manual_field_name, placeholderRes = R.string.manual_field_name_placeholder)
private val HostField = Field("host", R.string.manual_field_host, required = true, placeholderRes = R.string.manual_field_host_placeholder)
private val PortField = Field("port", R.string.manual_field_port, kind = FieldKind.Number, required = true, default = "443")
private const val DNS_PLACEHOLDER = "1.1.1.1, 8.8.8.8"

private fun enc(s: String): String = URLEncoder.encode(s, "UTF-8")

private fun frag(name: String): String =
    if (name.isBlank()) "" else "#" + enc(name)

private fun query(pairs: List<Pair<String, String>>): String {
    val nonEmpty = pairs.filter { it.second.isNotBlank() }
    if (nonEmpty.isEmpty()) return ""
    return "?" + nonEmpty.joinToString("&") { (k, v) -> "$k=${enc(v)}" }
}

private val Protocols: List<ProtocolSpec> = listOf(
    ProtocolSpec(
        id = "vless",
        title = "VLESS",
        scheme = "vless://",
        fields = listOf(
            NameField,
            HostField,
            PortField,
            Field("uuid", R.string.manual_field_uuid, required = true),
            Field("type", R.string.manual_field_network, kind = FieldKind.Choice, default = "tcp",
                options = listOf("tcp", "ws", "grpc", "xhttp", "httpupgrade", "h2")),
            Field("security", R.string.manual_field_security, kind = FieldKind.Choice, default = "none",
                options = listOf("none", "tls", "reality")),
            Field("flow", R.string.manual_field_flow, placeholderLiteral = "xtls-rprx-vision"),
            Field("sni", R.string.manual_field_sni),
            Field("fp", R.string.manual_field_fingerprint, kind = FieldKind.Choice, default = "",
                options = listOf("", "chrome", "firefox", "safari", "ios", "android", "edge", "random")),
            Field("pbk", R.string.manual_field_pbk),
            Field("sid", R.string.manual_field_sid),
            Field("path", R.string.manual_field_path),
            Field("host_header", R.string.manual_field_host_header),
            Field("alpn", R.string.manual_field_alpn, placeholderRes = R.string.manual_field_alpn_placeholder),
        ),
        build = { v ->
            val name = v["name"].orEmpty()
            "vless://${enc(v["uuid"]!!)}@${v["host"]}:${v["port"]}" +
                query(listOf(
                    "type" to v["type"].orEmpty(),
                    "security" to v["security"].orEmpty(),
                    "flow" to v["flow"].orEmpty(),
                    "sni" to v["sni"].orEmpty(),
                    "fp" to v["fp"].orEmpty(),
                    "pbk" to v["pbk"].orEmpty(),
                    "sid" to v["sid"].orEmpty(),
                    "path" to v["path"].orEmpty(),
                    "host" to v["host_header"].orEmpty(),
                    "alpn" to v["alpn"].orEmpty(),
                )) + frag(name)
        },
    ),

    ProtocolSpec(
        id = "vmess",
        title = "VMess",
        scheme = "vmess://",
        fields = listOf(
            NameField,
            HostField,
            PortField,
            Field("uuid", R.string.manual_field_uuid, required = true),
            Field("aid", R.string.manual_field_alterid, kind = FieldKind.Number, default = "0"),
            Field("net", R.string.manual_field_network, kind = FieldKind.Choice, default = "tcp",
                options = listOf("tcp", "ws", "grpc", "h2")),
            Field("path", R.string.manual_field_path),
            Field("host_header", R.string.manual_field_host_header),
            Field("tls", R.string.manual_field_tls, kind = FieldKind.Choice, default = "",
                options = listOf("", "tls")),
            Field("sni", R.string.manual_field_sni),
        ),
        build = { v ->
            val obj = JSONObject()
                .put("v", "2")
                .put("ps", v["name"].orEmpty().ifBlank { "VMess" })
                .put("add", v["host"])
                .put("port", v["port"])
                .put("id", v["uuid"])
                .put("aid", v["aid"].orEmpty().ifBlank { "0" })
                .put("net", v["net"].orEmpty().ifBlank { "tcp" })
                .put("path", v["path"].orEmpty())
                .put("host", v["host_header"].orEmpty())
                .put("tls", v["tls"].orEmpty())
            if (!v["sni"].isNullOrBlank()) obj.put("sni", v["sni"])
            val b64 = Base64.encodeToString(
                obj.toString().toByteArray(Charsets.UTF_8),
                Base64.NO_WRAP or Base64.NO_PADDING,
            )
            "vmess://$b64"
        },
    ),

    ProtocolSpec(
        id = "trojan",
        title = "Trojan",
        scheme = "trojan://",
        fields = listOf(
            NameField,
            HostField,
            PortField,
            Field("password", R.string.manual_field_password, kind = FieldKind.Password, required = true),
            Field("type", R.string.manual_field_network, kind = FieldKind.Choice, default = "tcp",
                options = listOf("tcp", "ws", "grpc")),
            Field("security", R.string.manual_field_security, kind = FieldKind.Choice, default = "tls",
                options = listOf("tls", "reality", "none")),
            Field("sni", R.string.manual_field_sni),
            Field("fp", R.string.manual_field_fingerprint, kind = FieldKind.Choice, default = "",
                options = listOf("", "chrome", "firefox", "safari", "ios", "android", "edge", "random")),
            Field("path", R.string.manual_field_path),
            Field("alpn", R.string.manual_field_alpn),
        ),
        build = { v ->
            "trojan://${enc(v["password"]!!)}@${v["host"]}:${v["port"]}" +
                query(listOf(
                    "type" to v["type"].orEmpty(),
                    "security" to v["security"].orEmpty(),
                    "sni" to v["sni"].orEmpty(),
                    "fp" to v["fp"].orEmpty(),
                    "path" to v["path"].orEmpty(),
                    "alpn" to v["alpn"].orEmpty(),
                )) + frag(v["name"].orEmpty())
        },
    ),

    ProtocolSpec(
        id = "ss",
        title = "Shadowsocks",
        scheme = "ss://",
        fields = listOf(
            NameField,
            HostField,
            PortField,
            Field("method", R.string.manual_field_method, kind = FieldKind.Choice, default = "aes-256-gcm",
                options = listOf(
                    "aes-256-gcm", "aes-128-gcm", "chacha20-ietf-poly1305",
                    "2022-blake3-aes-128-gcm", "2022-blake3-aes-256-gcm",
                    "2022-blake3-chacha20-poly1305", "none",
                )),
            Field("password", R.string.manual_field_password, kind = FieldKind.Password, required = true),
        ),
        build = { v ->
            val auth = "${v["method"].orEmpty()}:${v["password"]}"
            val b64 = Base64.encodeToString(
                auth.toByteArray(Charsets.UTF_8),
                Base64.NO_WRAP or Base64.NO_PADDING or Base64.URL_SAFE,
            )
            "ss://$b64@${v["host"]}:${v["port"]}" + frag(v["name"].orEmpty())
        },
    ),

    ProtocolSpec(
        id = "hy2",
        title = "Hysteria2",
        scheme = "hy2://",
        fields = listOf(
            NameField,
            HostField,
            PortField,
            Field("password", R.string.manual_field_password, kind = FieldKind.Password, required = true),
            Field("sni", R.string.manual_field_sni),
            Field("alpn", R.string.manual_field_alpn, default = "h3"),
            Field("insecure", R.string.manual_field_allow_insecure, kind = FieldKind.Choice, default = "0",
                options = listOf("0", "1")),
            Field("obfs", R.string.manual_field_obfuscation, kind = FieldKind.Choice, default = "",
                options = listOf("", "salamander")),
            Field("obfs-password", R.string.manual_field_obfs_password, kind = FieldKind.Password),
        ),
        build = { v ->
            "hy2://${enc(v["password"]!!)}@${v["host"]}:${v["port"]}" +
                query(listOf(
                    "sni" to v["sni"].orEmpty(),
                    "alpn" to v["alpn"].orEmpty(),
                    "insecure" to v["insecure"].orEmpty(),
                    "obfs" to v["obfs"].orEmpty(),
                    "obfs-password" to v["obfs-password"].orEmpty(),
                )) + frag(v["name"].orEmpty())
        },
    ),

    ProtocolSpec(
        id = "wg",
        title = "WireGuard",
        scheme = "wg://",
        fields = listOf(
            NameField,
            HostField,
            PortField,
            Field("private_key", R.string.manual_field_private_key, kind = FieldKind.Password, required = true),
            Field("public_key", R.string.manual_field_peer_public_key, required = true),
            Field("address", R.string.manual_field_address, placeholderRes = R.string.manual_field_address_placeholder,
                required = true),
            Field("allowed_ips", R.string.manual_field_allowed_ips, default = "0.0.0.0/0, ::/0"),
            Field("pre_shared_key", R.string.manual_field_psk, kind = FieldKind.Password),
            Field("mtu", R.string.manual_field_mtu, kind = FieldKind.Number, default = "1408"),
            // DNS из .conf: без поля сохранение правки выбросило бы его из ссылки.
            Field("dns", R.string.manual_field_dns, placeholderLiteral = DNS_PLACEHOLDER),
        ),
        build = { v ->
            "wg://${enc(v["private_key"]!!)}@${v["host"]}:${v["port"]}" +
                query(listOf(
                    "public_key" to v["public_key"].orEmpty(),
                    "address" to v["address"].orEmpty(),
                    "allowed_ips" to v["allowed_ips"].orEmpty(),
                    "pre_shared_key" to v["pre_shared_key"].orEmpty(),
                    "mtu" to v["mtu"].orEmpty(),
                    "dns" to v["dns"].orEmpty(),
                )) + frag(v["name"].orEmpty())
        },
    ),

    ProtocolSpec(
        id = "awg",
        title = "AmneziaWG",
        scheme = "awg://",
        fields = listOf(
            NameField,
            HostField,
            PortField,
            Field("private_key", R.string.manual_field_private_key, kind = FieldKind.Password, required = true),
            Field("public_key", R.string.manual_field_peer_public_key, required = true),
            Field("address", R.string.manual_field_address, required = true,
                placeholderRes = R.string.manual_field_address_placeholder),
            Field("allowed_ips", R.string.manual_field_allowed_ips, default = "0.0.0.0/0, ::/0"),
            Field("pre_shared_key", R.string.manual_field_psk, kind = FieldKind.Password),
            Field("mtu", R.string.manual_field_mtu, kind = FieldKind.Number, default = "1408"),
            Field("dns", R.string.manual_field_dns, placeholderLiteral = DNS_PLACEHOLDER),
            // AmneziaWG obfuscation params — protocol-defined, not localised.
            Field("jc", R.string.awg_jc, kind = FieldKind.Number),
            Field("jmin", R.string.awg_jmin, kind = FieldKind.Number),
            Field("jmax", R.string.awg_jmax, kind = FieldKind.Number),
            Field("s1", R.string.awg_s1, kind = FieldKind.Number),
            Field("s2", R.string.awg_s2, kind = FieldKind.Number),
            Field("s3", R.string.awg_s3, kind = FieldKind.Number),
            Field("s4", R.string.awg_s4, kind = FieldKind.Number),
            Field("h1", R.string.awg_h1),
            Field("h2", R.string.awg_h2),
            Field("h3", R.string.awg_h3),
            Field("h4", R.string.awg_h4),
            Field("i1", R.string.awg_i1),
            Field("i2", R.string.awg_i2),
            Field("i3", R.string.awg_i3),
            Field("i4", R.string.awg_i4),
            Field("i5", R.string.awg_i5),
            Field("j1", R.string.awg_j1),
            Field("j2", R.string.awg_j2),
            Field("j3", R.string.awg_j3),
            Field("header_protection_key", R.string.awg3_header_protection_key, sectionRes = R.string.awg3_section),
            Field("content_padding_addition", R.string.awg3_content_padding),
            Field("rekey_after_time", R.string.awg3_rekey_after),
            Field("rekey_timeout", R.string.awg3_rekey_timeout),
            Field("reject_after_time", R.string.awg3_reject_after),
            Field("keepalive_timeout", R.string.awg3_keepalive_timeout),
            Field("max_handshake_attempts", R.string.awg3_max_handshakes),
            // Выключатель пишется, только когда узел его заявил или человек его
            // тронул: пустое значение — «не заявлено», и в журнал про 3.1 тогда
            // ничего не пишется.
            Field("random_trailers", R.string.awg31_random_trailers, kind = FieldKind.Toggle,
                sectionRes = R.string.awg31_section),
            Field("disable_cookies", R.string.awg31_disable_cookies, kind = FieldKind.Toggle),
        ),
        build = { v ->
            val pairs = mutableListOf(
                "public_key" to v["public_key"].orEmpty(),
                "address" to v["address"].orEmpty(),
                "allowed_ips" to v["allowed_ips"].orEmpty(),
                "pre_shared_key" to v["pre_shared_key"].orEmpty(),
                "mtu" to v["mtu"].orEmpty(),
                "dns" to v["dns"].orEmpty(),
            )
            listOf("jc", "jmin", "jmax", "s1", "s2", "s3", "s4",
                "h1", "h2", "h3", "h4",
                "i1", "i2", "i3", "i4", "i5", "j1", "j2", "j3",
                // Без них сохранение правки молча выбрасывало параметры
                // 3.0/3.1, пришедшие из .conf или ссылки.
                "header_protection_key", "content_padding_addition",
                "rekey_after_time", "rekey_timeout", "reject_after_time",
                "keepalive_timeout", "max_handshake_attempts",
                "random_trailers", "disable_cookies").forEach { k ->
                v[k]?.takeIf { it.isNotBlank() }?.let { pairs.add(k to it) }
            }
            "awg://${enc(v["private_key"]!!)}@${v["host"]}:${v["port"]}" +
                query(pairs) + frag(v["name"].orEmpty())
        },
    ),

    ProtocolSpec(
        id = "naive",
        title = "Naive",
        scheme = "naive+https://",
        fields = listOf(
            NameField,
            HostField,
            PortField,
            Field("username", R.string.manual_field_username, required = true),
            Field("password", R.string.manual_field_password, kind = FieldKind.Password, required = true),
            Field("sni", R.string.manual_field_sni),
        ),
        build = { v ->
            "naive+https://${enc(v["username"]!!)}:${enc(v["password"]!!)}@${v["host"]}:${v["port"]}" +
                query(listOf(
                    "sni" to v["sni"].orEmpty(),
                )) + frag(v["name"].orEmpty())
        },
    ),
)

// ───────────────────────────── Full edit ─────────────────────────────
//
// Use a form for standard proxies and supported share links. Other personal
// servers can edit their saved source without dropping protocol-specific fields.

private val StandardProxyFields = listOf(
    NameField,
    Field("type", R.string.manual_choose_protocol, kind = FieldKind.Choice, options = standardProxyTypes),
    HostField,
    PortField,
    Field("username", R.string.manual_field_username),
    Field("password", R.string.manual_field_password, kind = FieldKind.Password),
)

private fun specForUri(uri: String): ProtocolSpec? {
    val scheme = uri.substringBefore("://", "").lowercase()
    val id = when (scheme) {
        "vless" -> "vless"
        "vmess" -> "vmess"
        "trojan" -> "trojan"
        "ss" -> "ss"
        "hy2", "hysteria2" -> "hy2"
        "wg", "wireguard" -> "wg"
        "awg", "amneziawg", "amnezia-wg" -> "awg"
        "naive+https", "naive" -> "naive"
        else -> return null
    }
    return Protocols.firstOrNull { it.id == id }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun ProfileFullEditSheet(
    profile: Profile,
    onDismiss: () -> Unit,
) {
    val ctx = LocalContext.current
    val storedEntry = profile.cachedEntry()
    val standardType = profile.standardProxyType()
    val isEntry = profile.entryJson.isNotBlank()
    val spec = remember(profile.id) { if (isEntry) null else specForUri(profile.uri) }
    val fields = when {
        standardType != null -> StandardProxyFields
        spec != null -> spec.fields
        else -> listOf(NameField)
    }
    val rawEdit = standardType == null && spec == null
    var raw by remember(profile.id) {
        mutableStateOf(storedEntry?.toString(2) ?: profile.entryJson.ifBlank { profile.uri })
    }
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)

    val values = remember(profile.id) {
        mutableStateMapOf<String, String>().apply {
            if (standardType != null) {
                val entry = storedEntry ?: runCatching { JSONObject(Mobile.parseProxyURI(profile.uri)) }.getOrNull()
                put("type", standardType)
                put("host", entry?.optString("ip").orEmpty())
                put("port", entry?.optString("port").orEmpty())
                put("username", entry?.optString("username").orEmpty())
                put("password", entry?.optString("password").orEmpty())
            } else if (spec != null) {
                putAll(decodeUriToValues(spec, profile.uri))
            }
            put("name", profile.name)
        }
    }
    var error by remember(profile.id) { mutableStateOf<String?>(null) }
    val errInvalid = stringResource(R.string.manual_err_invalid)

    val submit = submit@{
        val missing = fields.firstOrNull {
            it.required && values[it.key].orEmpty().isBlank()
        }
        if (missing != null) {
            error = ctx.getString(R.string.manual_err_required, ctx.getString(missing.labelRes))
            return@submit
        }
        val name = values["name"].orEmpty().trim().ifBlank { profile.name }
        try {
            when {
                standardType != null -> {
                    val uri = standardProxyEditUri(
                        values.getValue("type"),
                        values["host"].orEmpty(),
                        values["port"].orEmpty(),
                        values["username"].orEmpty(),
                        values["password"].orEmpty(),
                    )
                    val parsed = JSONObject(Mobile.parseProxyURI(uri))
                    val entry = applyStandardProxyEdit(storedEntry ?: JSONObject(), parsed, name)
                    ProfileRepository.updateEntry(profile.id, name, entry.toString())
                }
                isEntry -> {
                    val edited = applyRawProxyEntryEdit(storedEntry, raw, name).toString()
                    ProfileRepository.updateEntry(profile.id, name, edited)
                }
                else -> {
                    val uri = spec?.build(values) ?: raw.trim()
                    Mobile.parseProxyURI(uri)
                    ProfileRepository.updateUri(profile.id, name, uri)
                }
            }
        } catch (_: Exception) {
            error = errInvalid
            return@submit
        }
        onDismiss()
    }

    ModalBottomSheet(
        onDismissRequest = onDismiss,
        modifier = Modifier.windowInsetsPadding(WindowInsets.statusBars),
        sheetState = sheetState,
        containerColor = RvColor.Black,
        dragHandle = { BottomSheetDefaults.DragHandle(width = 32.dp, height = 4.dp, color = RvColor.whiteA20) },
    ) {
        SheetSystemBars()
        ClearFocusOnImeHide()
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .verticalScroll(rememberScrollState())
                .padding(start = 12.dp, end = 12.dp, top = 4.dp, bottom = 24.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(RvSpace.nest2),
            ) {
                Box(
                    modifier = Modifier
                        .size(44.dp)
                        .clip(CircleShape)
                        .background(RvCategory.Blue.tile),
                    contentAlignment = Alignment.Center,
                ) {
                    Icon(
                        imageVector = Icons.Outlined.Edit,
                        contentDescription = null,
                        tint = RvCategory.Blue.glyph,
                        modifier = Modifier.size(22.dp),
                    )
                }
                Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                    Text(
                        text = spec?.title ?: stringResource(R.string.proxies_edit_title),
                        style = EditorHeaderTitle,
                        color = RvColor.White,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    Text(
                        text = profile.name,
                        style = EditorHeaderSub,
                        color = RvColor.description,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                Box(
                    modifier = Modifier
                        .size(32.dp)
                        .clip(CircleShape)
                        .background(RvColor.Grey)
                        .clickable(role = Role.Button, onClick = onDismiss),
                    contentAlignment = Alignment.Center,
                ) {
                    Icon(
                        imageVector = Icons.Outlined.Close,
                        contentDescription = stringResource(R.string.action_close),
                        tint = RvColor.whiteA50,
                        modifier = Modifier.size(14.dp),
                    )
                }
            }

            val cardShape = RoundedCornerShape(20.dp)
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(cardShape)
                    .background(RvColor.Grey)
                    .rvBorder(cardShape)
                    .padding(14.dp),
                verticalArrangement = Arrangement.spacedBy(RvSpace.nest2),
            ) {
                fields.forEach { f ->
                    FieldRow(
                        field = f,
                        value = values[f.key].orEmpty(),
                        onValue = { values[f.key] = it; error = null },
                    )
                }

                if (rawEdit) {
                    val rawShape = RoundedCornerShape(16.dp)
                    Column(
                        modifier = Modifier.fillMaxWidth(),
                        verticalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        Text(
                            text = stringResource(if (isEntry) R.string.proxies_edit_config else R.string.proxies_edit_link),
                            style = EditorLabelStyle,
                            color = RvColor.description,
                        )
                        BasicTextField(
                            value = raw,
                            onValueChange = { raw = it; error = null },
                            textStyle = EditorMonoStyle.copy(color = RvColor.White),
                            cursorBrush = SolidColor(RvColor.whiteA50),
                            modifier = Modifier
                                .fillMaxWidth()
                                .heightIn(min = 120.dp),
                            decorationBox = { inner ->
                                Box(
                                    modifier = Modifier
                                        .fillMaxWidth()
                                        .heightIn(min = 120.dp)
                                        .clip(rawShape)
                                        .background(RvColor.DarkGrey)
                                        .padding(14.dp),
                                ) {
                                    inner()
                                }
                            },
                        )
                    }
                }
            }

            error?.let {
                Text(
                    text = it,
                    style = EditorLabelStyle,
                    color = RvColor.Errors,
                )
            }

            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(RvSpace.nest3),
            ) {
                RvKitButton(
                    label = stringResource(R.string.action_cancel),
                    onClick = onDismiss,
                    variant = RvButtonVariant.Default,
                    modifier = Modifier.weight(1f),
                )
                RvKitButton(
                    label = stringResource(R.string.action_save),
                    onClick = submit,
                    variant = RvButtonVariant.Green,
                    modifier = Modifier.weight(1f),
                )
            }
        }
    }
}

private fun dec(s: String): String =
    runCatching { URLDecoder.decode(s, "UTF-8") }.getOrDefault(s)

/** Reverse of each ProtocolSpec.build — fills form values from a share-URI. */
private fun decodeUriToValues(spec: ProtocolSpec, uri: String): Map<String, String> {
    val values = mutableMapOf<String, String>()
    spec.fields.forEach { values[it.key] = it.default }
    runCatching {
        when (spec.id) {
            "vmess" -> decodeVmess(uri, values)
            "ss" -> decodeSs(uri, values)
            else -> decodeGeneric(spec, uri, values)
        }
    }
    return values
}

/** scheme://cred@host:port?query#name protocols (vless/trojan/hy2/wg/awg/naive). */
private fun decodeGeneric(spec: ProtocolSpec, uri: String, values: MutableMap<String, String>) {
    val afterScheme = uri.substringAfter("://", "")
    val beforeFrag = afterScheme.substringBefore('#')
    val frag = afterScheme.substringAfter('#', "")
    if (frag.isNotEmpty()) values["name"] = dec(frag)

    val authority = beforeFrag.substringBefore('?')
    val query = parseQuery(beforeFrag.substringAfter('?', ""))
    val hasAt = authority.contains('@')
    val userinfo = if (hasAt) authority.substringBeforeLast('@') else ""
    val hostport = if (hasAt) authority.substringAfterLast('@') else authority
    val host = hostport.substringBeforeLast(':', hostport)
    val port = hostport.substringAfterLast(':', "")
    if (host.isNotEmpty()) values["host"] = host
    if (port.isNotEmpty() && port != hostport) values["port"] = port

    when (spec.id) {
        "vless" -> values["uuid"] = dec(userinfo)
        "trojan", "hy2" -> values["password"] = dec(userinfo)
        "wg", "awg" -> values["private_key"] = dec(userinfo)
        "naive" -> {
            val up = userinfo.split(":", limit = 2)
            values["username"] = dec(up.getOrElse(0) { "" })
            values["password"] = dec(up.getOrElse(1) { "" })
        }
    }

    // Remaining fields come straight from the query string. The credential
    // and host/port keys are already set above, so skip them here.
    spec.fields.forEach { f ->
        when (f.key) {
            "name", "host", "port", "uuid", "password", "private_key", "username" -> Unit
            // vless/trojan put the WS/H2 Host header in the "host" query param.
            "host_header" -> query["host"]?.let { values["host_header"] = it }
            else -> (query[f.key] ?: awgQueryValue(spec, query, f.key))?.let { values[f.key] = it }
        }
    }
}

/**
 * Ключи AWG 3.0/3.1 провайдеры пишут по-разному (HeaderProtectionKey,
 * header_protection_key, RandomTrailers) — Go сопоставляет их без учёта
 * регистра и разделителей (normalizeAWGKey), и форма обязана так же, иначе
 * правка покажет пустое поле и сохранение его потеряет.
 */
private fun awgQueryValue(spec: ProtocolSpec, query: Map<String, String>, key: String): String? {
    if (spec.id != "awg") return null
    fun norm(k: String) = k.lowercase().filter { it != '_' && it != '-' }
    val want = norm(key)
    return query.entries.firstOrNull { norm(it.key) == want }?.value
}

private fun decodeVmess(uri: String, values: MutableMap<String, String>) {
    val b64 = uri.substringAfter("://", "").substringBefore('#')
    val json = String(Base64.decode(b64, Base64.DEFAULT), Charsets.UTF_8)
    val o = JSONObject(json)
    o.optString("ps").takeIf { it.isNotBlank() }?.let { values["name"] = it }
    values["host"] = o.optString("add")
    values["port"] = o.optString("port")
    values["uuid"] = o.optString("id")
    values["aid"] = o.optString("aid", "0")
    values["net"] = o.optString("net").ifBlank { "tcp" }
    values["path"] = o.optString("path")
    values["host_header"] = o.optString("host")
    values["tls"] = o.optString("tls")
    values["sni"] = o.optString("sni")
}

private fun decodeSs(uri: String, values: MutableMap<String, String>) {
    val afterScheme = uri.substringAfter("://", "")
    val beforeFrag = afterScheme.substringBefore('#')
    val frag = afterScheme.substringAfter('#', "")
    if (frag.isNotEmpty()) values["name"] = dec(frag)
    val authority = beforeFrag.substringBefore('?')

    if (authority.contains('@')) {
        // ss://base64(method:password)@host:port  (the form our builder emits)
        val userinfo = authority.substringBeforeLast('@')
        val hostport = authority.substringAfterLast('@')
        values["host"] = hostport.substringBeforeLast(':', hostport)
        hostport.substringAfterLast(':', "").takeIf { it.isNotEmpty() }?.let { values["port"] = it }
        val creds = b64Decode(userinfo)
        val mp = creds.split(":", limit = 2)
        values["method"] = mp.getOrElse(0) { "" }
        values["password"] = mp.getOrElse(1) { "" }
    } else {
        // ss://base64(method:password@host:port)  (legacy single-blob form)
        val decoded = b64Decode(authority)
        val credPart = decoded.substringBeforeLast('@', "")
        val hostport = decoded.substringAfterLast('@', "")
        val mp = credPart.split(":", limit = 2)
        values["method"] = mp.getOrElse(0) { "" }
        values["password"] = mp.getOrElse(1) { "" }
        if (hostport.isNotEmpty()) {
            values["host"] = hostport.substringBeforeLast(':', hostport)
            hostport.substringAfterLast(':', "").takeIf { it.isNotEmpty() }?.let { values["port"] = it }
        }
    }
}

/** Tolerant base64 decode — tries URL-safe then standard, padded or not. */
private fun b64Decode(s: String): String {
    val flags = Base64.NO_WRAP or Base64.NO_PADDING
    return runCatching { String(Base64.decode(s, flags or Base64.URL_SAFE), Charsets.UTF_8) }
        .recoverCatching { String(Base64.decode(s, flags), Charsets.UTF_8) }
        .getOrDefault("")
}

private fun parseQuery(query: String): Map<String, String> {
    if (query.isBlank()) return emptyMap()
    return query.split('&').mapNotNull { pair ->
        val i = pair.indexOf('=')
        if (i <= 0) null else dec(pair.substring(0, i)) to dec(pair.substring(i + 1))
    }.toMap()
}
