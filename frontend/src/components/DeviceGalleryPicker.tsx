import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  Check,
  Expand,
  Image as ImageIcon,
  Loader2,
  ShieldAlert,
  X,
} from 'lucide-react';
import { Button } from './Button';
import {
  deviceGallery,
  type DeviceAlbum,
  type DevicePhoto,
  type MediaPermissionStatus,
} from '../platform/device-gallery';
import { subscribeBackButton } from '../platform/lifecycle';
import { formatBytes } from '../utils/format';

const PAGE_SIZE = 60;
const GRID_THUMB_SIZE = 256;
const LIGHTBOX_PREVIEW_SIZE = 1280;

interface DeviceGalleryPickerProps {
  open: boolean;
  destinationLabel?: string;
  onClose: () => void;
  onAddFiles: (files: File[]) => void;
}

const LazyGalleryThumb = memo(function LazyGalleryThumb({
  photo,
  selectedOrder,
  onToggle,
  onPreview,
}: {
  photo: DevicePhoto;
  selectedOrder: number | null;
  onToggle: (id: string) => void;
  onPreview: (photo: DevicePhoto) => void;
}) {
  const containerRef = useRef<HTMLDivElement>(null);
  const [thumbUrl, setThumbUrl] = useState<string | null>(photo.thumbUrl ?? null);
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    if (photo.thumbUrl) {
      setThumbUrl(photo.thumbUrl);
      return;
    }
    let active = true;
    let dwellTimer: ReturnType<typeof setTimeout> | null = null;
    const node = containerRef.current;
    if (!node) return;

    const load = () => {
      deviceGallery
        .getThumbnailUrl(photo.id, GRID_THUMB_SIZE)
        .then((url) => {
          if (active) setThumbUrl(url);
        })
        .catch(() => {
          if (active) setFailed(true);
        });
    };

    if (typeof IntersectionObserver === 'undefined') {
      load();
      return () => {
        active = false;
      };
    }

    const observer = new IntersectionObserver(
      (entries) => {
        const visible = entries.some((e) => e.isIntersecting);
        if (visible) {
          // Small dwell avoids decoding tiles the user flicks rapidly past.
          if (!dwellTimer) {
            dwellTimer = setTimeout(() => {
              dwellTimer = null;
              observer.disconnect();
              load();
            }, 40);
          }
        } else if (dwellTimer) {
          clearTimeout(dwellTimer);
          dwellTimer = null;
        }
      },
      { rootMargin: '180px' },
    );
    observer.observe(node);

    return () => {
      active = false;
      if (dwellTimer) clearTimeout(dwellTimer);
      observer.disconnect();
    };
  }, [photo.id, photo.thumbUrl]);

  const isSelected = selectedOrder !== null;

  return (
    <div
      ref={containerRef}
      style={{
        contentVisibility: 'auto',
        containIntrinsicSize: '1px 128px',
        contain: 'layout style paint',
      }}
      className={`relative aspect-square overflow-hidden bg-slate-200 dark:bg-slate-800 ${
        isSelected ? 'ring-2 ring-inset ring-sky-500' : ''
      }`}
    >
      <button
        type="button"
        onClick={() => onToggle(photo.id)}
        aria-pressed={isSelected}
        aria-label={`${isSelected ? 'Deselect' : 'Select'} ${photo.name}`}
        className="block h-full w-full focus:outline-none"
      >
        {thumbUrl && !failed ? (
          <img
            src={thumbUrl}
            alt={photo.name}
            decoding="async"
            loading="lazy"
            onError={() => setFailed(true)}
            className={`h-full w-full object-cover transition-transform duration-100 ${
              isSelected ? 'scale-90 rounded-md' : 'scale-100'
            }`}
          />
        ) : (
          <div className="flex h-full w-full flex-col items-center justify-center gap-1 text-slate-400 dark:text-slate-500">
            <ImageIcon className="h-6 w-6" aria-hidden="true" />
          </div>
        )}
      </button>

      {/* Selection indicator */}
      <span
        className={`pointer-events-none absolute top-1.5 right-1.5 flex h-6 w-6 items-center justify-center rounded-full border text-[11px] font-bold shadow-xs ${
          isSelected
            ? 'border-sky-500 bg-sky-500 text-white'
            : 'border-white/90 bg-slate-900/40 text-transparent'
        }`}
      >
        {isSelected ? selectedOrder : <Check className="h-3.5 w-3.5" aria-hidden="true" />}
      </span>

      {/* Full preview trigger */}
      <button
        type="button"
        aria-label={`Preview ${photo.name}`}
        onClick={(e) => {
          e.stopPropagation();
          onPreview(photo);
        }}
        className="absolute right-1.5 bottom-1.5 flex h-7 w-7 items-center justify-center rounded-full bg-slate-900/60 text-white"
      >
        <Expand className="h-3.5 w-3.5" aria-hidden="true" />
      </button>
    </div>
  );
});

export function DeviceGalleryPicker({
  open,
  destinationLabel,
  onClose,
  onAddFiles,
}: DeviceGalleryPickerProps) {
  const [permission, setPermission] = useState<MediaPermissionStatus | 'checking'>('checking');
  const [albums, setAlbums] = useState<DeviceAlbum[]>([]);
  const [totalCount, setTotalCount] = useState(0);
  const [selectedBucketId, setSelectedBucketId] = useState<string>('');
  const [photos, setPhotos] = useState<DevicePhoto[]>([]);
  const [hasMore, setHasMore] = useState(false);
  const [loading, setLoading] = useState(false);
  const [loadingMore, setLoadingMore] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [selectedIds, setSelectedIds] = useState<string[]>([]);
  const [selectedSizes, setSelectedSizes] = useState<Record<string, number>>({});
  const [previewPhoto, setPreviewPhoto] = useState<DevicePhoto | null>(null);
  const [lightboxUrl, setLightboxUrl] = useState<string | null>(null);
  const [adding, setAdding] = useState(false);
  const photosByIdRef = useRef<Map<string, DevicePhoto>>(new Map());

  const loadAlbums = useCallback(async () => {
    try {
      const res = await deviceGallery.getAlbums();
      setAlbums(res.albums);
      setTotalCount(res.totalCount);
    } catch {
      // Non-fatal; photos grid still loads without album filter counts.
    }
  }, []);

  const loadPhotosPage = useCallback(
    async (bucketId: string, offset: number, append: boolean) => {
      if (append) setLoadingMore(true);
      else setLoading(true);
      setError(null);
      try {
        const res = await deviceGallery.listPhotos({
          bucketId: bucketId || undefined,
          limit: PAGE_SIZE,
          offset,
          thumbSize: GRID_THUMB_SIZE,
        });
        setPhotos((prev) => {
          const next = append ? [...prev, ...res.photos] : res.photos;
          photosByIdRef.current = new Map(next.map((p) => [p.id, p]));
          return next;
        });
        setHasMore(res.hasMore);
      } catch (err) {
        setError(err instanceof Error ? err.message : 'Unable to load device photos.');
      } finally {
        setLoading(false);
        setLoadingMore(false);
      }
    },
    [],
  );

  const initGallery = useCallback(async () => {
    setPermission('checking');
    setError(null);
    try {
      const perm = await deviceGallery.checkPermission();
      setPermission(perm.status);
      if (perm.status === 'granted' || perm.status === 'limited') {
        await Promise.all([loadAlbums(), loadPhotosPage('', 0, false)]);
      }
    } catch (err) {
      setPermission('denied');
      setError(err instanceof Error ? err.message : 'Unable to check photo permissions.');
    }
  }, [loadAlbums, loadPhotosPage]);

  useEffect(() => {
    if (!open) {
      setPreviewPhoto(null);
      setSelectedIds([]);
      setSelectedSizes({});
      setSelectedBucketId('');
      setAdding(false);
      return;
    }
    void initGallery();
  }, [open, initGallery]);

  useEffect(() => {
    if (!open) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        if (previewPhoto) setPreviewPhoto(null);
        else onClose();
      }
    };
    window.addEventListener('keydown', onKeyDown);
    const unsubBack = subscribeBackButton(() => {
      if (previewPhoto) {
        setPreviewPhoto(null);
      } else {
        onClose();
      }
      return true;
    });
    return () => {
      window.removeEventListener('keydown', onKeyDown);
      unsubBack();
    };
  }, [open, onClose, previewPhoto]);

  const handleRequestPermission = async () => {
    setError(null);
    try {
      const perm = await deviceGallery.requestPermission();
      setPermission(perm.status);
      if (perm.status === 'granted' || perm.status === 'limited') {
        await Promise.all([
          loadAlbums(),
          loadPhotosPage(selectedBucketId, 0, false),
        ]);
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Permission request failed.');
    }
  };

  const handleSelectAlbum = (bucketId: string) => {
    setSelectedBucketId(bucketId);
    void loadPhotosPage(bucketId, 0, false);
  };

  useEffect(() => {
    if (!previewPhoto) {
      setLightboxUrl(null);
      return;
    }
    let active = true;
    // Show fast cached/scaled preview immediately; original bytes are still uploaded unmodified.
    setLightboxUrl(previewPhoto.thumbUrl ?? null);
    deviceGallery
      .getThumbnailUrl(previewPhoto.id, LIGHTBOX_PREVIEW_SIZE)
      .then((url) => {
        if (active) setLightboxUrl(url);
      })
      .catch(() => {
        if (active) setLightboxUrl(previewPhoto.previewUrl);
      });
    return () => {
      active = false;
    };
  }, [previewPhoto]);

  const togglePhoto = useCallback((id: string) => {
    const photo = photosByIdRef.current.get(id);
    setSelectedIds((prev) => {
      if (prev.includes(id)) {
        setSelectedSizes((sizes) => {
          const next = { ...sizes };
          delete next[id];
          return next;
        });
        return prev.filter((item) => item !== id);
      }
      if (photo) {
        setSelectedSizes((sizes) => ({ ...sizes, [id]: photo.size }));
      }
      return [...prev, id];
    });
  }, []);

  const handleOpenPreview = useCallback((photo: DevicePhoto) => {
    setPreviewPhoto(photo);
  }, []);

  const selectedOrderMap = useMemo(() => {
    const map = new Map<string, number>();
    selectedIds.forEach((id, idx) => map.set(id, idx + 1));
    return map;
  }, [selectedIds]);

  const selectedBytes = useMemo(
    () => selectedIds.reduce((sum, id) => sum + (selectedSizes[id] ?? 0), 0),
    [selectedIds, selectedSizes],
  );

  const handleConfirm = async () => {
    if (selectedIds.length === 0 || adding) return;
    setAdding(true);
    setError(null);
    try {
      const files = await deviceGallery.loadOriginalFiles(selectedIds);
      if (files.length === 0) {
        setError('Could not read the selected photos.');
        return;
      }
      onAddFiles(files);
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to prepare selected photos.');
    } finally {
      setAdding(false);
    }
  };

  if (!open) return null;

  return (
    <div
      role="dialog"
      aria-modal="true"
      aria-label="Select photos from device gallery"
      className="fixed inset-0 z-50 flex flex-col bg-slate-50 dark:bg-slate-950"
    >
      {/* Top bar */}
      <div className="flex items-center justify-between border-b border-slate-200 bg-white pt-[calc(0.75rem+var(--safe-top))] pr-[calc(1rem+var(--safe-right))] pb-3 pl-[calc(1rem+var(--safe-left))] dark:border-slate-800 dark:bg-slate-900">
        <div className="min-w-0">
          <h2 className="truncate text-base font-semibold text-slate-900 dark:text-slate-100">
            Select Photos
          </h2>
          {destinationLabel && (
            <p className="truncate text-[11px] text-slate-500 dark:text-slate-400">
              Destination: {destinationLabel}
            </p>
          )}
        </div>
        <div className="flex items-center gap-2">
          {photos.length > 0 && selectedIds.length > 0 && (
            <button
              type="button"
              onClick={() => {
                setSelectedIds([]);
                setSelectedSizes({});
              }}
              className="rounded-md px-2 py-1 text-xs font-medium text-slate-600 hover:bg-slate-100 dark:text-slate-300 dark:hover:bg-slate-800"
            >
              Clear
            </button>
          )}
          <button
            type="button"
            aria-label="Close gallery picker"
            onClick={onClose}
            className="flex h-8 w-8 items-center justify-center rounded-lg border border-slate-200 text-slate-600 hover:bg-slate-100 dark:border-slate-700 dark:text-slate-300 dark:hover:bg-slate-800"
          >
            <X className="h-4 w-4" aria-hidden="true" />
          </button>
        </div>
      </div>

      {/* Limited access notice on Android 14+ */}
      {permission === 'limited' && (
        <div className="flex items-center justify-between gap-2 border-b border-amber-200 bg-amber-50 px-4 py-2 text-xs text-amber-900 dark:border-amber-900/60 dark:bg-amber-950/50 dark:text-amber-100">
          <span>Showing selected photos only.</span>
          <button
            type="button"
            onClick={() => void handleRequestPermission()}
            className="shrink-0 font-semibold underline"
          >
            Manage access
          </button>
        </div>
      )}

      {/* Album filter bar */}
      {(permission === 'granted' || permission === 'limited') && albums.length > 0 && (
        <div className="flex gap-1.5 overflow-x-auto border-b border-slate-200 bg-white px-4 py-2.5 dark:border-slate-800 dark:bg-slate-900">
          <button
            type="button"
            onClick={() => handleSelectAlbum('')}
            className={`shrink-0 rounded-full border px-3 py-1 text-xs font-medium transition-colors ${
              selectedBucketId === ''
                ? 'border-sky-500 bg-sky-50 text-sky-700 dark:border-sky-500 dark:bg-sky-950/60 dark:text-sky-300'
                : 'border-slate-200 bg-slate-50 text-slate-700 dark:border-slate-700 dark:bg-slate-800 dark:text-slate-200'
            }`}
          >
            All ({totalCount})
          </button>
          {albums.map((album) => (
            <button
              key={album.id}
              type="button"
              onClick={() => handleSelectAlbum(album.id)}
              className={`shrink-0 rounded-full border px-3 py-1 text-xs font-medium transition-colors ${
                selectedBucketId === album.id
                  ? 'border-sky-500 bg-sky-50 text-sky-700 dark:border-sky-500 dark:bg-sky-950/60 dark:text-sky-300'
                  : 'border-slate-200 bg-slate-50 text-slate-700 dark:border-slate-700 dark:bg-slate-800 dark:text-slate-200'
              }`}
            >
              {album.name} ({album.count})
            </button>
          ))}
        </div>
      )}

      {/* Body */}
      <div className="flex-1 overflow-y-auto pr-[var(--safe-right)] pl-[var(--safe-left)]">
        {error && (
          <div className="mx-4 mt-3 rounded-lg border border-rose-200 bg-rose-50 px-3 py-2 text-xs text-rose-800 dark:border-rose-900 dark:bg-rose-950/60 dark:text-rose-200">
            {error}
          </div>
        )}

        {permission === 'checking' ? (
          <div className="flex h-full flex-col items-center justify-center gap-2 text-sm text-slate-500">
            <Loader2 className="h-6 w-6 animate-spin text-sky-500" aria-hidden="true" />
            <span>Opening gallery…</span>
          </div>
        ) : permission === 'denied' ? (
          <div className="flex h-full flex-col items-center justify-center px-6 text-center">
            <div className="mb-3 flex h-12 w-12 items-center justify-center rounded-full bg-amber-100 text-amber-700 dark:bg-amber-950 dark:text-amber-300">
              <ShieldAlert className="h-6 w-6" aria-hidden="true" />
            </div>
            <h3 className="text-base font-semibold text-slate-900 dark:text-slate-100">
              Photo access needed
            </h3>
            <p className="mt-1 max-w-xs text-xs text-slate-500 dark:text-slate-400">
              Allow Photo Vault to view your device photos so you can preview and select originals
              directly inside the app.
            </p>
            <Button className="mt-5" onClick={() => void handleRequestPermission()}>
              Grant photo access
            </Button>
          </div>
        ) : loading ? (
          <div className="flex h-64 flex-col items-center justify-center gap-2 text-sm text-slate-500">
            <Loader2 className="h-6 w-6 animate-spin text-sky-500" aria-hidden="true" />
            <span>Loading photos…</span>
          </div>
        ) : photos.length === 0 ? (
          <div className="flex h-64 flex-col items-center justify-center px-6 text-center text-sm text-slate-500 dark:text-slate-400">
            No photos found in this album.
          </div>
        ) : (
          <>
            <div className="grid grid-cols-3 gap-0.5 sm:grid-cols-4 md:grid-cols-5">
              {photos.map((photo) => (
                <LazyGalleryThumb
                  key={photo.id}
                  photo={photo}
                  selectedOrder={selectedOrderMap.get(photo.id) ?? null}
                  onToggle={togglePhoto}
                  onPreview={handleOpenPreview}
                />
              ))}
            </div>
            {hasMore && (
              <div className="flex justify-center py-5">
                <Button
                  size="sm"
                  variant="secondary"
                  disabled={loadingMore}
                  onClick={() => void loadPhotosPage(selectedBucketId, photos.length, true)}
                >
                  {loadingMore ? (
                    <>
                      <Loader2 className="h-3.5 w-3.5 animate-spin" aria-hidden="true" />
                      Loading…
                    </>
                  ) : (
                    'Load more photos'
                  )}
                </Button>
              </div>
            )}
          </>
        )}
      </div>

      {/* Bottom selection bar */}
      <div className="flex items-center justify-between gap-3 border-t border-slate-200 bg-white pt-3 pr-[calc(1rem+var(--safe-right))] pb-[calc(0.75rem+var(--safe-bottom))] pl-[calc(1rem+var(--safe-left))] dark:border-slate-800 dark:bg-slate-900">
        <div className="min-w-0">
          <p className="truncate text-sm font-semibold text-slate-900 dark:text-slate-100">
            {selectedIds.length === 0
              ? 'Tap photos to select'
              : `${selectedIds.length} selected`}
          </p>
          {selectedIds.length > 0 && (
            <p className="truncate text-[11px] text-slate-500 dark:text-slate-400">
              {selectedBytes > 0 ? `${formatBytes(selectedBytes)} • ` : ''}Originals preserved
            </p>
          )}
        </div>
        <Button
          disabled={selectedIds.length === 0 || adding}
          onClick={() => void handleConfirm()}
        >
          {adding ? (
            <>
              <Loader2 className="h-4 w-4 animate-spin" aria-hidden="true" />
              Preparing…
            </>
          ) : (
            `Add ${selectedIds.length > 0 ? selectedIds.length : ''} photo${selectedIds.length === 1 ? '' : 's'}`.replace('  ', ' ')
          )}
        </Button>
      </div>

      {/* Full-size preview lightbox */}
      {previewPhoto && (
        <div
          role="dialog"
          aria-modal="true"
          aria-label={`Preview ${previewPhoto.name}`}
          className="fixed inset-0 z-[60] flex flex-col bg-black/95 text-white"
        >
          <div className="flex items-center justify-between pt-[calc(0.75rem+var(--safe-top))] pr-[calc(1rem+var(--safe-right))] pb-3 pl-[calc(1rem+var(--safe-left))]">
            <div className="min-w-0">
              <p className="truncate text-sm font-medium">{previewPhoto.name}</p>
              <p className="truncate text-[11px] text-slate-300">
                {formatBytes(previewPhoto.size)}
                {previewPhoto.width > 0 && previewPhoto.height > 0
                  ? ` • ${previewPhoto.width}×${previewPhoto.height}`
                  : ''}
                {previewPhoto.bucketName ? ` • ${previewPhoto.bucketName}` : ''}
              </p>
            </div>
            <button
              type="button"
              aria-label="Close preview"
              onClick={() => setPreviewPhoto(null)}
              className="flex h-9 w-9 shrink-0 items-center justify-center rounded-full bg-white/10 hover:bg-white/20"
            >
              <X className="h-5 w-5" aria-hidden="true" />
            </button>
          </div>
          <div className="flex flex-1 items-center justify-center overflow-hidden p-4">
            <img
              src={lightboxUrl ?? previewPhoto.previewUrl}
              alt={previewPhoto.name}
              className="max-h-full max-w-full object-contain"
            />
          </div>
          <div className="flex items-center justify-center border-t border-white/10 pt-3 pr-[calc(1rem+var(--safe-right))] pb-[calc(0.75rem+var(--safe-bottom))] pl-[calc(1rem+var(--safe-left))]">
            <Button
              variant={selectedOrderMap.has(previewPhoto.id) ? 'secondary' : 'primary'}
              onClick={() => togglePhoto(previewPhoto.id)}
            >
              <Check className="h-4 w-4" aria-hidden="true" />
              {selectedOrderMap.has(previewPhoto.id) ? 'Selected — tap to remove' : 'Select photo'}
            </Button>
          </div>
        </div>
      )}
    </div>
  );
}
