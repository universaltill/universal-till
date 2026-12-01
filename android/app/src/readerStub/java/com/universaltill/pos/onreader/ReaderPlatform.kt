package com.universaltill.pos.onreader

import android.content.Context
import com.universaltill.pos.tap.CloudApi
import com.universaltill.pos.tap.TapToPayEngine
import com.universaltill.pos.tap.UiActions

/**
 * ut-docs#7093 / ADR-0235 D1: the no-op side, compiled into arm64, armv7, universal and play (the exact mirror of
 * ttpStub). No Apps on Devices class exists in these builds, so none is in their dex
 * (scripts/ci/check-android-stripe-sdk.sh absent).
 */
object ReaderPlatform {
    const val sdkCompiledIn = false

    fun create(appContext: Context, ui: UiActions, cloud: CloudApi): TapToPayEngine? = null
}
