package dev.photovault.app.ui.gallerypicker

import org.junit.Assert.assertEquals
import org.junit.Test

class GallerySelectionTest {

    @Test
    fun findUnselectedBetweenIds_selectsAllGapsBetweenFirstAndLast() {
        val ordered = listOf(1L, 2L, 3L, 4L, 5L, 6L, 7L, 8L)

        // Single gap between two selected items
        assertEquals(listOf(3L, 4L, 5L), findUnselectedBetweenIds(ordered, setOf(2L, 6L)))

        // Multiple gaps with middle item already selected
        assertEquals(listOf(3L, 5L, 6L), findUnselectedBetweenIds(ordered, setOf(2L, 4L, 7L)))

        // Full span from first to last
        assertEquals(listOf(2L, 3L, 4L, 5L, 6L, 7L), findUnselectedBetweenIds(ordered, setOf(1L, 8L)))
    }

    @Test
    fun findUnselectedBetweenIds_returnsEmptyWhenNoGap() {
        val ordered = listOf(1L, 2L, 3L, 4L, 5L)

        assertEquals(emptyList<Long>(), findUnselectedBetweenIds(ordered, emptySet()))
        assertEquals(emptyList<Long>(), findUnselectedBetweenIds(ordered, setOf(2L)))
        assertEquals(emptyList<Long>(), findUnselectedBetweenIds(ordered, setOf(2L, 3L)))
        assertEquals(emptyList<Long>(), findUnselectedBetweenIds(ordered, setOf(2L, 3L, 4L)))
        assertEquals(emptyList<Long>(), findUnselectedBetweenIds(ordered, setOf(1L, 2L, 3L, 4L, 5L)))
        assertEquals(emptyList<Long>(), findUnselectedBetweenIds(listOf(1L, 2L), setOf(1L, 2L)))
    }

    @Test
    fun formatVideoDuration_formatsMinutesAndHours() {
        assertEquals("0:00", formatVideoDuration(0L))
        assertEquals("0:00", formatVideoDuration(-500L))
        assertEquals("0:09", formatVideoDuration(9_400L))
        assertEquals("1:05", formatVideoDuration(65_000L))
        assertEquals("1:02:03", formatVideoDuration(3_723_000L))
    }
}
