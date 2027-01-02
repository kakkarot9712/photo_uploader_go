// Exact TypeScript types mirroring the existing Go backend JSON contracts.

export interface ApiErrorEnvelope {
  error: {
    code: string;
    message: string;
  };
}

export interface HealthResponse {
  status: string;
  reason?: string;
}

export interface SessionResponse {
  authenticated: boolean;
  username: string;
  csrfToken: string;
  expiresAt: string;
  /** Returned by POST /api/v1/auth/login for Bearer authentication. */
  sessionToken?: string;
}

export interface LoginRequest {
  username: string;
  password: string;
}

export interface LogoutResponse {
  ok: boolean;
}

export interface CreateFileRequest {
  filename: string;
  contentType: string;
  size: number;
  folder?: string;
}

export interface PresignedFile {
  uploadId: string;
  objectKey: string;
  uploadMode?: 'local' | 'remote';
  uploadUrl: string;
  localUploadUrl?: string;
  method: string;
  headers: Record<string, string>;
  expiresAt: string;
  skipped?: boolean;
  skipReason?: string;
}

export interface CreateBatchResponse {
  batchId: string;
  uploadMode?: 'local' | 'remote';
  files: PresignedFile[];
}

export interface RefreshBatchResponse {
  batchId: string;
  files: PresignedFile[];
}

export type UploadItemStatus = 'pending' | 'completed' | 'failed' | 'expired' | 'deleted';

export type LifecycleState =
  | 'RECEIVED'
  | 'STAGING'
  | 'STAGED_LOCALLY'
  | 'UPLOADING_TO_R2'
  | 'UPLOADED_TO_R2'
  | 'R2_VERIFIED'
  | 'CACHE_REFRESHED'
  | 'IMMICH_SCAN_QUEUED'
  | 'IMMICH_PROCESSING'
  | 'IMMICH_PROCESSING_COMPLETED'
  | 'LOCAL_CLEANUP_PENDING'
  | 'COMPLETED'
  | 'FAILED';

export interface ItemStatusView {
  uploadId: string;
  objectKey: string;
  photoId?: string;
  originalFilename: string;
  contentType: string;
  declaredSize: number;
  actualSize?: number;
  status: UploadItemStatus;
  uploadMode?: 'local' | 'remote';
  lifecycleState?: LifecycleState;
  localStagingStatus?: string;
  r2UploadStatus?: string;
  immichSyncStatus?: string;
  thumbnailStatus?: string;
  localCleanupStatus?: string;
  immichAssetId?: string;
  checksumSha256?: string;
  retryCount?: number;
  cleanupEligibleAt?: string;
  error?: string;
  expiresAt: string;
  updatedAt: string;
}

export interface StagingStatsPayload {
  usedBytes: number;
  maxBytes: number;
  freeBytes?: number;
  minFreeBytes?: number;
  pendingFiles: number;
  processingFiles: number;
  cleanupPendingFiles: number;
  retainedFiles?: number;
  failedFiles?: number;
  tempFiles?: number;
  healthy: boolean;
  unhealthyReason?: string;
}

export interface SystemMemoryStats {
  totalBytes: number;
  usedBytes: number;
  availableBytes: number;
  cachedBytes: number;
  swapTotalBytes: number;
  swapUsedBytes: number;
}

export interface ProcessMemoryStats {
  found: boolean;
  pid?: number;
  processCount?: number;
  rssBytes: number;
  swapBytes: number;
  threads: number;
  deltaBytes: number;
}

export interface SelfMemoryStats {
  pid: number;
  rssBytes: number;
  swapBytes: number;
  goHeapAllocBytes: number;
  goHeapInuseBytes: number;
  goSysBytes: number;
  goroutines: number;
  deltaBytes: number;
}

export interface MemorySample {
  ts: number;
  mergerfsRssBytes: number;
  rcloneRssBytes: number;
  photoVaultRssBytes: number;
  systemUsedBytes: number;
}

export interface MemorySnapshot {
  supported: boolean;
  sampledAt: string;
  system: SystemMemoryStats;
  photoVault: SelfMemoryStats;
  mergerfs: ProcessMemoryStats;
  rclone: ProcessMemoryStats;
  history?: MemorySample[];
  windowSeconds?: number;
  leakWarning?: string;
  unavailableMsg?: string;
}

export interface StagingStatusResponse {
  enabled: boolean;
  staging: StagingStatsPayload;
  memory?: MemorySnapshot;
}

export interface MemoryFlushResponse {
  ok: boolean;
  freedGoHeapBytes: number;
  rcloneCacheCleared: boolean;
  rcloneError?: string;
  memory?: MemorySnapshot;
}

export interface StagingFlushResponse {
  ok: boolean;
  removedFiles: number;
  freedBytes: number;
  tempFilesRemoved: number;
  skippedUnverifiedCount: number;
  failedCount: number;
  status?: StagingStatusResponse;
}

export interface StagingVerifyResponse {
  ok: boolean;
  checkedDbItems: number;
  verifiedInR2: number;
  requeuedForR2: number;
  orphansInR2: number;
  orphansOnDisk: number;
  missingLocal: number;
  failedChecks: number;
  status?: StagingStatusResponse;
}

export type BatchStatus = 'pending' | 'partial' | 'completed' | 'failed' | 'deleted';

export interface BatchStatusView {
  batchId: string;
  status: BatchStatus;
  createdAt: string;
  updatedAt: string;
  completedAt?: string;
  items: ItemStatusView[];
}

export interface CompleteBatchResponse {
  batchId: string;
  status: BatchStatus;
  completedCount: number;
  failedCount: number;
  pendingCount: number;
  gallerySyncScheduled: boolean;
  gallerySyncError?: string;
  items: ItemStatusView[];
}

export interface PhotoView {
  photoId: string;
  objectKey: string;
  filename: string;
  size: number;
  etag?: string;
  contentType?: string;
  lastModified: string;
}

export interface ListPhotosResponse {
  photos: PhotoView[];
  folders?: string[];
  folder?: string;
  nextContinuationToken?: string;
  hasMore: boolean;
}

export interface DownloadPhotoResponse {
  photoId: string;
  downloadUrl: string;
  method: string;
  expiresAt: string;
}

export interface DeletePhotoResponse {
  ok: boolean;
  photoId: string;
  gallerySyncScheduled: boolean;
  gallerySyncError?: string;
}

export interface DeleteFolderResponse {
  ok: boolean;
  folder: string;
  deletedCount: number;
  failedCount: number;
  hasMore: boolean;
  gallerySyncScheduled: boolean;
  gallerySyncError?: string;
}

export interface UsageReport {
  totalBytes: number;
  objectCount: number;
  quotaBytes: number;
  remainingBytes: number;
  reservedBytes: number;
  pendingUploadCount?: number;
  cachedAt: string;
}

export interface GalleryStatusSnapshot {
  pending: boolean;
  syncInProgress: boolean;
  pendingReason?: string;
  lastScanRequestedAt?: string;
  lastScanCompletedAt?: string;
  lastError?: string;
  consecutiveFailures: number;
  nextAttemptAt?: string;
}

export interface GalleryScanResponse {
  queued: boolean;
  status: GalleryStatusSnapshot;
}

export interface AppMetaResponse {
  version: string;
  immichPublicUrl?: string;
  maxUploadSizeBytes: number;
  maxBatchSize: number;
  maxStorageBytes: number;
  allowedMimeTypes: string[];
  presignedUrlTtlSeconds: number;
  localStagingEnabled?: boolean;
  localStagingMaxConcurrent?: number;
}
