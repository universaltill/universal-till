package com.universaltill.pos

/** Where the till server's start is. Exactly one of [starting], [address], [error] is set once a start began. */
data class StartState(
    val starting: Boolean = false,
    val address: String? = null,
    val error: String? = null,
    /** Database update: [step] of [steps] done; 0 of 0 when there is none. */
    val step: Int = 0,
    val steps: Int = 0,
)

/**
 * The one owner of the start state in [TillService] (ut-docs#8855): [begin] lets one start through at a time and
 * drops the error of the last one. Pure, so it is tested on the JVM.
 */
class StartGate {
    @Volatile
    var state = StartState()
        private set

    /** True: the caller must start the server now. False: a start runs or the server is up. */
    @Synchronized
    fun begin(): Boolean {
        if (state.starting || state.address != null) return false
        state = StartState(starting = true)
        return true
    }

    @Synchronized
    fun succeeded(address: String) {
        state = StartState(address = address)
    }

    @Synchronized
    fun failed(error: String) {
        state = StartState(error = error)
    }

    /** False when no start is running (a late report, or a restart inside the running app). */
    @Synchronized
    fun progress(step: Int, steps: Int): Boolean {
        if (!state.starting) return false
        state = state.copy(step = step, steps = steps)
        return true
    }
}
