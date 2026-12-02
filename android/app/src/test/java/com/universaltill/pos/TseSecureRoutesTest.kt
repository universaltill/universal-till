package com.universaltill.pos

import org.junit.Assert.assertEquals
import org.junit.Test

class TseSecureRoutesTest {
    @Test fun setupAndUnblockSubtreesAreSecure() {
        for (p in listOf("/ui/fiscal/device/setup", "/ui/fiscal/device/setup/", "/ui/fiscal/device/setup/record", "/ui/fiscal/device/unblock")) {
            assertEquals(p, true, TseSecureRoutes.isSecure(p))
        }
    }

    @Test fun otherRoutesAreNot() {
        for (p in listOf(null, "", "/", "/ui/fiscal/device", "/ui/fiscal/device/export", "/ui/fiscal/device/setups", "/ui/fiscal/device/unblocked", "/settings")) {
            assertEquals(p, false, TseSecureRoutes.isSecure(p))
        }
    }
}
