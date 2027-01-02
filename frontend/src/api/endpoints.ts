import { apiRequest } from './client';
import type {
  AppMetaResponse,
  BatchStatusView,
  CompleteBatchResponse,
  CreateBatchResponse,
  CreateFileRequest,
  DeleteFolderResponse,
  DeletePhotoResponse,
  DownloadPhotoResponse,
  GalleryScanResponse,
  GalleryStatusSnapshot,
  HealthResponse,
  ListPhotosResponse,
  LoginRequest,
  LogoutResponse,
  MemoryFlushResponse,
  PhotoView,
  RefreshBatchResponse,
  SessionResponse,
  StagingFlushResponse,
  StagingStatusResponse,
  StagingVerifyResponse,
  UsageReport,
} from '../types/api';

export const api = {
  // Health
  healthz: () => apiRequest<HealthResponse>('/healthz', { skipAuthCallback: true }),
  readyz: () => apiRequest<HealthResponse>('/readyz', { skipAuthCallback: true }),

  // Authentication
  login: (body: LoginRequest) =>
    apiRequest<SessionResponse>('/api/v1/auth/login', {
      method: 'POST',
      body,
      skipAuthCallback: true,
      skipCsrf: true,
    }),
  session: () =>
    apiRequest<SessionResponse>('/api/v1/auth/session', {
      skipAuthCallback: true,
    }),
  logout: () =>
    apiRequest<LogoutResponse>('/api/v1/auth/logout', {
      method: 'POST',
      skipAuthCallback: true,
    }),

  // Metadata & policy limits
  meta: () => apiRequest<AppMetaResponse>('/api/v1/meta'),

  // Upload batches
  createUploadBatch: (files: CreateFileRequest[], uploadMode?: 'local' | 'remote') =>
    apiRequest<CreateBatchResponse>('/api/v1/uploads/batches', {
      method: 'POST',
      body: uploadMode ? { files, uploadMode } : { files },
    }),
  getUploadBatch: (batchId: string) =>
    apiRequest<BatchStatusView>(`/api/v1/uploads/batches/${encodeURIComponent(batchId)}`),
  completeUploadBatch: (
    batchId: string,
    uploadIds?: string[],
    options?: { deferGallerySync?: boolean },
  ) => {
    const body: { uploadIds?: string[]; deferGallerySync?: boolean } = {};
    if (uploadIds && uploadIds.length > 0) body.uploadIds = uploadIds;
    if (options?.deferGallerySync) body.deferGallerySync = true;
    return apiRequest<CompleteBatchResponse>(
      `/api/v1/uploads/batches/${encodeURIComponent(batchId)}/complete`,
      {
        method: 'POST',
        body,
      },
    );
  },
  refreshUploadBatch: (batchId: string, uploadIds?: string[]) =>
    apiRequest<RefreshBatchResponse>(
      `/api/v1/uploads/batches/${encodeURIComponent(batchId)}/refresh`,
      {
        method: 'POST',
        body: uploadIds && uploadIds.length > 0 ? { uploadIds } : {},
      },
    ),
  deleteUploadBatch: (batchId: string) =>
    apiRequest<{ ok: boolean }>(`/api/v1/uploads/batches/${encodeURIComponent(batchId)}`, {
      method: 'DELETE',
    }),

  // Photos
  listPhotos: (params: {
    limit?: number;
    cursor?: string;
    folder?: string;
    delimiter?: boolean;
    q?: string;
  }) => {
    const sp = new URLSearchParams();
    if (params.limit) sp.set('limit', String(params.limit));
    if (params.cursor) sp.set('cursor', params.cursor);
    if (params.folder) sp.set('folder', params.folder);
    if (params.delimiter) sp.set('delimiter', 'true');
    if (params.q && params.q.trim()) sp.set('q', params.q.trim());
    const qs = sp.toString();
    return apiRequest<ListPhotosResponse>(`/api/v1/photos${qs ? `?${qs}` : ''}`);
  },
  getPhoto: (photoId: string) =>
    apiRequest<PhotoView>(`/api/v1/photos/${encodeURIComponent(photoId)}`),
  getPhotoDownload: (photoId: string) =>
    apiRequest<DownloadPhotoResponse>(`/api/v1/photos/${encodeURIComponent(photoId)}/download`),
  deletePhoto: (photoId: string) =>
    apiRequest<DeletePhotoResponse>(`/api/v1/photos/${encodeURIComponent(photoId)}`, {
      method: 'DELETE',
    }),
  deleteFolder: (folder: string) =>
    apiRequest<DeleteFolderResponse>(`/api/v1/folders?folder=${encodeURIComponent(folder)}`, {
      method: 'DELETE',
    }),

  // Storage & gallery
  getStorageUsage: (refresh = false) =>
    apiRequest<UsageReport>(`/api/v1/storage/usage${refresh ? '?refresh=true' : ''}`),
  getStagingStatus: () =>
    apiRequest<StagingStatusResponse>('/api/v1/storage/staging'),
  flushStaging: () =>
    apiRequest<StagingFlushResponse>('/api/v1/storage/staging/flush', {
      method: 'POST',
    }),
  verifyStaging: () =>
    apiRequest<StagingVerifyResponse>('/api/v1/storage/staging/verify', {
      method: 'POST',
    }),
  flushMemory: (clearRcloneCache = false) =>
    apiRequest<MemoryFlushResponse>('/api/v1/storage/memory/flush', {
      method: 'POST',
      body: { clearRcloneCache },
    }),
  getGalleryStatus: () => apiRequest<GalleryStatusSnapshot>('/api/v1/gallery/status'),
  triggerGalleryScan: () =>
    apiRequest<GalleryScanResponse>('/api/v1/gallery/scan', {
      method: 'POST',
    }),
};
