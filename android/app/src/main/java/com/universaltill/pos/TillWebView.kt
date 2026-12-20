package com.universaltill.pos

import android.content.Context
import android.util.AttributeSet
import android.view.inputmethod.EditorInfo
import android.view.inputmethod.InputConnection
import android.view.inputmethod.InputMethodManager
import android.webkit.WebView

/**
 * The till's WebView. While the page says our own on-screen keyboard is the one
 * in use ([systemKeyboardBlocked], set from osk.js through the kiosk bridge), this
 * view reports that it is not a text editor, so Android never opens the system
 * keyboard for it: no page script, field type or focus change can make it appear
 * and then be hidden again (the per-key blink, owner 2026-12-20; the old fix hid
 * the keyboard AFTER it had started to show, so any trigger still flashed).
 *
 * Hardware keyboards and barcode scanners that type as a keyboard are key events,
 * not input-method events: Chromium handles them without an input connection.
 * Verified on the emulator (see docs/code-reviews/2026-12-20-keyboard-blink-email-number.md).
 * Not verified on hardware (review 1220 S6): input services that deliver text
 * through the input connection (commitText) rather than key events, and
 * dead-key composition on a hardware keyboard, get no connection while blocked.
 * The decisions live in [SystemKeyboardBlock] (JVM-tested).
 */
class TillWebView @JvmOverloads constructor(
    context: Context,
    attrs: AttributeSet? = null,
) : WebView(context, attrs) {

    // Nullable on purpose: WebView's own constructor runs before this
    // initialiser, and an override it might call then must not crash.
    private val block: SystemKeyboardBlock? = SystemKeyboardBlock {
        // Make Android re-ask onCheckIsTextEditor() for the focused field.
        post {
            (context.getSystemService(Context.INPUT_METHOD_SERVICE) as? InputMethodManager)?.restartInput(this)
        }
    }

    var systemKeyboardBlocked: Boolean
        get() = block?.blocked ?: false
        set(value) {
            block?.blocked = value
        }

    /** Called from the WebViewClient's onPageStarted: a new page starts unblocked. */
    fun onPageStarted() {
        block?.onPageStarted()
    }

    override fun onCheckIsTextEditor(): Boolean =
        block?.isTextEditor { super.onCheckIsTextEditor() } ?: super.onCheckIsTextEditor()

    /** No input connection while blocked: the system keyboard has nothing to attach to. */
    override fun onCreateInputConnection(outAttrs: EditorInfo): InputConnection? =
        if (block == null) super.onCreateInputConnection(outAttrs) else block.inputConnection { super.onCreateInputConnection(outAttrs) }
}
