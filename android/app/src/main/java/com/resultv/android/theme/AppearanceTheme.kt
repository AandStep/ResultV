package com.resultv.android.theme

enum class AppearanceTheme(val preference: String) {
    Dark("dark"),
    Light("light"),
    System("system");

    fun isDark(systemDark: Boolean): Boolean = when (this) {
        Dark -> true
        Light -> false
        System -> systemDark
    }

    companion object {
        fun fromPreference(preference: String?): AppearanceTheme =
            entries.firstOrNull { it.preference == preference } ?: Dark
    }
}

/**
 * Controls whether the app uses the phone layout or the Android TV D-pad layout.
 * [Auto] detects TV hardware/platform signals; [Phone] and [Tv] let users on
 * non-standard AOSP TV boxes or external-display docks override detection.
 */
enum class UiModePreference(val preference: String) {
    Auto("auto"),
    Phone("phone"),
    Tv("tv");

    companion object {
        fun fromPreference(preference: String?): UiModePreference =
            entries.firstOrNull { it.preference == preference } ?: Auto
    }
}
