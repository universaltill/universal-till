package com.universaltill.pos

import com.universaltill.pos.TseVolumeResolver.Candidate
import com.universaltill.pos.TseVolumeResolver.Result
import org.junit.Assert.assertEquals
import org.junit.Test

class TseVolumeResolverTest {
    private val internal = Candidate("/storage/emulated/0/Android/data/p/files", removable = false, emulated = true, mounted = true)
    private val sd = Candidate("/storage/ABCD-1234/Android/data/p/files", removable = true, emulated = false, mounted = true)
    private val usb = Candidate("/storage/EF01-5678/Android/data/p/files", removable = true, emulated = false, mounted = true)

    @Test fun skipsEmulatedAndNonRemovable() = assertEquals(Result.None, TseVolumeResolver.resolve(listOf(internal)))

    @Test fun picksTheOnlyRemovableVolume() =
        assertEquals(Result.Found(sd.path!!), TseVolumeResolver.resolve(listOf(internal, sd)))

    @Test fun unmountedOrNullPathIsNoCard() {
        assertEquals(Result.None, TseVolumeResolver.resolve(listOf(internal, sd.copy(mounted = false))))
        assertEquals(Result.None, TseVolumeResolver.resolve(listOf(sd.copy(path = null))))
    }

    @Test fun twoRemovableVolumesAreAmbiguousNeverGuessed() =
        assertEquals(Result.Ambiguous(listOf("ABCD-1234", "EF01-5678")), TseVolumeResolver.resolve(listOf(internal, sd, usb)))

    @Test fun storedChoiceSelectsByVolumeId() =
        assertEquals(Result.Found(usb.path!!), TseVolumeResolver.resolve(listOf(sd, usb), "EF01-5678"))

    @Test fun storedChoiceThatIsAbsentIsNoCardNotAnotherCard() =
        assertEquals(Result.None, TseVolumeResolver.resolve(listOf(sd), "EF01-5678"))

    @Test fun volumeIdParsing() {
        assertEquals("ABCD-1234", TseVolumeResolver.volumeId(sd.path))
        assertEquals("/mnt/x", TseVolumeResolver.volumeId("/mnt/x"))
        assertEquals("", TseVolumeResolver.volumeId(null))
    }
}
