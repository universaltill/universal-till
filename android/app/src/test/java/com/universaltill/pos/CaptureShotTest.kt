package com.universaltill.pos

import android.content.Context
import android.net.Uri
import android.provider.MediaStore
import androidx.activity.result.contract.ActivityResultContracts
import androidx.test.core.app.ApplicationProvider
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assume.assumeFalse
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

/**
 * "Take a Photo" opened the gallery on every Android till from 0.36.0 to
 * 0.50.2: the photo address could not be made, and the app fell back to the
 * picker without a word. This runs the REAL FileProvider against the app's
 * REAL merged manifest, the step no earlier test reached.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class CaptureShotTest {
    // ONE test: FileProvider keeps the folder of its first call for the whole
    // process, and Robolectric gives every test a new one.
    @Test
    fun takeAPhotoOpensTheCameraWithAnAddressItCanWriteTo() {
        // The card reader has no photo of its own: its manifest removes the provider.
        assumeFalse(BuildConfig.ON_READER_APP)
        val context: Context = ApplicationProvider.getApplicationContext()
        val shot = CaptureShot.create(context, 1_000)
        assertEquals("content", shot.uri.scheme)
        assertEquals("${context.packageName}.captures", shot.uri.authority)

        // What opens is the camera, not the gallery, and it gets the address.
        val intent = ActivityResultContracts.TakePicture().createIntent(context, shot.uri)
        assertEquals(MediaStore.ACTION_IMAGE_CAPTURE, intent.action)
        @Suppress("DEPRECATION")
        assertEquals(shot.uri, intent.getParcelableExtra<Uri>(MediaStore.EXTRA_OUTPUT))

        // The photo written there is the file the page gets.
        val photo = byteArrayOf(1, 2, 3)
        context.contentResolver.openOutputStream(shot.uri)!!.use { it.write(photo) }
        assertArrayEquals(photo, shot.file.readBytes())

        // The next photo, two hours later, sweeps the old one.
        val next = CaptureShot.create(context, 1_000 + 2 * 60 * 60 * 1000L)
        assertFalse(shot.file.exists())
        assertNotEquals(shot.uri, next.uri)
    }
}
