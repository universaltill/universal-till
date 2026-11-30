package com.universaltill.pos

import mobile.KeepAwakeBridge

/**
 * ADR-0228 Decision 4 (ut-docs#7327): the Kotlin end of `mobile.KeepAwakeBridge`.
 * Go calls [setLanMode] after every server start and restart; the Settings
 * keep-awake card reads [sleepProtection] and starts [openBatterySettings].
 * Calls arrive on Go goroutines.
 */
class KeepAwakeBridgeImpl(private val service: TillService) : KeepAwakeBridge {
    override fun setLanMode(on: Boolean) = service.setLanMode(on)

    override fun sleepProtection(): String = LanBridgeLogic.sleepProtectionWire(service.sleepProtection())

    override fun openBatterySettings() {
        service.startActivity(KeepAwake.batteryIntent(service))
    }

    override fun diagnosticsLine(): String = service.diagnosticsLine()
}
