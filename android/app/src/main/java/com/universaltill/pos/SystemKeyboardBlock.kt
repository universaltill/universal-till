package com.universaltill.pos

/**
 * The decisions behind [TillWebView]'s system-keyboard block, apart from the
 * WebView so a JVM test can check them (review 1220 S6: a WebView cannot be
 * built on the JVM). While [blocked] (osk.js says our on-screen keyboard is the
 * one in use), the view is no text editor and has no input connection, so
 * Android never opens its own keyboard for it. [onChange] runs once per real
 * change and makes Android re-ask for the focused field (restartInput).
 */
class SystemKeyboardBlock(private val onChange: () -> Unit) {
    @Volatile
    var blocked: Boolean = false
        set(value) {
            if (field == value) return
            field = value
            onChange()
        }

    /** onCheckIsTextEditor: [webViewAnswer] is the WebView's own (super) answer. */
    fun isTextEditor(webViewAnswer: () -> Boolean): Boolean = if (blocked) false else webViewAnswer()

    /** onCreateInputConnection: [create] (super) is not even called while blocked. */
    fun <T> inputConnection(create: () -> T?): T? = if (blocked) null else create()

    /** A new page re-earns the block: osk.js asks again; a page without it keeps the system keyboard. */
    fun onPageStarted() {
        blocked = false
    }
}
