package dev.photovault.app.data

import dev.photovault.app.core.storage.FolderCacheState
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class FolderCacheLogicTest {

    @Test
    fun directChildren_returnsOnlyImmediateSubfoldersSorted() {
        val all = setOf("trips/", "trips/paris/", "trips/goa/", "trips/goa/day1/", "2026/", "2026/12/")
        assertEquals(listOf("2026/", "trips/"), FolderCacheLogic.directChildren("", all))
        assertEquals(listOf("trips/goa/", "trips/paris/"), FolderCacheLogic.directChildren("trips/", all))
        assertEquals(listOf("trips/goa/day1/"), FolderCacheLogic.directChildren("trips/goa", all))
        assertEquals(emptyList<String>(), FolderCacheLogic.directChildren("2026/12/", all))
    }

    @Test
    fun addLocalFolder_addsAncestorsAndMarksLeafSynced() {
        val initial = FolderCacheState()
        val updated = FolderCacheLogic.addLocalFolder(initial, "trips/goa/")

        assertTrue("trips/" in updated.folders)
        assertTrue("trips/goa/" in updated.folders)
        assertTrue("trips/goa/" in updated.localCreatedFolders)
        assertTrue(FolderCacheLogic.isParentSynced(updated, "trips/goa/"))
        // Parent itself is not marked synced in case R2 has sibling folders under trips/.
        assertFalse(FolderCacheLogic.isParentSynced(updated, "trips/"))
    }

    @Test
    fun applyRemoteRefresh_preservesLocalFoldersGraduatesUploadedAndPrunesStale() {
        val initial = FolderCacheState(
            folders = setOf("old/", "old/sub/", "trips/", "trips/goa/", "drafts/", "drafts/local/"),
            syncedParents = setOf("", "old/", "trips/"),
            localCreatedFolders = setOf("trips/goa/", "drafts/local/"),
            lastSyncedAtMs = 100L,
        )

        val refreshedRoot = FolderCacheLogic.applyRemoteRefresh(
            state = initial,
            parent = "",
            remoteChildren = listOf("2026/", "trips/"),
            syncedAtMs = 200L,
        )

        assertTrue("2026/" in refreshedRoot.folders)
        assertTrue("trips/" in refreshedRoot.folders)
        assertTrue("trips/goa/" in refreshedRoot.folders)
        // Ancestor of local-only folder is preserved until uploaded.
        assertTrue("drafts/" in refreshedRoot.folders)
        assertTrue("drafts/local/" in refreshedRoot.folders)
        // Stale remote folder and its subtree are pruned.
        assertFalse("old/" in refreshedRoot.folders)
        assertFalse("old/sub/" in refreshedRoot.folders)
        assertFalse("old/" in refreshedRoot.syncedParents)
        assertEquals(200L, refreshedRoot.lastSyncedAtMs)

        // When trips/goa/ appears in a later remote refresh of trips/, it graduates out of localCreatedFolders.
        val refreshedTrips = FolderCacheLogic.applyRemoteRefresh(
            state = refreshedRoot,
            parent = "trips/",
            remoteChildren = listOf("trips/goa/", "trips/paris/"),
            syncedAtMs = 300L,
        )
        assertFalse("trips/goa/" in refreshedTrips.localCreatedFolders)
        assertTrue("trips/paris/" in refreshedTrips.folders)
        assertEquals(300L, refreshedTrips.lastSyncedAtMs)
    }
}
