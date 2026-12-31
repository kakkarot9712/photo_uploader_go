import { useEffect, useMemo, useRef, useState, type DragEvent, type FormEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import {
  CheckCircle2,
  ChevronRight,
  Folder,
  FolderOpen,
  FolderPlus,
  Image as ImageIcon,
  LayoutGrid,
  List,
  RefreshCw,
  RotateCcw,
  Trash2,
  UploadCloud,
  X,
  XCircle,
} from 'lucide-react';
import { api } from '../api/endpoints';
import { Button } from '../components/Button';
import { Card } from '../components/Card';
import { DeviceGalleryPicker } from '../components/DeviceGalleryPicker';
import { EmptyState } from '../components/EmptyState';
import { StatusBadge } from '../components/StatusBadge';
import { useUploadQueue, type QueueItemState, type UploadQueueItem } from '../features/uploads/UploadQueueProvider';
import { useSettings } from '../hooks/useSettings';
import { isDeviceGallerySupported } from '../platform/device-gallery';
import { subscribeBackButton } from '../platform/lifecycle';
import {
  extractDroppedPickedFiles,
  extractRelativeFolder,
  joinFolderPrefixes,
  normalizeFolderPrefix,
  PHOTO_ACCEPT_ATTR,
  type PickedFile,
} from '../platform/file-picker';
import { folderLabel, formatBytes, formatEta, formatSpeed } from '../utils/format';

type QueueViewMode = 'list' | 'gallery';

const UPLOAD_VIEW_STORAGE_KEY = 'photo-vault:upload-view-mode';

function readInitialViewMode(): QueueViewMode {
  try {
    const saved = window.localStorage.getItem(UPLOAD_VIEW_STORAGE_KEY);
    return saved === 'gallery' ? 'gallery' : 'list';
  } catch {
    return 'list';
  }
}

function QueueThumbnail({ file, alt }: { file: File; alt: string }) {
  const [previewUrl, setPreviewUrl] = useState<string | null>(null);
  const [loadError, setLoadError] = useState(false);

  useEffect(() => {
    setLoadError(false);
    if (typeof URL === 'undefined' || typeof URL.createObjectURL !== 'function') {
      setPreviewUrl(null);
      return;
    }
    const url = URL.createObjectURL(file);
    setPreviewUrl(url);
    return () => {
      if (typeof URL.revokeObjectURL === 'function') {
        URL.revokeObjectURL(url);
      }
    };
  }, [file]);

  if (!previewUrl || loadError) {
    return (
      <div className="flex h-full w-full flex-col items-center justify-center gap-1 bg-slate-100 text-slate-400 dark:bg-slate-800 dark:text-slate-500">
        <ImageIcon className="h-7 w-7" aria-hidden="true" />
        <span className="max-w-[85%] truncate text-[10px] font-medium uppercase">
          {file.name.split('.').pop() || 'img'}
        </span>
      </div>
    );
  }

  return (
    <img
      src={previewUrl}
      alt={alt}
      loading="lazy"
      decoding="async"
      onError={() => setLoadError(true)}
      className="h-full w-full object-cover"
    />
  );
}

const STATE_BADGE: Record<QueueItemState, { tone: 'neutral' | 'info' | 'success' | 'danger' | 'warning'; label: string }> = {
  queued: { tone: 'neutral', label: 'Queued' },
  preparing: { tone: 'info', label: 'Preparing' },
  uploading: { tone: 'info', label: 'Uploading' },
  verifying: { tone: 'info', label: 'Verifying' },
  completed: { tone: 'success', label: 'Verified' },
  failed: { tone: 'danger', label: 'Failed' },
  cancelled: { tone: 'warning', label: 'Cancelled' },
};

export function UploadPage() {
  const inputRef = useRef<HTMLInputElement>(null);
  const folderInputRef = useRef<HTMLInputElement>(null);
  const newFolderInputRef = useRef<HTMLInputElement>(null);
  const [dragging, setDragging] = useState(false);
  const [targetFolder, setTargetFolder] = useState('');
  const [browseFolder, setBrowseFolder] = useState('');
  const [createdFolders, setCreatedFolders] = useState<string[]>([]);
  const [showNewFolder, setShowNewFolder] = useState(false);
  const [newFolderName, setNewFolderName] = useState('');
  const [newFolderError, setNewFolderError] = useState<string | null>(null);
  const [viewMode, setViewMode] = useState<QueueViewMode>(readInitialViewMode);
  const [galleryPickerOpen, setGalleryPickerOpen] = useState(false);
  const [editingItemId, setEditingItemId] = useState<string | null>(null);
  const [itemFolderDraft, setItemFolderDraft] = useState('');
  const [itemFolderError, setItemFolderError] = useState<string | null>(null);
  const { concurrency } = useSettings();
  const hasNativeGallery = isDeviceGallerySupported();
  const {
    items,
    isRunning,
    overallProgress,
    totalBytes,
    uploadedBytes,
    aggregateSpeedBps,
    etaSeconds,
    counts,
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
  } = useUploadQueue();

  const updateViewMode = (mode: QueueViewMode) => {
    setViewMode(mode);
    try {
      window.localStorage.setItem(UPLOAD_VIEW_STORAGE_KEY, mode);
    } catch {
      // Ignore storage errors in restricted webviews.
    }
  };

  useEffect(() => {
    if (showNewFolder) {
      newFolderInputRef.current?.focus();
    }
  }, [showNewFolder]);

  const { data: meta } = useQuery({
    queryKey: ['app-meta'],
    queryFn: api.meta,
    staleTime: 10 * 60 * 1000,
  });

  const foldersQuery = useQuery({
    queryKey: ['photo-folders', browseFolder],
    queryFn: () =>
      api.listPhotos({
        delimiter: true,
        folder: browseFolder || undefined,
        limit: 200,
      }),
    staleTime: 60_000,
  });

  const remoteFolders = foldersQuery.data?.folders ?? [];

  // Combine remote folders with newly created local folders that live directly under browseFolder.
  const visibleFolders = useMemo(() => {
    const map = new Map<string, { path: string; isNew: boolean }>();
    for (const f of remoteFolders) {
      map.set(f, { path: f, isNew: false });
    }
    for (const created of createdFolders) {
      if (!created.startsWith(browseFolder) || created === browseFolder) continue;
      const rest = created.slice(browseFolder.length);
      const slashIdx = rest.indexOf('/');
      if (slashIdx <= 0) continue;
      const directChild = `${browseFolder}${rest.slice(0, slashIdx + 1)}`;
      if (!map.has(directChild)) {
        map.set(directChild, { path: directChild, isNew: true });
      }
    }
    return Array.from(map.values()).sort((a, b) => a.path.localeCompare(b.path));
  }, [browseFolder, createdFolders, remoteFolders]);

  const breadcrumbs = useMemo(() => {
    if (!browseFolder) return [];
    const parts = browseFolder.replace(/\/+$/, '').split('/').filter(Boolean);
    return parts.map((label, idx) => ({
      label,
      path: `${parts.slice(0, idx + 1).join('/')}/`,
    }));
  }, [browseFolder]);

  const folderCheck = normalizeFolderPrefix(targetFolder);

  const editingItem: UploadQueueItem | null = useMemo(
    () => (editingItemId ? items.find((it) => it.id === editingItemId) ?? null : null),
    [editingItemId, items],
  );

  // Suggested albums/prefixes for per-photo assignment (existing R2, newly created, and active queue overrides).
  const suggestionFolders = useMemo(() => {
    const set = new Set<string>();
    for (const f of remoteFolders) set.add(f);
    for (const f of createdFolders) set.add(f);
    if (folderCheck.value && !folderCheck.error) set.add(folderCheck.value);
    for (const it of items) {
      if (it.folder) set.add(it.folder);
    }
    return Array.from(set).sort((a, b) => a.localeCompare(b));
  }, [createdFolders, folderCheck.error, folderCheck.value, items, remoteFolders]);

  const openItemFolderEditor = (item: UploadQueueItem) => {
    setEditingItemId(item.id);
    setItemFolderDraft(item.folder ?? '');
    setItemFolderError(null);
  };

  const closeItemFolderEditor = () => {
    setEditingItemId(null);
    setItemFolderDraft('');
    setItemFolderError(null);
  };

  const commitItemFolder = (rawFolder: string) => {
    if (!editingItem) return;
    const res = setItemFolder(editingItem.id, rawFolder);
    if (res.error) {
      setItemFolderError(res.error);
      return;
    }
    if (res.value && !remoteFolders.includes(res.value)) {
      setCreatedFolders((prev) => (prev.includes(res.value) ? prev : [...prev, res.value]));
    }
    closeItemFolderEditor();
  };

  useEffect(() => {
    if (!editingItem) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') closeItemFolderEditor();
    };
    window.addEventListener('keydown', onKeyDown);
    const unsubBack = subscribeBackButton(() => {
      closeItemFolderEditor();
      return true;
    });
    return () => {
      window.removeEventListener('keydown', onKeyDown);
      unsubBack();
    };
  }, [editingItem]);

  const selectFolder = (folderPath: string) => {
    setBrowseFolder(folderPath);
    setTargetFolder(folderPath);
    applyTargetFolderToQueued(folderPath);
    setShowNewFolder(false);
    setNewFolderError(null);
  };

  const handleCreateFolder = (e: FormEvent) => {
    e.preventDefault();
    const norm = normalizeFolderPrefix(newFolderName);
    if (norm.error) {
      setNewFolderError(norm.error);
      return;
    }
    if (!norm.value) {
      setNewFolderError('Enter a folder name.');
      return;
    }
    const fullPath = joinFolderPrefixes(browseFolder, norm.value);
    setCreatedFolders((prev) => (prev.includes(fullPath) ? prev : [...prev, fullPath]));
    setTargetFolder(fullPath);
    setBrowseFolder(fullPath);
    applyTargetFolderToQueued(fullPath);
    setNewFolderName('');
    setNewFolderError(null);
    setShowNewFolder(false);
  };

  const handleFiles = (files: Array<File | PickedFile>) => {
    if (files.length === 0) return;
    enqueueFiles(files, meta, targetFolder);
  };

  const onDrop = (e: DragEvent<HTMLDivElement>) => {
    e.preventDefault();
    setDragging(false);
    void extractDroppedPickedFiles(e.dataTransfer).then(handleFiles);
  };

  const maxSizeMb = meta ? Math.round(meta.maxUploadSizeBytes / (1024 * 1024)) : 100;

  const localStagingEnabled = meta?.localStagingEnabled === true;
  const effectiveConcurrency = localStagingEnabled
    ? Math.max(
        1,
        Math.min(
          concurrency,
          meta?.localStagingMaxConcurrent && meta.localStagingMaxConcurrent > 0
            ? meta.localStagingMaxConcurrent
            : 2,
        ),
      )
    : concurrency;

  return (
    <div className="space-y-6">
      <div className="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
        <div>
          <h1 className="text-2xl font-bold tracking-tight text-slate-900 dark:text-slate-100">
            Upload Photos
          </h1>
          <p className="mt-0.5 text-sm text-slate-500 dark:text-slate-400">
            {localStagingEnabled
              ? `Local-first staging → Immich & R2 • Originals & EXIF preserved • ${effectiveConcurrency} simultaneous`
              : `Direct to Cloudflare R2 • Originals & EXIF preserved • ${effectiveConcurrency} simultaneous`}
          </p>
        </div>
        {counts.queued > 0 && !isRunning && (
          <Button onClick={() => void startUploads(concurrency, meta)}>
            <UploadCloud className="h-4 w-4" aria-hidden="true" />
            Upload {counts.queued} photo{counts.queued === 1 ? '' : 's'}
          </Button>
        )}
      </div>

      {/* Destination folder prefix */}
      <Card className="p-4">
        <label
          htmlFor="upload-folder-prefix"
          className="flex items-center gap-1.5 text-xs font-medium text-slate-700 dark:text-slate-300"
        >
          <Folder className="h-3.5 w-3.5 text-sky-500" aria-hidden="true" />
          Destination folder (R2 prefix, optional)
        </label>
        <div className="mt-2 flex flex-col gap-2 sm:flex-row sm:items-center">
          <input
            id="upload-folder-prefix"
            list="existing-r2-prefixes"
            type="text"
            placeholder="e.g. Trips/Goa"
            value={targetFolder}
            onChange={(e) => {
              const nextVal = e.target.value;
              setTargetFolder(nextVal);
              applyTargetFolderToQueued(nextVal);
            }}
            className="block w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-900 placeholder:text-slate-400 focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20 focus:outline-none sm:max-w-sm dark:border-slate-700 dark:bg-slate-950 dark:text-slate-100"
          />
          {visibleFolders.length > 0 && (
            <datalist id="existing-r2-prefixes">
              {visibleFolders.map((f) => (
                <option key={f.path} value={f.path} />
              ))}
            </datalist>
          )}
          <div className="flex items-center gap-2">
            {folderCheck.value && folderCheck.value !== browseFolder && !folderCheck.error && (
              <Button
                size="sm"
                variant="secondary"
                onClick={() => setBrowseFolder(folderCheck.value)}
              >
                Browse
              </Button>
            )}
            {targetFolder && (
              <Button size="sm" variant="ghost" onClick={() => selectFolder('')}>
                Clear
              </Button>
            )}
          </div>
        </div>
        {folderCheck.error ? (
          <p className="mt-1.5 text-xs text-rose-600 dark:text-rose-400">{folderCheck.error}</p>
        ) : (
          <p className="mt-1.5 text-xs text-slate-500 dark:text-slate-400">
            {folderCheck.value
              ? remoteFolders.includes(folderCheck.value)
                ? `Existing folder "${folderCheck.value}" — new photos will be added into it.`
                : `New folder prefix "${folderCheck.value}" — it will be created in R2 when you upload.`
              : 'Leave blank to preserve selected folder names, or store individual photos under YYYY/MM/.'}
          </p>
        )}

        {/* Interactive folder browser & creator */}
        <div className="mt-3 rounded-xl border border-slate-200 bg-slate-50/70 p-3 dark:border-slate-800 dark:bg-slate-950/50">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <nav aria-label="Folder breadcrumbs" className="flex flex-wrap items-center gap-0.5 text-xs">
              <button
                type="button"
                onClick={() => selectFolder('')}
                className={`rounded px-1.5 py-1 font-medium transition-colors hover:bg-slate-200/70 dark:hover:bg-slate-800 ${
                  !browseFolder
                    ? 'text-sky-700 dark:text-sky-400'
                    : 'text-slate-600 dark:text-slate-400'
                }`}
              >
                Root
              </button>
              {breadcrumbs.map((crumb) => (
                <span key={crumb.path} className="inline-flex items-center gap-0.5">
                  <ChevronRight className="h-3.5 w-3.5 text-slate-400" aria-hidden="true" />
                  <button
                    type="button"
                    onClick={() => selectFolder(crumb.path)}
                    className={`rounded px-1.5 py-1 font-medium transition-colors hover:bg-slate-200/70 dark:hover:bg-slate-800 ${
                      browseFolder === crumb.path
                        ? 'text-sky-700 dark:text-sky-400'
                        : 'text-slate-600 dark:text-slate-400'
                    }`}
                  >
                    {crumb.label}
                  </button>
                </span>
              ))}
            </nav>

            <div className="flex items-center gap-1.5">
              <button
                type="button"
                onClick={() => {
                  setShowNewFolder((v) => !v);
                  setNewFolderError(null);
                }}
                className="inline-flex items-center gap-1 rounded-md border border-slate-200 bg-white px-2.5 py-1 text-xs font-medium text-slate-700 transition-colors hover:border-sky-300 hover:bg-sky-50 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-200 dark:hover:border-sky-700 dark:hover:bg-sky-950/40"
              >
                <FolderPlus className="h-3.5 w-3.5 text-sky-500" aria-hidden="true" />
                New folder
              </button>
              <button
                type="button"
                aria-label="Refresh folders"
                onClick={() => void foldersQuery.refetch()}
                disabled={foldersQuery.isFetching}
                className="inline-flex h-7 w-7 items-center justify-center rounded-md border border-slate-200 bg-white text-slate-600 transition-colors hover:bg-slate-100 disabled:opacity-50 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-300 dark:hover:bg-slate-800"
              >
                <RefreshCw
                  className={`h-3.5 w-3.5 ${foldersQuery.isFetching ? 'animate-spin' : ''}`}
                  aria-hidden="true"
                />
              </button>
            </div>
          </div>

          {showNewFolder && (
            <form onSubmit={handleCreateFolder} className="mt-2.5 space-y-1.5">
              <div className="flex flex-col gap-2 sm:flex-row sm:items-center">
                <input
                  ref={newFolderInputRef}
                  type="text"
                  aria-label="New folder name"
                  placeholder={
                    browseFolder
                      ? `Subfolder inside ${browseFolder}`
                      : 'e.g. Trips or Trips/Goa'
                  }
                  value={newFolderName}
                  onChange={(e) => {
                    setNewFolderName(e.target.value);
                    if (newFolderError) setNewFolderError(null);
                  }}
                  className="block w-full rounded-lg border border-slate-300 bg-white px-3 py-1.5 text-xs text-slate-900 placeholder:text-slate-400 focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20 focus:outline-none sm:max-w-xs dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
                />
                <div className="flex items-center gap-1.5">
                  <Button type="submit" size="sm">
                    Create
                  </Button>
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    onClick={() => {
                      setShowNewFolder(false);
                      setNewFolderName('');
                      setNewFolderError(null);
                    }}
                  >
                    Cancel
                  </Button>
                </div>
              </div>
              {newFolderError && (
                <p className="text-xs text-rose-600 dark:text-rose-400">{newFolderError}</p>
              )}
            </form>
          )}

          <div className="mt-2.5">
            {foldersQuery.isLoading ? (
              <p className="text-xs text-slate-500 dark:text-slate-400">Loading folders…</p>
            ) : foldersQuery.isError ? (
              <div className="flex flex-wrap items-center gap-2 text-xs text-rose-600 dark:text-rose-400">
                <span>Could not load existing folders.</span>
                <button
                  type="button"
                  onClick={() => void foldersQuery.refetch()}
                  className="font-medium underline"
                >
                  Retry
                </button>
              </div>
            ) : visibleFolders.length === 0 ? (
              <p className="text-xs text-slate-500 dark:text-slate-400">
                {browseFolder
                  ? 'No subfolders inside this folder yet.'
                  : 'No existing folders found yet.'}
              </p>
            ) : (
              <div className="flex max-h-40 flex-wrap gap-1.5 overflow-y-auto">
                {visibleFolders.map(({ path, isNew }) => {
                  const isSelected = folderCheck.value === path;
                  return (
                    <button
                      key={path}
                      type="button"
                      onClick={() => selectFolder(path)}
                      className={`inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs font-medium transition-colors ${
                        isSelected
                          ? 'border-sky-500 bg-sky-50 text-sky-700 dark:border-sky-500 dark:bg-sky-950/60 dark:text-sky-300'
                          : 'border-slate-200 bg-white text-slate-700 hover:border-sky-300 hover:bg-sky-50 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-200 dark:hover:border-sky-700 dark:hover:bg-sky-950/40'
                      }`}
                    >
                      <Folder className="h-3.5 w-3.5 shrink-0 text-sky-500" aria-hidden="true" />
                      <span>{folderLabel(path)}</span>
                      {isNew && (
                        <span className="rounded bg-sky-100 px-1 py-0.5 text-[10px] font-semibold text-sky-700 dark:bg-sky-900/60 dark:text-sky-300">
                          New
                        </span>
                      )}
                    </button>
                  );
                })}
              </div>
            )}
          </div>
        </div>
      </Card>

      {/* Dropzone */}
      <div
        onDragOver={(e) => {
          e.preventDefault();
          setDragging(true);
        }}
        onDragLeave={() => setDragging(false)}
        onDrop={onDrop}
        className={`flex flex-col items-center justify-center rounded-2xl border-2 border-dashed px-6 py-10 text-center transition-colors ${
          dragging
            ? 'border-sky-500 bg-sky-50 dark:bg-sky-950/40'
            : 'border-slate-300 bg-white dark:border-slate-700 dark:bg-slate-900'
        }`}
      >
        <div className="mb-3 flex h-12 w-12 items-center justify-center rounded-full bg-sky-100 text-sky-600 dark:bg-sky-950 dark:text-sky-400">
          <UploadCloud className="h-6 w-6" aria-hidden="true" />
        </div>
        <h2 className="text-base font-semibold text-slate-900 dark:text-slate-100">
          Drop photos or folders here
        </h2>
        <p className="mt-1 max-w-md text-xs text-slate-500 dark:text-slate-400">
          JPEG, PNG, WebP, HEIC, HEIF, GIF, AVIF, TIFF • Up to {maxSizeMb} MB per file.
          Folder structure is automatically converted into R2 prefixes without re-encoding.
        </p>
        <input
          ref={inputRef}
          type="file"
          multiple
          accept={PHOTO_ACCEPT_ATTR}
          className="hidden"
          onChange={(e) => {
            const list = e.target.files ? Array.from(e.target.files) : [];
            handleFiles(list);
            e.target.value = '';
          }}
        />
        <input
          ref={folderInputRef}
          type="file"
          multiple
          className="hidden"
          {...({ webkitdirectory: '', directory: '' } as Record<string, string>)}
          onChange={(e) => {
            const list = e.target.files
              ? Array.from(e.target.files).map((file) => ({
                  file,
                  folder: extractRelativeFolder(file) || undefined,
                }))
              : [];
            handleFiles(list);
            e.target.value = '';
          }}
        />
        <div className="mt-5 flex flex-wrap items-center justify-center gap-2">
          {hasNativeGallery && (
            <Button onClick={() => setGalleryPickerOpen(true)}>
              <ImageIcon className="h-4 w-4" aria-hidden="true" />
              Open Gallery
            </Button>
          )}
          <Button variant="secondary" onClick={() => inputRef.current?.click()}>
            <FolderOpen className="h-4 w-4" aria-hidden="true" />
            {hasNativeGallery ? 'Choose files' : 'Choose photos'}
          </Button>
          <Button variant="secondary" onClick={() => folderInputRef.current?.click()}>
            <Folder className="h-4 w-4" aria-hidden="true" />
            Choose folder
          </Button>
          {counts.queued > 0 && !isRunning && (
            <Button onClick={() => void startUploads(concurrency, meta)}>
              Start upload ({counts.queued})
            </Button>
          )}
        </div>
      </div>

      {/* Overall batch progress */}
      {items.length > 0 && (
        <Card className="p-5">
          <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
            <div>
              <p className="text-sm font-semibold text-slate-900 dark:text-slate-100">
                Batch progress: {overallProgress}% ({counts.completed}/{counts.total} verified)
              </p>
              <p className="mt-0.5 text-xs text-slate-500 dark:text-slate-400">
                {formatBytes(uploadedBytes)} / {formatBytes(totalBytes)}
                {isRunning && aggregateSpeedBps > 0 && ` • ${formatSpeed(aggregateSpeedBps)}`}
                {isRunning && etaSeconds !== null && ` • ${formatEta(etaSeconds)} left`}
                {counts.failed > 0 && ` • ${counts.failed} failed`}
                {counts.cancelled > 0 && ` • ${counts.cancelled} cancelled`}
              </p>
            </div>
            <div className="flex flex-wrap items-center gap-2">
              {isRunning && (
                <Button size="sm" variant="danger" onClick={cancelAll}>
                  <XCircle className="h-3.5 w-3.5" aria-hidden="true" />
                  Cancel all
                </Button>
              )}
              {!isRunning && (counts.failed > 0 || counts.cancelled > 0) && (
                <Button size="sm" variant="secondary" onClick={() => void retryFailed(concurrency, meta)}>
                  <RotateCcw className="h-3.5 w-3.5" aria-hidden="true" />
                  Retry failed ({counts.failed + counts.cancelled})
                </Button>
              )}
              {counts.completed > 0 && (
                <Button size="sm" variant="ghost" onClick={clearCompleted}>
                  <CheckCircle2 className="h-3.5 w-3.5" aria-hidden="true" />
                  Clear done
                </Button>
              )}
              {!isRunning && (
                <Button size="sm" variant="ghost" onClick={clearAll}>
                  <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                  Clear list
                </Button>
              )}
            </div>
          </div>
          <div
            className="mt-3 h-2.5 w-full overflow-hidden rounded-full bg-slate-100 dark:bg-slate-800"
            role="progressbar"
            aria-valuenow={overallProgress}
            aria-valuemin={0}
            aria-valuemax={100}
            aria-label="Overall upload progress"
          >
            <div
              className="h-full bg-sky-600 transition-all duration-150 dark:bg-sky-500"
              style={{ width: `${overallProgress}%` }}
            />
          </div>
        </Card>
      )}

      {/* Queue view header & toggle */}
      {items.length > 0 && (
        <div className="flex items-center justify-between">
          <p className="text-xs font-medium text-slate-600 dark:text-slate-400">
            Queue ({items.length} photo{items.length === 1 ? '' : 's'})
          </p>
          <div
            role="group"
            aria-label="Queue view mode"
            className="inline-flex rounded-lg border border-slate-200 bg-white p-0.5 dark:border-slate-700 dark:bg-slate-900"
          >
            <button
              type="button"
              aria-pressed={viewMode === 'list'}
              onClick={() => updateViewMode('list')}
              className={`inline-flex items-center gap-1.5 rounded-md px-2.5 py-1 text-xs font-medium transition-colors ${
                viewMode === 'list'
                  ? 'bg-sky-50 text-sky-700 dark:bg-sky-950/60 dark:text-sky-300'
                  : 'text-slate-600 hover:text-slate-900 dark:text-slate-400 dark:hover:text-slate-200'
              }`}
            >
              <List className="h-3.5 w-3.5" aria-hidden="true" />
              List
            </button>
            <button
              type="button"
              aria-pressed={viewMode === 'gallery'}
              onClick={() => updateViewMode('gallery')}
              className={`inline-flex items-center gap-1.5 rounded-md px-2.5 py-1 text-xs font-medium transition-colors ${
                viewMode === 'gallery'
                  ? 'bg-sky-50 text-sky-700 dark:bg-sky-950/60 dark:text-sky-300'
                  : 'text-slate-600 hover:text-slate-900 dark:text-slate-400 dark:hover:text-slate-200'
              }`}
            >
              <LayoutGrid className="h-3.5 w-3.5" aria-hidden="true" />
              Gallery
            </button>
          </div>
        </div>
      )}

      {/* Queue list / gallery */}
      {items.length === 0 ? (
        <EmptyState
          icon={<UploadCloud className="h-6 w-6" aria-hidden="true" />}
          title="No photos queued"
          description={
            localStagingEnabled
              ? 'Select photos, choose a folder, or drag folders into the dropzone above to stage originals locally for Immich and background R2 sync.'
              : 'Select photos, choose a folder, or drag folders into the dropzone above to upload originals directly to Cloudflare R2.'
          }
        />
      ) : viewMode === 'gallery' ? (
        <div className="grid grid-cols-2 gap-3 sm:grid-cols-3 md:grid-cols-4">
          {items.map((item) => {
            const pct =
              item.state === 'completed' || item.state === 'verifying'
                ? 100
                : item.size > 0
                  ? Math.min(100, Math.round((item.loaded / item.size) * 100))
                  : 0;
            const badge =
              item.state === 'completed' && item.uploadMode === 'local'
                ? { tone: 'success' as const, label: 'Staged' }
                : STATE_BADGE[item.state];

            return (
              <Card key={item.id} className="overflow-hidden">
                <div className="relative aspect-square w-full overflow-hidden bg-slate-100 dark:bg-slate-800">
                  <QueueThumbnail file={item.file} alt={item.file.name} />

                  <div className="pointer-events-none absolute top-2 left-2">
                    <StatusBadge tone={badge.tone}>{badge.label}</StatusBadge>
                  </div>

                  <div className="absolute top-2 right-2 flex items-center gap-1">
                    {(item.state === 'uploading' || item.state === 'queued') && (
                      <button
                        type="button"
                        aria-label={`Cancel ${item.file.name}`}
                        onClick={() => cancelItem(item.id)}
                        className="flex h-7 w-7 items-center justify-center rounded-full bg-slate-900/70 text-white backdrop-blur transition-colors hover:bg-slate-900"
                      >
                        <X className="h-3.5 w-3.5" aria-hidden="true" />
                      </button>
                    )}
                    {(item.state === 'failed' || item.state === 'cancelled') && !isRunning && (
                      <button
                        type="button"
                        aria-label={`Retry ${item.file.name}`}
                        onClick={() => void retryItem(item.id, concurrency, meta)}
                        className="flex h-7 w-7 items-center justify-center rounded-full bg-sky-600/90 text-white backdrop-blur transition-colors hover:bg-sky-600"
                      >
                        <RotateCcw className="h-3.5 w-3.5" aria-hidden="true" />
                      </button>
                    )}
                    {item.state !== 'uploading' &&
                      item.state !== 'verifying' &&
                      item.state !== 'preparing' && (
                        <button
                          type="button"
                          aria-label={`Remove ${item.file.name}`}
                          onClick={() => removeItem(item.id)}
                          className="flex h-7 w-7 items-center justify-center rounded-full bg-slate-900/70 text-white backdrop-blur transition-colors hover:bg-rose-600"
                        >
                          <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                        </button>
                      )}
                  </div>

                  {(item.state === 'uploading' || item.state === 'verifying' || item.state === 'completed') && (
                    <div className="absolute right-0 bottom-0 left-0 h-1.5 bg-slate-900/30">
                      <div
                        className={`h-full transition-all duration-150 ${
                          item.state === 'completed' ? 'bg-emerald-500' : 'bg-sky-500'
                        }`}
                        style={{ width: `${pct}%` }}
                      />
                    </div>
                  )}
                </div>

                <div className="p-2.5">
                  <p className="truncate text-xs font-medium text-slate-900 dark:text-slate-100">
                    {item.file.name}
                  </p>
                  <p className="mt-0.5 truncate text-[11px] text-slate-500 dark:text-slate-400">
                    {formatBytes(item.size)}
                    {item.state === 'uploading' && ` • ${pct}%`}
                  </p>
                  <div className="mt-1.5">
                    {item.state === 'queued' ? (
                      <button
                        type="button"
                        aria-label={`Set album for ${item.file.name}`}
                        onClick={() => openItemFolderEditor(item)}
                        className={`inline-flex max-w-full items-center gap-1 rounded-md border px-1.5 py-0.5 text-[11px] font-medium transition-colors ${
                          item.folder
                            ? 'border-sky-200 bg-sky-50 text-sky-700 hover:border-sky-400 dark:border-sky-800 dark:bg-sky-950/60 dark:text-sky-300'
                            : 'border-slate-200 bg-slate-50 text-slate-600 hover:border-sky-300 hover:text-sky-700 dark:border-slate-700 dark:bg-slate-800 dark:text-slate-300'
                        }`}
                      >
                        <Folder className="h-3 w-3 shrink-0" aria-hidden="true" />
                        <span className="truncate">
                          {item.folder ? item.folder.replace(/\/+$/, '') : 'Set album'}
                        </span>
                      </button>
                    ) : item.folder ? (
                      <span className="inline-flex max-w-full items-center gap-1 text-[11px] font-medium text-sky-700 dark:text-sky-400">
                        <Folder className="h-3 w-3 shrink-0" aria-hidden="true" />
                        <span className="truncate">{item.folder.replace(/\/+$/, '')}</span>
                      </span>
                    ) : null}
                  </div>
                  {item.error && (
                    <p className="mt-0.5 line-clamp-2 text-[11px] text-rose-600 dark:text-rose-400">
                      {item.error}
                    </p>
                  )}
                </div>
              </Card>
            );
          })}
        </div>
      ) : (
        <Card className="divide-y divide-slate-100 overflow-hidden dark:divide-slate-800">
          {items.map((item) => {
            const pct =
              item.state === 'completed' || item.state === 'verifying'
                ? 100
                : item.size > 0
                  ? Math.min(100, Math.round((item.loaded / item.size) * 100))
                  : 0;
            const badge =
              item.state === 'completed' && item.uploadMode === 'local'
                ? { tone: 'success' as const, label: 'Staged' }
                : STATE_BADGE[item.state];

            return (
              <div key={item.id} className="p-4">
                <div className="flex items-start justify-between gap-3">
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <p className="truncate text-sm font-medium text-slate-900 dark:text-slate-100">
                        {item.file.name}
                      </p>
                      <StatusBadge tone={badge.tone}>{badge.label}</StatusBadge>
                    </div>
                    <p className="mt-0.5 truncate text-xs text-slate-500 dark:text-slate-400">
                      {formatBytes(item.size)}
                      {item.state === 'uploading' && ` • ${pct}%`}
                      {item.state === 'uploading' &&
                        item.speedBps > 0 &&
                        ` • ${formatSpeed(item.speedBps)}`}
                    </p>
                    <div className="mt-1.5 flex flex-wrap items-center gap-1.5">
                      {item.state === 'queued' ? (
                        <button
                          type="button"
                          aria-label={`Set album for ${item.file.name}`}
                          onClick={() => openItemFolderEditor(item)}
                          className={`inline-flex max-w-full items-center gap-1 rounded-md border px-2 py-0.5 text-xs font-medium transition-colors ${
                            item.folder
                              ? 'border-sky-200 bg-sky-50 text-sky-700 hover:border-sky-400 dark:border-sky-800 dark:bg-sky-950/60 dark:text-sky-300'
                              : 'border-slate-200 bg-slate-50 text-slate-600 hover:border-sky-300 hover:text-sky-700 dark:border-slate-700 dark:bg-slate-800 dark:text-slate-300'
                          }`}
                        >
                          <Folder className="h-3 w-3 shrink-0" aria-hidden="true" />
                          <span className="truncate">
                            {item.folder ? item.folder.replace(/\/+$/, '') : 'Set album'}
                          </span>
                          {item.hasCustomFolder && (
                            <span className="text-[10px] opacity-70">(custom)</span>
                          )}
                        </button>
                      ) : item.folder ? (
                        <span className="inline-flex max-w-full items-center gap-1 text-xs font-medium text-sky-700 dark:text-sky-400">
                          <Folder className="h-3 w-3 shrink-0" aria-hidden="true" />
                          <span className="truncate">{item.folder}</span>
                        </span>
                      ) : null}
                    </div>
                    {item.error && (
                      <p className="mt-1 text-xs text-rose-600 dark:text-rose-400">{item.error}</p>
                    )}
                  </div>

                  <div className="flex shrink-0 items-center gap-1">
                    {(item.state === 'uploading' || item.state === 'queued') && (
                      <Button
                        size="sm"
                        variant="ghost"
                        aria-label={`Cancel ${item.file.name}`}
                        onClick={() => cancelItem(item.id)}
                      >
                        <X className="h-4 w-4" />
                      </Button>
                    )}
                    {(item.state === 'failed' || item.state === 'cancelled') && !isRunning && (
                      <Button
                        size="sm"
                        variant="secondary"
                        aria-label={`Retry ${item.file.name}`}
                        onClick={() => void retryItem(item.id, concurrency, meta)}
                      >
                        <RotateCcw className="h-3.5 w-3.5" />
                        Retry
                      </Button>
                    )}
                    {item.state !== 'uploading' &&
                      item.state !== 'verifying' &&
                      item.state !== 'preparing' && (
                        <Button
                          size="sm"
                          variant="ghost"
                          aria-label={`Remove ${item.file.name}`}
                          onClick={() => removeItem(item.id)}
                        >
                          <Trash2 className="h-4 w-4" />
                        </Button>
                      )}
                  </div>
                </div>

                {(item.state === 'uploading' || item.state === 'verifying' || item.state === 'completed') && (
                  <div className="mt-2.5 h-1.5 w-full overflow-hidden rounded-full bg-slate-100 dark:bg-slate-800">
                    <div
                      className={`h-full transition-all duration-150 ${
                        item.state === 'completed'
                          ? 'bg-emerald-500'
                          : 'bg-sky-600 dark:bg-sky-500'
                      }`}
                      style={{ width: `${pct}%` }}
                    />
                  </div>
                )}
              </div>
            );
          })}
        </Card>
      )}

      {hasNativeGallery && (
        <DeviceGalleryPicker
          open={galleryPickerOpen}
          destinationLabel={folderCheck.value || 'Default (YYYY/MM/)'}
          onClose={() => setGalleryPickerOpen(false)}
          onAddFiles={(files) => handleFiles(files)}
        />
      )}

      {/* Per-photo album / R2 prefix modal */}
      {editingItem && (
        <div
          role="dialog"
          aria-modal="true"
          aria-label={`Album for ${editingItem.file.name}`}
          onClick={closeItemFolderEditor}
          className="fixed inset-0 z-50 flex items-end justify-center bg-slate-950/60 p-0 sm:items-center sm:p-4"
        >
          <div
            onClick={(e) => e.stopPropagation()}
            className="w-full max-w-md rounded-t-2xl border border-slate-200 bg-white pt-4 pr-[calc(1rem+var(--safe-right))] pb-[calc(1rem+var(--safe-bottom))] pl-[calc(1rem+var(--safe-left))] shadow-xl sm:rounded-2xl sm:p-5 dark:border-slate-800 dark:bg-slate-900"
          >
            <div className="flex items-start justify-between gap-3">
              <div className="flex min-w-0 items-center gap-3">
                <div className="h-11 w-11 shrink-0 overflow-hidden rounded-lg bg-slate-100 dark:bg-slate-800">
                  <QueueThumbnail file={editingItem.file} alt={editingItem.file.name} />
                </div>
                <div className="min-w-0">
                  <h2 className="truncate text-sm font-semibold text-slate-900 dark:text-slate-100">
                    Album / R2 prefix
                  </h2>
                  <p className="truncate text-xs text-slate-500 dark:text-slate-400">
                    {editingItem.file.name}
                  </p>
                </div>
              </div>
              <button
                type="button"
                aria-label="Close album selector"
                onClick={closeItemFolderEditor}
                className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg text-slate-500 hover:bg-slate-100 dark:hover:bg-slate-800"
              >
                <X className="h-4 w-4" aria-hidden="true" />
              </button>
            </div>

            <form
              className="mt-4 space-y-2"
              onSubmit={(e) => {
                e.preventDefault();
                commitItemFolder(itemFolderDraft);
              }}
            >
              <label
                htmlFor="per-photo-folder-input"
                className="block text-xs font-medium text-slate-700 dark:text-slate-300"
              >
                Album name (or nested prefix like Trips/Goa)
              </label>
              <div className="flex gap-2">
                <input
                  id="per-photo-folder-input"
                  type="text"
                  autoFocus
                  placeholder="e.g. Family or Trips/Goa"
                  value={itemFolderDraft}
                  onChange={(e) => {
                    setItemFolderDraft(e.target.value);
                    if (itemFolderError) setItemFolderError(null);
                  }}
                  className="block w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-900 placeholder:text-slate-400 focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20 focus:outline-none dark:border-slate-700 dark:bg-slate-950 dark:text-slate-100"
                />
                <Button type="submit" size="sm">
                  Apply
                </Button>
              </div>
              {itemFolderError && (
                <p className="text-xs text-rose-600 dark:text-rose-400">{itemFolderError}</p>
              )}
            </form>

            <div className="mt-4">
              <p className="mb-2 text-[11px] font-medium text-slate-500 dark:text-slate-400">
                Quick pick
              </p>
              <div className="flex max-h-44 flex-wrap gap-1.5 overflow-y-auto">
                <button
                  type="button"
                  onClick={() => {
                    resetItemFolder(editingItem.id, targetFolder);
                    closeItemFolderEditor();
                  }}
                  className="rounded-lg border border-slate-200 bg-slate-50 px-2.5 py-1.5 text-xs font-medium text-slate-700 hover:border-sky-300 hover:bg-sky-50 dark:border-slate-700 dark:bg-slate-800 dark:text-slate-200"
                >
                  Use default{folderCheck.value ? ` (${folderCheck.value.replace(/\/+$/, '')})` : ' (YYYY/MM)'}
                </button>
                {suggestionFolders.map((f) => {
                  const active = editingItem.folder === f;
                  return (
                    <button
                      key={f}
                      type="button"
                      onClick={() => commitItemFolder(f)}
                      className={`inline-flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs font-medium transition-colors ${
                        active
                          ? 'border-sky-500 bg-sky-50 text-sky-700 dark:border-sky-500 dark:bg-sky-950/60 dark:text-sky-300'
                          : 'border-slate-200 bg-white text-slate-700 hover:border-sky-300 hover:bg-sky-50 dark:border-slate-700 dark:bg-slate-950 dark:text-slate-200'
                      }`}
                    >
                      <Folder className="h-3 w-3 shrink-0 text-sky-500" aria-hidden="true" />
                      <span>{f.replace(/\/+$/, '')}</span>
                    </button>
                  );
                })}
              </div>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
