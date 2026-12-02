package com.universaltill.pos

/**
 * ADR-0229 Decision 3 (still Proposed; ships dark, ut-docs#7327): pick the
 * app-specific directory on a removable volume out of what
 * `getExternalFilesDirs(null)` returned. Pure, so it runs on the JVM.
 *
 * The shell never reads or writes the card and never sees its root on Android
 * 11+, so it cannot tell a TSE card from any other card: Go's first exchange
 * decides. No storage permission is involved.
 */
object TseVolumeResolver {
    /** One entry of getExternalFilesDirs; [path] is null when the volume is not mounted. */
    data class Candidate(
        val path: String?,
        val removable: Boolean,
        val emulated: Boolean,
        val mounted: Boolean,
        /** StorageVolume.getUuid() when the platform gave one; else the id comes from the path. */
        val uuid: String? = null,
    ) {
        val id: String get() = uuid?.takeIf { it.isNotEmpty() } ?: volumeId(path)
    }

    sealed class Result {
        object None : Result()
        data class Found(val path: String) : Result()

        /** More than one removable volume and no stored choice: the owner picks, never guessed. */
        data class Ambiguous(val ids: List<String>) : Result()
    }

    /** `/storage/ABCD-1234/Android/data/pkg/files` -> `ABCD-1234`; anything else -> the path itself. */
    fun volumeId(path: String?): String {
        if (path.isNullOrEmpty()) return ""
        val parts = path.split('/').filter { it.isNotEmpty() }
        return if (parts.size >= 2 && parts[0] == "storage") parts[1] else path
    }

    /** The ids the owner has to choose between, or empty when nothing needs choosing. */
    fun choices(candidates: List<Candidate>, preferredId: String? = null): List<String> =
        (resolve(candidates, preferredId) as? Result.Ambiguous)?.ids ?: emptyList()

    /** The id of the volume [resolve] picked, or "" (no card, or ambiguous). */
    fun foundId(candidates: List<Candidate>, preferredId: String? = null): String {
        val found = resolve(candidates, preferredId) as? Result.Found ?: return ""
        return candidates.firstOrNull { it.path == found.path }?.id ?: ""
    }

    fun resolve(candidates: List<Candidate>, preferredId: String? = null): Result {
        val usable = candidates.filter { !it.path.isNullOrEmpty() && it.removable && !it.emulated && it.mounted }
        if (usable.isEmpty()) return Result.None
        if (preferredId != null) {
            usable.firstOrNull { it.id == preferredId }?.let { return Result.Found(it.path!!) }
            // A stored choice that is not present is "no card", never "pick another".
            return Result.None
        }
        if (usable.size == 1) return Result.Found(usable[0].path!!)
        return Result.Ambiguous(usable.map { it.id })
    }
}
