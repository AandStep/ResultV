package com.resultv.android.vpn

// Android can still deliver callbacks for the previous network during handover.
// Keep the last working interface until the replacement has link properties.
internal class DefaultLink<N : Any, T : Any>(private val priority: (T) -> Int = { 0 }) {
    private val links = linkedMapOf<N, T?>()
    val current: T?
        get() = links.values.filterNotNull().asReversed().maxByOrNull(priority)

    fun available(id: N) {
        if (id !in links) links[id] = null
    }

    fun contains(id: N) = id in links

    fun update(id: N, value: T?) {
        if (id in links) links[id] = value
    }

    fun lost(id: N) {
        links.remove(id)
    }
}
