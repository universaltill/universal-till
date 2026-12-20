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
 */
class TillWebView @JvmOverloads constructor(
    context: Context,
    attrs: AttributeSet? = null,
) : WebView(context, attrs) {

    @Volatile
    var systemKeyboardBlocked: Boolean = false
        set(value) {
            if (field == value) return
            field = value
            // Make Android re-ask onCheckIsTextEditor() for the focused field.
            post {
                (context.getSystemService(Context.INPUT_METHOD_SERVICE) as? InputMethodManager)?.restartInput(this)
            }
        }

    override fun onCheckIsTextEditor(): Boolean =
        if (systemKeyboardBlocked) false else super.onCheckIsTextEditor()

    /** No input connection while blocked: the system keyboard has nothing to attach to. */
    override fun onCreateInputConnection(outAttrs: EditorInfo): InputConnection? =
        if (systemKeyboardBlocked) null else super.onCreateInputConnection(outAttrs)
}
