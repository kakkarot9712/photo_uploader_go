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
  /** Only returned when a native Capacitor client explicitly sends X-Auth-Mode: bearer. */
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
  uploadUrl: string;
  method: string;
  headers: Record<string, string>;
  expiresAt: string;
}

export interface CreateBatchResponse {
  batchId: string;
  files: PresignedFile[];
}

export interface RefreshBatchResponse {
  batchId: string;
  files: PresignedFile[];
}

export type UploadItemStatus = 'pending' | 'completed' | 'failed' | 'expired' | 'deleted';

export interface ItemStatusView {
  uploadId: string;
  objectKey: string;
  photoId?: string;
  originalFilename: string;
  contentType: string;
  declaredSize: number;
  actualSize?: number;
  status: UploadItemStatus;
  error?: string;
  expiresAt: string;
  updatedAt: string;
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
}
