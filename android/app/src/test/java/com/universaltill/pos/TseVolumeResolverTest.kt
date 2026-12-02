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

    @Test fun choicesListedOnlyWhenAmbiguous() {
        assertEquals(listOf("ABCD-1234", "EF01-5678"), TseVolumeResolver.choices(listOf(internal, sd, usb)))
        assertEquals(emptyList<String>(), TseVolumeResolver.choices(listOf(internal, sd)))
        assertEquals(emptyList<String>(), TseVolumeResolver.choices(listOf(sd, usb), "EF01-5678"))
    }

    @Test fun storageVolumeUuidWinsOverThePathForTheId() {
        val withUuid = sd.copy(uuid = "1234-ABCD")
        assertEquals("1234-ABCD", withUuid.id)
        assertEquals("1234-ABCD", TseVolumeResolver.foundId(listOf(internal, withUuid)))
        assertEquals(Result.Found(withUuid.path!!), TseVolumeResolver.resolve(listOf(withUuid, usb), "1234-ABCD"))
        assertEquals("ABCD-1234", sd.copy(uuid = "").id) // an empty uuid falls back to the path
    }

    @Test fun foundIdIsEmptyWithoutACard() {
        assertEquals("", TseVolumeResolver.foundId(listOf(internal)))
        assertEquals("", TseVolumeResolver.foundId(listOf(sd, usb))) // ambiguous: never guessed
    }
}
