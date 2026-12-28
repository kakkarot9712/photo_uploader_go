import { useRef, useState, type DragEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import {
  CheckCircle2,
  Folder,
  FolderOpen,
  RotateCcw,
  Trash2,
  UploadCloud,
  X,
  XCircle,
} from 'lucide-react';
import { api } from '../api/endpoints';
import { Button } from '../components/Button';
import { Card } from '../components/Card';
import { EmptyState } from '../components/EmptyState';
import { StatusBadge } from '../components/StatusBadge';
import { useUploadQueue, type QueueItemState } from '../features/uploads/UploadQueueProvider';
import { useSettings } from '../hooks/useSettings';
import {
  extractDroppedPickedFiles,
  extractRelativeFolder,
  normalizeFolderPrefix,
  PHOTO_ACCEPT_ATTR,
  type PickedFile,
} from '../platform/file-picker';
import { formatBytes, formatEta, formatSpeed } from '../utils/format';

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
  const [dragging, setDragging] = useState(false);
  const [targetFolder, setTargetFolder] = useState('');
  const { concurrency } = useSettings();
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
    startUploads,
    cancelItem,
    cancelAll,
    retryItem,
    retryFailed,
    removeItem,
    clearCompleted,
    clearAll,
  } = useUploadQueue();

  const { data: meta } = useQuery({
    queryKey: ['app-meta'],
    queryFn: api.meta,
    staleTime: 10 * 60 * 1000,
  });

  const foldersQuery = useQuery({
    queryKey: ['photo-folders'],
    queryFn: () => api.listPhotos({ delimiter: true, limit: 200 }),
    staleTime: 60_000,
  });
  const existingFolders = foldersQuery.data?.folders ?? [];

  const folderCheck = normalizeFolderPrefix(targetFolder);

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

  return (
    <div className="space-y-6">
      <div className="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
        <div>
          <h1 className="text-2xl font-bold tracking-tight text-slate-900 dark:text-slate-100">
            Upload Photos
          </h1>
          <p className="mt-0.5 text-sm text-slate-500 dark:text-slate-400">
            Direct to Cloudflare R2 • Originals &amp; EXIF preserved • {concurrency} simultaneous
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
            onChange={(e) => setTargetFolder(e.target.value)}
            className="block w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-900 placeholder:text-slate-400 focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20 focus:outline-none sm:max-w-sm dark:border-slate-700 dark:bg-slate-950 dark:text-slate-100"
          />
          {existingFolders.length > 0 && (
            <datalist id="existing-r2-prefixes">
              {existingFolders.map((f) => (
                <option key={f} value={f} />
              ))}
            </datalist>
          )}
          {targetFolder && (
            <Button size="sm" variant="ghost" onClick={() => setTargetFolder('')}>
              Clear
            </Button>
          )}
        </div>
        {folderCheck.error ? (
          <p className="mt-1.5 text-xs text-rose-600 dark:text-rose-400">{folderCheck.error}</p>
        ) : (
          <p className="mt-1.5 text-xs text-slate-500 dark:text-slate-400">
            {folderCheck.value
              ? existingFolders.includes(folderCheck.value)
                ? `Existing prefix "${folderCheck.value}" — new photos will be appended into it.`
                : `Uploads will use prefix "${folderCheck.value}" (appends if it exists, creates it otherwise).`
              : 'Leave blank to preserve selected folder names, or store individual photos under YYYY/MM/.'}
          </p>
        )}
        {existingFolders.length > 0 && (
          <div className="mt-2.5 flex flex-wrap items-center gap-1.5">
            <span className="text-[11px] font-medium text-slate-500 dark:text-slate-400">
              Existing:
            </span>
            {existingFolders.slice(0, 12).map((f) => (
              <button
                key={f}
                type="button"
                onClick={() => setTargetFolder(f)}
                className={`rounded-md border px-2 py-0.5 text-xs font-medium transition-colors ${
                  folderCheck.value === f
                    ? 'border-sky-500 bg-sky-50 text-sky-700 dark:border-sky-500 dark:bg-sky-950/60 dark:text-sky-300'
                    : 'border-slate-200 bg-slate-50 text-slate-700 hover:border-sky-300 hover:bg-sky-50 dark:border-slate-700 dark:bg-slate-800 dark:text-slate-200 dark:hover:border-sky-700 dark:hover:bg-sky-950/40'
                }`}
              >
                {f}
              </button>
            ))}
          </div>
        )}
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
          <Button variant="secondary" onClick={() => inputRef.current?.click()}>
            <FolderOpen className="h-4 w-4" aria-hidden="true" />
            Choose photos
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
            <div className="flex flex-wrap gap-2">
              {isRunning && (
                <Button size="sm" variant="danger" onClick={cancelAll}>
                  <XCircle className="h-3.5 w-3.5" aria-hidden="true" />
                  Cancel all
                </Button>
              )}
              {!isRunning && (counts.failed > 0 || counts.cancelled > 0) && (
                <Button size="sm" variant="secondary" onClick={() => void retryFailed(concurrency)}>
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

      {/* Queue list */}
      {items.length === 0 ? (
        <EmptyState
          icon={<UploadCloud className="h-6 w-6" aria-hidden="true" />}
          title="No photos queued"
          description="Select photos, choose a folder, or drag folders into the dropzone above to upload originals directly to Cloudflare R2."
        />
      ) : (
        <Card className="divide-y divide-slate-100 overflow-hidden dark:divide-slate-800">
          {items.map((item) => {
            const pct =
              item.state === 'completed' || item.state === 'verifying'
                ? 100
                : item.size > 0
                  ? Math.min(100, Math.round((item.loaded / item.size) * 100))
                  : 0;
            const badge = STATE_BADGE[item.state];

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
                      {item.folder && (
                        <span className="font-medium text-sky-700 dark:text-sky-400">
                          {item.folder}
                          {' • '}
                        </span>
                      )}
                      {formatBytes(item.size)}
                      {item.state === 'uploading' && ` • ${pct}%`}
                      {item.state === 'uploading' &&
                        item.speedBps > 0 &&
                        ` • ${formatSpeed(item.speedBps)}`}
                    </p>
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
                        onClick={() => void retryItem(item.id, concurrency)}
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
    </div>
  );
}
