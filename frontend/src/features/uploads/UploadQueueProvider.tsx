import {
  createContext,
  useCallback,
  useContext,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { buildApiUrl, getCsrfToken } from '../../api/client';
import { api } from '../../api/endpoints';
import { useToast } from '../../hooks/useToast';
import { loadSessionToken } from '../../platform/auth-storage';
import type { AppMetaResponse, PresignedFile } from '../../types/api';
import {
  extractRelativeFolder,
  joinFolderPrefixes,
  normalizeFolderPrefix,
  type PickedFile,
} from '../../platform/file-picker';
import {
  DEFAULT_MAX_BATCH_SIZE,
  validatePhotoFile,
} from '../../utils/upload-policy';
import {
  isPresignedExpired,
  putFileToLocalStaging,
  putFileToPresignedUrl,
  runWithConcurrency,
  UploadCancelledError,
  UploadHttpError,
} from './uploadEngine';

export type QueueItemState =
  | 'queued'
  | 'preparing'
  | 'uploading'
  | 'verifying'
  | 'completed'
  | 'failed'
  | 'cancelled';

export interface UploadQueueItem {
  id: string;
  file: File;
  folder?: string;
  /** Relative subfolder derived from a directory upload/drop (excluding destination prefix). */
  relativeFolder?: string;
  /** True when the user explicitly assigned a per-photo album/prefix override. */
  hasCustomFolder?: boolean;
  contentType: string;
  size: number;
  state: QueueItemState;
  loaded: number;
  speedBps: number;
  error?: string;
  batchId?: string;
  uploadId?: string;
  uploadMode?: 'local' | 'remote';
  presigned?: PresignedFile;
  photoId?: string;
}

interface UploadQueueContextValue {
  items: UploadQueueItem[];
  isRunning: boolean;
  overallProgress: number;
  totalBytes: number;
  uploadedBytes: number;
  aggregateSpeedBps: number;
  etaSeconds: number | null;
  counts: {
    total: number;
    queued: number;
    active: number;
    completed: number;
    failed: number;
    cancelled: number;
  };
  enqueueFiles: (
    files: Array<File | PickedFile>,
    meta?: AppMetaResponse | null,
    targetFolder?: string,
  ) => void;
  applyTargetFolderToQueued: (targetFolder: string) => void;
  setItemFolder: (id: string, folder: string) => { value: string; error?: string };
  resetItemFolder: (id: string, defaultTargetFolder: string) => void;
  startUploads: (concurrency: number, meta?: AppMetaResponse | null) => Promise<void>;
  cancelItem: (id: string) => void;
  cancelAll: () => void;
  retryItem: (id: string, concurrency: number, meta?: AppMetaResponse | null) => Promise<void>;
  retryFailed: (concurrency: number, meta?: AppMetaResponse | null) => Promise<void>;
  removeItem: (id: string) => void;
  clearCompleted: () => void;
  clearAll: () => void;
}

const UploadQueueContext = createContext<UploadQueueContextValue | null>(null);

const DEFAULT_LOCAL_STAGING_CONCURRENCY = 2;
const MAX_LOCAL_STAGING_429_RETRIES = 6;

function resolveEffectiveConcurrency(
  requested: number,
  useLocalStaging: boolean,
  meta?: AppMetaResponse | null,
): number {
  const safeRequested = Math.max(1, Math.floor(requested));
  if (!useLocalStaging) return safeRequested;
  const serverCap =
    meta?.localStagingMaxConcurrent && meta.localStagingMaxConcurrent > 0
      ? Math.floor(meta.localStagingMaxConcurrent)
      : DEFAULT_LOCAL_STAGING_CONCURRENCY;
  return Math.max(1, Math.min(safeRequested, serverCap));
}

function sleepAbortable(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise<void>((resolve, reject) => {
    if (signal?.aborted) {
      reject(new UploadCancelledError());
      return;
    }
    const timer = setTimeout(() => {
      signal?.removeEventListener('abort', onAbort);
      resolve();
    }, ms);
    const onAbort = () => {
      clearTimeout(timer);
      reject(new UploadCancelledError());
    };
    signal?.addEventListener('abort', onAbort, { once: true });
  });
}

function makeLocalId(): string {
  return `${Date.now()}-${Math.random().toString(36).slice(2, 9)}`;
}

export function UploadQueueProvider({ children }: { children: ReactNode }) {
  const queryClient = useQueryClient();
  const { showToast } = useToast();
  const [items, setItems] = useState<UploadQueueItem[]>([]);
  const [isRunning, setIsRunning] = useState(false);

  const itemsRef = useRef<UploadQueueItem[]>([]);
  const lastMetaRef = useRef<AppMetaResponse | null>(null);
  const abortControllersRef = useRef<Map<string, AbortController>>(new Map());
  const cancelledAllRef = useRef(false);
  const progressSamplesRef = useRef<Map<string, { loaded: number; time: number; speed: number }>>(
    new Map(),
  );

  const updateItems = useCallback(
    (updater: (prev: UploadQueueItem[]) => UploadQueueItem[]) => {
      setItems((prev) => {
        const next = updater(prev);
        itemsRef.current = next;
        return next;
      });
    },
    [],
  );

  const patchItem = useCallback(
    (id: string, patch: Partial<UploadQueueItem>) => {
      updateItems((prev) => prev.map((it) => (it.id === id ? { ...it, ...patch } : it)));
    },
    [updateItems],
  );

  const enqueueFiles = useCallback(
    (files: Array<File | PickedFile>, meta?: AppMetaResponse | null, targetFolder?: string) => {
      if (meta !== undefined) {
        lastMetaRef.current = meta;
      }
      const baseNorm = normalizeFolderPrefix(targetFolder);
      if (baseNorm.error) {
        showToast(baseNorm.error, 'error');
        return;
      }
      const additions: UploadQueueItem[] = files.map((entry) => {
        const isPicked = !(entry instanceof File);
        const file = isPicked ? entry.file : entry;
        const rawRel = isPicked ? entry.folder : extractRelativeFolder(file);
        const relNorm = normalizeFolderPrefix(rawRel);
        const resolvedFolder = relNorm.error ? '' : joinFolderPrefixes(baseNorm.value, relNorm.value);
        const validation = validatePhotoFile(file, meta);
        const error = relNorm.error ?? (validation.valid ? undefined : validation.error);
        return {
          id: makeLocalId(),
          file,
          folder: resolvedFolder || undefined,
          relativeFolder: relNorm.error ? undefined : relNorm.value || undefined,
          contentType: validation.contentType,
          size: file.size,
          state: error ? 'failed' : 'queued',
          loaded: 0,
          speedBps: 0,
          error,
        };
      });
      updateItems((prev) => [...prev, ...additions]);
      const invalidCount = additions.filter((a) => a.state === 'failed').length;
      if (invalidCount > 0) {
        showToast(
          `${invalidCount} file${invalidCount === 1 ? '' : 's'} failed validation and will be skipped.`,
          'warning',
        );
      }
    },
    [showToast, updateItems],
  );

  const applyTargetFolderToQueued = useCallback(
    (targetFolder: string) => {
      const baseNorm = normalizeFolderPrefix(targetFolder);
      if (baseNorm.error) {
        return;
      }
      updateItems((prev) => {
        let changed = false;
        const next = prev.map((it) => {
          if (it.state !== 'queued' || it.hasCustomFolder) return it;
          const resolved = joinFolderPrefixes(baseNorm.value, it.relativeFolder) || undefined;
          if (it.folder === resolved) return it;
          changed = true;
          return { ...it, folder: resolved };
        });
        return changed ? next : prev;
      });
    },
    [updateItems],
  );

  const setItemFolder = useCallback(
    (id: string, folder: string) => {
      const norm = normalizeFolderPrefix(folder);
      if (norm.error) {
        return norm;
      }
      patchItem(id, {
        folder: norm.value || undefined,
        hasCustomFolder: true,
      });
      return norm;
    },
    [patchItem],
  );

  const resetItemFolder = useCallback(
    (id: string, defaultTargetFolder: string) => {
      const baseNorm = normalizeFolderPrefix(defaultTargetFolder);
      updateItems((prev) =>
        prev.map((it) => {
          if (it.id !== id) return it;
          const resolved = baseNorm.error
            ? it.relativeFolder
            : joinFolderPrefixes(baseNorm.value, it.relativeFolder) || undefined;
          return { ...it, folder: resolved, hasCustomFolder: false };
        }),
      );
    },
    [updateItems],
  );

  const uploadSingleWithRefresh = useCallback(
    async (
      itemId: string,
      initialBatchId: string,
      initialPresigned: PresignedFile,
      batchMode?: 'local' | 'remote',
    ): Promise<'failed' | 'staged' | 'remote_uploaded'> => {
      const snapshot = itemsRef.current.find((i) => i.id === itemId);
      if (!snapshot) return 'failed';

      let presigned = initialPresigned;
      const isLocal =
        batchMode === 'local' || presigned.uploadMode === 'local';
      const controller = new AbortController();
      abortControllersRef.current.set(itemId, controller);

      progressSamplesRef.current.set(itemId, { loaded: 0, time: Date.now(), speed: 0 });
      patchItem(itemId, {
        state: 'uploading',
        loaded: 0,
        speedBps: 0,
        error: undefined,
        batchId: initialBatchId,
        uploadId: presigned.uploadId,
        uploadMode: isLocal ? 'local' : 'remote',
        presigned,
      });

      const handleProgress = (loaded: number) => {
        const now = Date.now();
        const prev = progressSamplesRef.current.get(itemId);
        let speed = prev?.speed ?? 0;
        if (prev) {
          const dt = (now - prev.time) / 1000;
          if (dt >= 0.2) {
            const inst = Math.max(0, (loaded - prev.loaded) / dt);
            speed = prev.speed > 0 ? prev.speed * 0.65 + inst * 0.35 : inst;
            progressSamplesRef.current.set(itemId, { loaded, time: now, speed });
          }
        }
        patchItem(itemId, { loaded, speedBps: speed });
      };

      try {
        if (isLocal) {
          if (!presigned.localUploadUrl) {
            patchItem(itemId, {
              state: 'failed',
              speedBps: 0,
              error: 'Local staging upload URL missing from server response.',
            });
            return 'failed';
          }
          const token = await loadSessionToken();
          const csrfToken = getCsrfToken();
          const targetUrl = buildApiUrl(presigned.localUploadUrl);
          for (let attempt = 0; ; attempt++) {
            try {
              await putFileToLocalStaging(snapshot.file, targetUrl, snapshot.contentType, {
                token,
                csrfToken,
                signal: controller.signal,
                onProgress: handleProgress,
              });
              break;
            } catch (err) {
              if (
                err instanceof UploadHttpError &&
                err.status === 429 &&
                attempt < MAX_LOCAL_STAGING_429_RETRIES &&
                !controller.signal.aborted
              ) {
                patchItem(itemId, { loaded: 0, speedBps: 0, error: undefined });
                const waitMs = Math.min(10_000, (err.retryAfterMs ?? 2000) + attempt * 500);
                await sleepAbortable(waitMs, controller.signal);
                continue;
              }
              throw err;
            }
          }
          patchItem(itemId, {
            state: 'completed',
            loaded: snapshot.size,
            speedBps: 0,
            error: undefined,
          });
          return 'staged';
        }

        if (isPresignedExpired(presigned.expiresAt)) {
          const refreshed = await api.refreshUploadBatch(initialBatchId, [presigned.uploadId]);
          if (refreshed.files[0]) {
            presigned = refreshed.files[0];
            patchItem(itemId, { presigned });
          }
        }

        await putFileToPresignedUrl(snapshot.file, presigned, {
          signal: controller.signal,
          onProgress: handleProgress,
        });
        return 'remote_uploaded';
      } catch (err) {
        if (err instanceof UploadCancelledError || controller.signal.aborted) {
          patchItem(itemId, { state: 'cancelled', speedBps: 0, error: 'Cancelled' });
          return 'failed';
        }
        // Automatically refresh an expired presigned URL once and retry transparently (remote mode only).
        if (!isLocal && err instanceof UploadHttpError && err.isExpired) {
          try {
            const refreshed = await api.refreshUploadBatch(initialBatchId, [presigned.uploadId]);
            const nextPresigned = refreshed.files[0];
            if (nextPresigned) {
              patchItem(itemId, { presigned: nextPresigned, loaded: 0, speedBps: 0 });
              await putFileToPresignedUrl(snapshot.file, nextPresigned, {
                signal: controller.signal,
                onProgress: handleProgress,
              });
              return 'remote_uploaded';
            }
          } catch (retryErr) {
            const msg =
              retryErr instanceof Error ? retryErr.message : 'Failed after refreshing upload URL.';
            patchItem(itemId, { state: 'failed', speedBps: 0, error: msg });
            return 'failed';
          }
        }
        const msg = err instanceof Error ? err.message : 'Upload failed.';
        patchItem(itemId, { state: 'failed', speedBps: 0, error: msg });
        return 'failed';
      } finally {
        abortControllersRef.current.delete(itemId);
        progressSamplesRef.current.delete(itemId);
      }
    },
    [patchItem],
  );

  const verifyUploadedChunk = useCallback(
    async (
      batchId: string,
      uploadedMap: Map<string, string>,
      deferGallerySync = false,
    ): Promise<boolean> => {
      if (uploadedMap.size === 0) return false;
      const uploadIds = Array.from(uploadedMap.keys());
      for (const localId of uploadedMap.values()) {
        patchItem(localId, { state: 'verifying', speedBps: 0 });
      }
      try {
        const res = await api.completeUploadBatch(
          batchId,
          uploadIds,
          deferGallerySync ? { deferGallerySync: true } : undefined,
        );
        let anyCompleted = false;
        for (const serverItem of res.items) {
          const localId = uploadedMap.get(serverItem.uploadId);
          if (!localId) continue;
          if (serverItem.status === 'completed') {
            anyCompleted = true;
            patchItem(localId, {
              state: 'completed',
              photoId: serverItem.photoId,
              error: undefined,
            });
          } else if (uploadIds.includes(serverItem.uploadId)) {
            patchItem(localId, {
              state: 'failed',
              error: serverItem.error || `Verification returned status "${serverItem.status}".`,
            });
          }
        }
        if (res.gallerySyncError) {
          showToast(
            'Photos saved to R2, but gallery refresh could not be scheduled yet.',
            'warning',
          );
        }
        return anyCompleted;
      } catch (err) {
        const msg =
          err instanceof Error ? err.message : 'Server verification failed. Retry to confirm.';
        for (const localId of uploadedMap.values()) {
          patchItem(localId, { state: 'failed', error: msg });
        }
        return false;
      }
    },
    [patchItem, showToast],
  );

  const startUploads = useCallback(
    async (concurrency: number, meta?: AppMetaResponse | null) => {
      if (isRunning) return;
      const queue = itemsRef.current.filter((it) => it.state === 'queued');
      if (queue.length === 0) return;

      if (meta !== undefined) {
        lastMetaRef.current = meta;
      }
      const effectiveMeta = meta ?? lastMetaRef.current;
      const useLocalStaging = effectiveMeta?.localStagingEnabled === true;

      cancelledAllRef.current = false;
      setIsRunning(true);
      const maxBatchSize = Math.max(1, effectiveMeta?.maxBatchSize ?? DEFAULT_MAX_BATCH_SIZE);
      let refreshQueries = false;
      let deferredRemoteSync = false;

      try {
        for (let offset = 0; offset < queue.length; offset += maxBatchSize) {
          if (cancelledAllRef.current) break;
          const chunk = queue.slice(offset, offset + maxBatchSize);
          const isFinalChunk = offset + maxBatchSize >= queue.length;

          for (const it of chunk) {
            patchItem(it.id, { state: 'preparing', error: undefined });
          }

          let batchResp;
          try {
            batchResp = await api.createUploadBatch(
              chunk.map((it) => ({
                filename: it.file.name,
                contentType: it.contentType,
                size: it.size,
                ...(it.folder ? { folder: it.folder } : {}),
              })),
              useLocalStaging ? 'local' : undefined,
            );
          } catch (err) {
            const msg = err instanceof Error ? err.message : 'Failed to create upload batch.';
            for (const it of chunk) {
              patchItem(it.id, { state: 'failed', error: msg });
            }
            showToast(msg, 'error');
            continue;
          }

          const batchMode = batchResp.uploadMode ?? (useLocalStaging ? 'local' : 'remote');
          const effectiveConcurrency = resolveEffectiveConcurrency(
            concurrency,
            batchMode === 'local',
            effectiveMeta,
          );
          const paired = chunk.map((it, idx) => ({
            localItem: it,
            presigned: batchResp.files[idx],
          }));

          const uploadedMap = new Map<string, string>();
          let skippedDupes = 0;

          await runWithConcurrency(paired, effectiveConcurrency, async ({ localItem, presigned }) => {
            if (cancelledAllRef.current) {
              patchItem(localItem.id, { state: 'cancelled', error: 'Cancelled' });
              return;
            }
            if (presigned?.skipped) {
              skippedDupes += 1;
              patchItem(localItem.id, {
                state: 'completed',
                progress: 100,
                uploadedBytes: localItem.size,
                objectKey: presigned.objectKey,
                error: undefined,
              });
              return;
            }
            const outcome = await uploadSingleWithRefresh(
              localItem.id,
              batchResp.batchId,
              presigned,
              batchMode,
            );
            if (outcome === 'remote_uploaded') {
              uploadedMap.set(presigned.uploadId, localItem.id);
            } else if (outcome === 'staged') {
              refreshQueries = true;
            }
          });

          if (skippedDupes > 0) {
            showToast(
              `Skipped ${skippedDupes} duplicate file${skippedDupes === 1 ? '' : 's'} already uploaded.`,
              'info',
            );
          }

          if (uploadedMap.size > 0 && batchResp.batchId) {
            await verifyUploadedChunk(batchResp.batchId, uploadedMap, false);
            refreshQueries = true;
          }
        }

        if (refreshQueries) {
          await Promise.all([
            queryClient.invalidateQueries({ queryKey: ['storage-usage'] }),
            queryClient.invalidateQueries({ queryKey: ['staging-status'] }),
            queryClient.invalidateQueries({ queryKey: ['gallery-status'] }),
            queryClient.invalidateQueries({ queryKey: ['photos'] }),
            queryClient.invalidateQueries({ queryKey: ['photo-folders'] }),
          ]);
        }
      } finally {
        setIsRunning(false);
      }
    },
    [isRunning, patchItem, queryClient, showToast, uploadSingleWithRefresh, verifyUploadedChunk],
  );

  const retryItemsList = useCallback(
    async (targetIds: string[], concurrency: number, meta?: AppMetaResponse | null) => {
      if (isRunning || targetIds.length === 0) return;
      if (meta !== undefined) {
        lastMetaRef.current = meta;
      }
      const effectiveMeta = meta ?? lastMetaRef.current;
      const useLocalStaging = effectiveMeta?.localStagingEnabled === true;

      cancelledAllRef.current = false;
      setIsRunning(true);
      let refreshQueries = false;

      try {
        // Items that already belong to a server batch can retry directly:
        // local-mode items re-PUT to localUploadUrl; remote-mode items refresh presigned URLs.
        const localWithBatch: UploadQueueItem[] = [];
        const remoteWithBatch = new Map<string, UploadQueueItem[]>();
        const withoutBatch: UploadQueueItem[] = [];

        for (const id of targetIds) {
          const item = itemsRef.current.find((i) => i.id === id);
          if (!item) continue;
          if (item.batchId && item.uploadId) {
            if (item.uploadMode === 'local' && item.presigned?.localUploadUrl) {
              localWithBatch.push(item);
            } else if (item.uploadMode !== 'local') {
              const list = remoteWithBatch.get(item.batchId) ?? [];
              list.push(item);
              remoteWithBatch.set(item.batchId, list);
            } else {
              withoutBatch.push(item);
            }
          } else {
            withoutBatch.push(item);
          }
        }

        if (localWithBatch.length > 0 && !cancelledAllRef.current) {
          const localConcurrency = resolveEffectiveConcurrency(concurrency, true, effectiveMeta);
          await runWithConcurrency(localWithBatch, localConcurrency, async (item) => {
            if (cancelledAllRef.current) {
              patchItem(item.id, { state: 'cancelled', error: 'Cancelled' });
              return;
            }
            const outcome = await uploadSingleWithRefresh(
              item.id,
              item.batchId!,
              item.presigned!,
              'local',
            );
            if (outcome === 'staged') {
              refreshQueries = true;
            }
          });
        }

        for (const [batchId, group] of remoteWithBatch.entries()) {
          if (cancelledAllRef.current) break;
          let refreshedMap = new Map<string, PresignedFile>();
          try {
            const refreshed = await api.refreshUploadBatch(
              batchId,
              group.map((g) => g.uploadId!).filter(Boolean),
            );
            refreshedMap = new Map(refreshed.files.map((f) => [f.uploadId, f]));
          } catch (err) {
            // Fall back to creating a new batch for items if the old batch can no longer be refreshed.
            withoutBatch.push(...group);
            void err;
            continue;
          }

          const uploadedMap = new Map<string, string>();
          await runWithConcurrency(group, concurrency, async (item) => {
            const presigned = refreshedMap.get(item.uploadId!) ?? item.presigned;
            if (!presigned) {
              patchItem(item.id, { state: 'failed', error: 'Unable to refresh upload URL.' });
              return;
            }
            const outcome = await uploadSingleWithRefresh(item.id, batchId, presigned, 'remote');
            if (outcome === 'remote_uploaded') {
              uploadedMap.set(presigned.uploadId, item.id);
            }
          });
          if (uploadedMap.size > 0) {
            await verifyUploadedChunk(batchId, uploadedMap);
            refreshQueries = true;
          }
        }

        // Re-create a new batch for items that failed before batch creation (or unrefreshable items).
        const validNew = withoutBatch.filter((it) => validatePhotoFile(it.file, effectiveMeta).valid);
        if (validNew.length > 0 && !cancelledAllRef.current) {
          for (const it of validNew) {
            patchItem(it.id, { state: 'preparing', error: undefined });
          }
          try {
            const batchResp = await api.createUploadBatch(
              validNew.map((it) => ({
                filename: it.file.name,
                contentType: it.contentType,
                size: it.size,
                ...(it.folder ? { folder: it.folder } : {}),
              })),
              useLocalStaging ? 'local' : undefined,
            );
            const batchMode = batchResp.uploadMode ?? (useLocalStaging ? 'local' : 'remote');
            const effectiveConcurrency = resolveEffectiveConcurrency(
              concurrency,
              batchMode === 'local',
              effectiveMeta,
            );
            const uploadedMap = new Map<string, string>();
            await runWithConcurrency(
              validNew.map((it, idx) => ({ localItem: it, presigned: batchResp.files[idx] })),
              effectiveConcurrency,
              async ({ localItem, presigned }) => {
                if (presigned?.skipped) {
                  patchItem(localItem.id, {
                    state: 'completed',
                    progress: 100,
                    uploadedBytes: localItem.size,
                    objectKey: presigned.objectKey,
                    error: undefined,
                  });
                  return;
                }
                const outcome = await uploadSingleWithRefresh(
                  localItem.id,
                  batchResp.batchId,
                  presigned,
                  batchMode,
                );
                if (outcome === 'remote_uploaded') {
                  uploadedMap.set(presigned.uploadId, localItem.id);
                } else if (outcome === 'staged') {
                  refreshQueries = true;
                }
              },
            );
            if (uploadedMap.size > 0 && batchResp.batchId) {
              await verifyUploadedChunk(batchResp.batchId, uploadedMap);
              refreshQueries = true;
            }
          } catch (err) {
            const msg = err instanceof Error ? err.message : 'Retry failed.';
            for (const it of validNew) {
              patchItem(it.id, { state: 'failed', error: msg });
            }
          }
        }

        if (refreshQueries) {
          await Promise.all([
            queryClient.invalidateQueries({ queryKey: ['storage-usage'] }),
            queryClient.invalidateQueries({ queryKey: ['staging-status'] }),
            queryClient.invalidateQueries({ queryKey: ['gallery-status'] }),
            queryClient.invalidateQueries({ queryKey: ['photos'] }),
            queryClient.invalidateQueries({ queryKey: ['photo-folders'] }),
          ]);
        }
      } finally {
        setIsRunning(false);
      }
    },
    [isRunning, patchItem, queryClient, uploadSingleWithRefresh, verifyUploadedChunk],
  );

  const retryItem = useCallback(
    async (id: string, concurrency: number, meta?: AppMetaResponse | null) => {
      await retryItemsList([id], concurrency, meta);
    },
    [retryItemsList],
  );

  const retryFailed = useCallback(
    async (concurrency: number, meta?: AppMetaResponse | null) => {
      const failedIds = itemsRef.current
        .filter((it) => it.state === 'failed' || it.state === 'cancelled')
        .map((it) => it.id);
      await retryItemsList(failedIds, concurrency, meta);
    },
    [retryItemsList],
  );

  const cancelItem = useCallback(
    (id: string) => {
      const controller = abortControllersRef.current.get(id);
      if (controller) {
        controller.abort();
        return;
      }
      patchItem(id, { state: 'cancelled', speedBps: 0, error: 'Cancelled' });
    },
    [patchItem],
  );

  const cancelAll = useCallback(() => {
    cancelledAllRef.current = true;
    for (const controller of abortControllersRef.current.values()) {
      controller.abort();
    }
    updateItems((prev) =>
      prev.map((it) =>
        it.state === 'queued' || it.state === 'preparing' || it.state === 'uploading'
          ? { ...it, state: 'cancelled', speedBps: 0, error: 'Cancelled' }
          : it,
      ),
    );
  }, [updateItems]);

  const removeItem = useCallback(
    (id: string) => {
      abortControllersRef.current.get(id)?.abort();
      updateItems((prev) => prev.filter((it) => it.id !== id));
    },
    [updateItems],
  );

  const clearCompleted = useCallback(() => {
    updateItems((prev) => prev.filter((it) => it.state !== 'completed'));
  }, [updateItems]);

  const clearAll = useCallback(() => {
    if (isRunning) return;
    updateItems(() => []);
  }, [isRunning, updateItems]);

  const stats = useMemo(() => {
    let totalBytes = 0;
    let uploadedBytes = 0;
    let aggregateSpeedBps = 0;
    let queued = 0;
    let active = 0;
    let completed = 0;
    let failed = 0;
    let cancelled = 0;

    for (const it of items) {
      totalBytes += it.size;
      if (it.state === 'completed') {
        uploadedBytes += it.size;
        completed++;
      } else if (it.state === 'uploading' || it.state === 'verifying' || it.state === 'preparing') {
        uploadedBytes += it.state === 'verifying' ? it.size : it.loaded;
        aggregateSpeedBps += it.speedBps;
        active++;
      } else if (it.state === 'queued') {
        queued++;
      } else if (it.state === 'failed') {
        failed++;
      } else if (it.state === 'cancelled') {
        cancelled++;
      }
    }

    const overallProgress =
      totalBytes > 0 ? Math.min(100, Math.round((uploadedBytes / totalBytes) * 100)) : 0;
    const remainingBytes = Math.max(0, totalBytes - uploadedBytes);
    const etaSeconds =
      aggregateSpeedBps > 0 && (active > 0 || queued > 0)
        ? remainingBytes / aggregateSpeedBps
        : null;

    return {
      totalBytes,
      uploadedBytes,
      aggregateSpeedBps,
      overallProgress,
      etaSeconds,
      counts: {
        total: items.length,
        queued,
        active,
        completed,
        failed,
        cancelled,
      },
    };
  }, [items]);

  const value = useMemo<UploadQueueContextValue>(
    () => ({
      items,
      isRunning,
      ...stats,
      enqueueFiles,
      applyTargetFolderToQueued,
      setItemFolder,
      resetItemFolder,
      startUploads,
      cancelItem,
      cancelAll,
      retryItem,
      retryFailed,
      removeItem,
      clearCompleted,
      clearAll,
    }),
    [
      items,
      isRunning,
      stats,
      enqueueFiles,
      applyTargetFolderToQueued,
      setItemFolder,
      resetItemFolder,
      startUploads,
      cancelItem,
      cancelAll,
      retryItem,
      retryFailed,
      removeItem,
      clearCompleted,
      clearAll,
    ],
  );

  return <UploadQueueContext.Provider value={value}>{children}</UploadQueueContext.Provider>;
}

export function useUploadQueue(): UploadQueueContextValue {
  const ctx = useContext(UploadQueueContext);
  if (!ctx) {
    throw new Error('useUploadQueue must be used inside UploadQueueProvider');
  }
  return ctx;
}
