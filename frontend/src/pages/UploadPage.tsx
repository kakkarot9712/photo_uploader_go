import { useRef, useState, type DragEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import {
  CheckCircle2,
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
import { extractFilesFromDataTransfer, PHOTO_ACCEPT_ATTR } from '../platform/file-picker';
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
  const [dragging, setDragging] = useState(false);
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

  const handleFiles = (files: File[]) => {
    if (files.length === 0) return;
    enqueueFiles(files, meta);
  };

  const onDrop = (e: DragEvent<HTMLDivElement>) => {
    e.preventDefault();
    setDragging(false);
    handleFiles(extractFilesFromDataTransfer(e.dataTransfer));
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
          Drop photos here or select from device
        </h2>
        <p className="mt-1 max-w-md text-xs text-slate-500 dark:text-slate-400">
          JPEG, PNG, WebP, HEIC, HEIF, GIF, AVIF, TIFF • Up to {maxSizeMb} MB per file.
          Files upload directly from your device to R2 without re-encoding.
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
        <div className="mt-5 flex flex-wrap items-center justify-center gap-2">
          <Button variant="secondary" onClick={() => inputRef.current?.click()}>
            <FolderOpen className="h-4 w-4" aria-hidden="true" />
            Choose photos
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
          description="Select multiple photos or drag them into the dropzone above to upload originals directly to Cloudflare R2."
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
                    <p className="mt-0.5 text-xs text-slate-500 dark:text-slate-400">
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
