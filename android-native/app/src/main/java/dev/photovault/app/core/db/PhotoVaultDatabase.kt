package dev.photovault.app.core.db

import android.content.Context
import androidx.room.Database
import androidx.room.Room
import androidx.room.RoomDatabase

@Database(
    entities = [UploadQueueEntity::class],
    version = 1,
    exportSchema = true,
)
abstract class PhotoVaultDatabase : RoomDatabase() {
    abstract fun uploadQueueDao(): UploadQueueDao

    companion object {
        private const val DB_NAME = "photo_vault.db"

        fun create(context: Context): PhotoVaultDatabase {
            return Room.databaseBuilder(
                context.applicationContext,
                PhotoVaultDatabase::class.java,
                DB_NAME,
            )
                .fallbackToDestructiveMigration()
                .build()
        }
    }
}
