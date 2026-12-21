package com.universaltill.pos.tap

/** One-line, bounded, secret-free description of an SDK failure for the UTReader log tag. */
object UTReaderLine {
    private const val MAX = 160
    private val secretLike = Regex("[A-Za-z0-9]+_secret_[A-Za-z0-9]+|(sk|rk|pk)_(test|live)_[A-Za-z0-9]+|tmr_[A-Za-z0-9]+|pst_[A-Za-z0-9_]+")

    private fun clean(s: String?): String =
        (s ?: "-").replace(secretLike, "[redacted]").replace(Regex("\\s+"), " ").trim().take(MAX).ifEmpty { "-" }

    fun of(step: String, exceptionClass: String, code: String, message: String?, apiCode: String?, apiMessage: String?): String =
        "$step failed: class=${clean(exceptionClass)} code=${clean(code)} message=${clean(message)} api_code=${clean(apiCode)} api_message=${clean(apiMessage)}"
}
