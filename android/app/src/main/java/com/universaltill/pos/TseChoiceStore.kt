package com.universaltill.pos

import android.content.Context

/**
 * The owner's pick between two removable volumes. Device-local on purpose: a
 * card slot belongs to this tablet, so the choice is never synced to the shop.
 * The value is a storage volume id, not a path.
 */
interface TseChoiceStore {
    fun load(): String?
    fun save(id: String)
}

class PrefsTseChoiceStore(context: Context) : TseChoiceStore {
    private val prefs = context.getSharedPreferences("tse_shell", Context.MODE_PRIVATE)
    override fun load(): String? = prefs.getString(KEY, null)?.takeIf { it.isNotEmpty() }
    override fun save(id: String) {
        prefs.edit().putString(KEY, id).apply()
    }

    private companion object {
        const val KEY = "volume_id"
    }
}
