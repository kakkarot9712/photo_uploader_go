import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import {
  Activity,
  Clock,
  ExternalLink,
  HardDrive,
  Images,
  RefreshCw,
  UploadCloud,
} from 'lucide-react';
import { api } from '../api/endpoints';
import { Button } from '../components/Button';
import { Card } from '../components/Card';
import { ConfirmDialog } from '../components/ConfirmDialog';
import { ErrorBanner } from '../components/ErrorBanner';
import { LoadingState } from '../components/LoadingState';
import { StatusBadge } from '../components/StatusBadge';
import { useSettings } from '../hooks/useSettings';
import { useToast } from '../hooks/useToast';
import { openExternalUrl } from '../platform/external-links';
import { formatBytes, formatDateTime, formatRelativeTime } from '../utils/format';

function formatSignedDelta(bytes: number): string {
  if (!bytes) return '0 B';
  return `${bytes > 0 ? '+' : '-'}${formatBytes(Math.abs(bytes))}`;
}

function formatWindow(seconds?: number): string {
  if (!seconds || seconds < 60) return seconds ? `${seconds}s` : 'live';
  const mins = Math.round(seconds / 60);
  if (mins < 60) return `${mins}m`;
  const hrs = (seconds / 3600).toFixed(1);
  return `${hrs}h`;
}

function Sparkline({
  values,
  strokeClass,
  label,
}: {
  values: number[];
  strokeClass: string;
  label: string;
}) {
  if (values.length < 2) {
    return (
      <div className="mt-2 h-8 w-full rounded bg-slate-100/70 dark:bg-slate-800/60" aria-hidden="true" />
    );
  }
  const width = 120;
  const height = 28;
  const min = Math.min(...values);
  const max = Math.max(...values);
  const span = Math.max(1, max - min);
  const points = values
    .map((v, i) => {
      const x = (i / (values.length - 1)) * width;
      const y = height - 2 - ((v - min) / span) * (height - 4);
      return `${x.toFixed(1)},${y.toFixed(1)}`;
    })
    .join(' ');
  return (
    <svg
      viewBox={`0 0 ${width} ${height}`}
      className={`mt-2 h-8 w-full overflow-visible ${strokeClass}`}
      role="img"
      aria-label={label}
    >
      <polyline fill="none" stroke="currentColor" strokeWidth="1.75" points={points} />
    </svg>
  );
}

export function DashboardPage() {
  const queryClient = useQueryClient();
  const { showToast } = useToast();
  const { resolveImmichUrl } = useSettings();
  const [confirmFlushStaging, setConfirmFlushStaging] = useState(false);

  const usageQuery = useQuery({
    queryKey: ['storage-usage'],
    queryFn: () => api.getStorageUsage(false),
    staleTime: 60_000,
  });

  const galleryQuery = useQuery({
    queryKey: ['gallery-status'],
    queryFn: api.getGalleryStatus,
    refetchInterval: (query) =>
      query.state.data?.syncInProgress || query.state.data?.pending ? 5_000 : 30_000,
  });

  const metaQuery = useQuery({
    queryKey: ['app-meta'],
    queryFn: api.meta,
    staleTime: 10 * 60 * 1000,
  });

  const stagingQuery = useQuery({
    queryKey: ['staging-status'],
    queryFn: api.getStagingStatus,
    enabled: metaQuery.isSuccess,
    refetchInterval: (query) => {
      const s = query.state.data?.staging;
      if (s && (s.pendingFiles > 0 || s.processingFiles > 0 || s.cleanupPendingFiles > 0)) {
        return 5_000;
      }
      return 15_000;
    },
  });

  const refreshUsage = useMutation({
    mutationFn: () => api.getStorageUsage(true),
    onSuccess: (data) => {
      queryClient.setQueryData(['storage-usage'], data);
      showToast('Storage statistics refreshed from R2.', 'success');
    },
    onError: (err) => {
      showToast(err instanceof Error ? err.message : 'Failed to refresh usage.', 'error');
    },
  });

  const scanGallery = useMutation({
    mutationFn: api.triggerGalleryScan,
    onSuccess: (data) => {
      queryClient.setQueryData(['gallery-status'], data.status);
      showToast('Gallery refresh queued.', 'success');
    },
    onError: (err) => {
      showToast(err instanceof Error ? err.message : 'Failed to queue gallery scan.', 'error');
    },
  });

  const flushMemory = useMutation({
    mutationFn: (clearRcloneCache: boolean) => api.flushMemory(clearRcloneCache),
    onSuccess: (data) => {
      if (data.memory) {
        queryClient.setQueryData(['staging-status'], (prev: typeof stagingQuery.data) =>
          prev ? { ...prev, memory: data.memory } : prev,
        );
      }
      const freed = formatBytes(data.freedGoHeapBytes);
      if (data.rcloneError) {
        showToast(`Go memory flushed (${freed} freed), but ${data.rcloneError}.`, 'warning');
      } else if (data.rcloneCacheCleared) {
        showToast(`Memory flushed (${freed} Go heap freed + rclone VFS cache cleared).`, 'success');
      } else {
        showToast(`Go memory flushed (${freed} heap returned to OS).`, 'success');
      }
    },
    onError: (err) => {
      showToast(err instanceof Error ? err.message : 'Failed to flush memory.', 'error');
    },
  });

  const verifyStaging = useMutation({
    mutationFn: api.verifyStaging,
    onSuccess: (data) => {
      if (data.status) {
        queryClient.setQueryData(['staging-status'], data.status);
      } else {
        void queryClient.invalidateQueries({ queryKey: ['staging-status'] });
      }
      const parts = [
        `Verified ${data.verifiedInR2}`,
      ];
      if (data.requeuedForR2 > 0) parts.push(`re-queued ${data.requeuedForR2} for R2`);
      if (data.orphansInR2 > 0) parts.push(`${data.orphansInR2} orphan in R2`);
      if (data.orphansOnDisk > 0) parts.push(`${data.orphansOnDisk} local-only orphan`);
      if (data.missingLocal > 0) parts.push(`${data.missingLocal} missing locally`);
      if (data.failedChecks > 0) parts.push(`${data.failedChecks} failed`);
      showToast(
        parts.join(' • '),
        data.failedChecks > 0 || data.orphansOnDisk > 0 || data.missingLocal > 0 ? 'warning' : 'success',
      );
    },
    onError: (err) => {
      showToast(err instanceof Error ? err.message : 'Failed to verify local staging.', 'error');
    },
  });

  const flushStaging = useMutation({
    mutationFn: api.flushStaging,
    onSuccess: (data) => {
      if (data.status) {
        queryClient.setQueryData(['staging-status'], data.status);
      } else {
        void queryClient.invalidateQueries({ queryKey: ['staging-status'] });
      }
      const parts = [
        `Removed ${data.removedFiles} verified file${data.removedFiles === 1 ? '' : 's'} (${formatBytes(data.freedBytes)})`,
      ];
      if (data.tempFilesRemoved > 0) {
        parts.push(`${data.tempFilesRemoved} temp file${data.tempFilesRemoved === 1 ? '' : 's'}`);
      }
      if (data.skippedUnverifiedCount > 0) {
        parts.push(`kept ${data.skippedUnverifiedCount} unverified`);
      }
      if (data.failedCount > 0) {
        parts.push(`${data.failedCount} failed`);
      }
      showToast(parts.join(' • '), data.failedCount > 0 ? 'warning' : 'success');
      setConfirmFlushStaging(false);
    },
    onError: (err) => {
      showToast(err instanceof Error ? err.message : 'Failed to flush local staging.', 'error');
      setConfirmFlushStaging(false);
    },
  });

  const usage = usageQuery.data;
  const gallery = galleryQuery.data;
  const immichUrl = resolveImmichUrl(metaQuery.data?.immichPublicUrl);

  const usedPercent =
    usage && usage.quotaBytes > 0
      ? Math.min(100, Math.round((usage.totalBytes / usage.quotaBytes) * 100))
      : 0;
  const reservedPercent =
    usage && usage.quotaBytes > 0
      ? Math.min(100 - usedPercent, Math.round((usage.reservedBytes / usage.quotaBytes) * 100))
      : 0;

  const syncTone = gallery?.lastError
    ? 'danger'
    : gallery?.syncInProgress
      ? 'info'
      : gallery?.pending
        ? 'warning'
        : 'success';

  const syncLabel = gallery?.syncInProgress
    ? 'Syncing'
    : gallery?.pending
      ? 'Pending'
      : gallery?.lastError
        ? 'Error'
        : 'Up to date';

  return (
    <div className="space-y-6">
      <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
        <div>
          <h1 className="text-2xl font-bold tracking-tight text-slate-900 dark:text-slate-100">
            Dashboard
          </h1>
          <p className="mt-0.5 text-sm text-slate-500 dark:text-slate-400">
            Private Cloudflare R2 storage &amp; Immich gallery sync
          </p>
        </div>
        <div className="flex flex-wrap gap-2">
          <Link to="/upload">
            <Button>
              <UploadCloud className="h-4 w-4" aria-hidden="true" />
              Upload Photos
            </Button>
          </Link>
          {immichUrl && (
            <Button variant="secondary" onClick={() => void openExternalUrl(immichUrl)}>
              <ExternalLink className="h-4 w-4" aria-hidden="true" />
              Open Immich
            </Button>
          )}
        </div>
      </div>

      {usageQuery.isError && (
        <ErrorBanner
          title="Unable to load storage statistics"
          message={usageQuery.error instanceof Error ? usageQuery.error.message : 'Request failed.'}
          action={
            <Button size="sm" variant="secondary" onClick={() => void usageQuery.refetch()}>
              Retry
            </Button>
          }
        />
      )}

      {usageQuery.isLoading ? (
        <LoadingState label="Loading storage statistics…" />
      ) : usage ? (
        <>
          <div className="grid grid-cols-2 gap-3 sm:gap-4 lg:grid-cols-4">
            <Card className="p-4">
              <div className="flex items-center justify-between text-slate-500 dark:text-slate-400">
                <span className="text-xs font-medium uppercase tracking-wide">Photos</span>
                <Images className="h-4 w-4" aria-hidden="true" />
              </div>
              <p className="mt-2 text-2xl font-bold text-slate-900 dark:text-slate-100">
                {usage.objectCount.toLocaleString()}
              </p>
            </Card>

            <Card className="p-4">
              <div className="flex items-center justify-between text-slate-500 dark:text-slate-400">
                <span className="text-xs font-medium uppercase tracking-wide">Used</span>
                <HardDrive className="h-4 w-4" aria-hidden="true" />
              </div>
              <p className="mt-2 text-2xl font-bold text-slate-900 dark:text-slate-100">
                {formatBytes(usage.totalBytes)}
              </p>
              <p className="mt-0.5 text-xs text-slate-500 dark:text-slate-400">
                {usedPercent}% of quota
              </p>
            </Card>

            <Card className="p-4">
              <div className="flex items-center justify-between text-slate-500 dark:text-slate-400">
                <span className="text-xs font-medium uppercase tracking-wide">Remaining</span>
                <HardDrive className="h-4 w-4" aria-hidden="true" />
              </div>
              <p className="mt-2 text-2xl font-bold text-slate-900 dark:text-slate-100">
                {formatBytes(usage.remainingBytes)}
              </p>
              <p className="mt-0.5 text-xs text-slate-500 dark:text-slate-400">
                Quota {formatBytes(usage.quotaBytes)}
              </p>
            </Card>

            <Card className="p-4">
              <div className="flex items-center justify-between text-slate-500 dark:text-slate-400">
                <span className="text-xs font-medium uppercase tracking-wide">Pending</span>
                <Clock className="h-4 w-4" aria-hidden="true" />
              </div>
              <p className="mt-2 text-2xl font-bold text-slate-900 dark:text-slate-100">
                {usage.pendingUploadCount !== undefined
                  ? usage.pendingUploadCount.toLocaleString()
                  : '—'}
              </p>
              <p className="mt-0.5 text-xs text-slate-500 dark:text-slate-400">
                {formatBytes(usage.reservedBytes)} reserved
              </p>
            </Card>
          </div>

          <Card className="p-5">
            <div className="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
              <div>
                <h2 className="text-sm font-semibold text-slate-900 dark:text-slate-100">
                  Storage Quota
                </h2>
                <p className="text-xs text-slate-500 dark:text-slate-400">
                  {formatBytes(usage.totalBytes)} used of {formatBytes(usage.quotaBytes)} • Cached{' '}
                  {formatRelativeTime(usage.cachedAt)}
                </p>
              </div>
              <Button
                size="sm"
                variant="secondary"
                disabled={refreshUsage.isPending}
                onClick={() => refreshUsage.mutate()}
              >
                <RefreshCw
                  className={`h-3.5 w-3.5 ${refreshUsage.isPending ? 'animate-spin' : ''}`}
                  aria-hidden="true"
                />
                Refresh usage
              </Button>
            </div>
            <div
              className="mt-4 flex h-3 w-full overflow-hidden rounded-full bg-slate-100 dark:bg-slate-800"
              role="progressbar"
              aria-valuenow={usedPercent}
              aria-valuemin={0}
              aria-valuemax={100}
              aria-label="Storage quota used"
            >
              <div
                className="h-full bg-sky-600 transition-all dark:bg-sky-500"
                style={{ width: `${usedPercent}%` }}
              />
              {reservedPercent > 0 && (
                <div
                  className="h-full bg-amber-400 transition-all dark:bg-amber-500"
                  style={{ width: `${reservedPercent}%` }}
                />
              )}
            </div>
          </Card>
        </>
      ) : null}

      <Card className="p-5">
        <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
          <div>
            <div className="flex items-center gap-2.5">
              <h2 className="text-sm font-semibold text-slate-900 dark:text-slate-100">
                Gallery Synchronization
              </h2>
              {gallery && <StatusBadge tone={syncTone}>{syncLabel}</StatusBadge>}
            </div>
            {galleryQuery.isLoading ? (
              <p className="mt-1 text-xs text-slate-500 dark:text-slate-400">Checking sync status…</p>
            ) : galleryQuery.isError ? (
              <p className="mt-1 text-xs text-rose-600 dark:text-rose-400">
                {galleryQuery.error instanceof Error
                  ? galleryQuery.error.message
                  : 'Unable to fetch gallery status.'}
              </p>
            ) : gallery ? (
              <div className="mt-2 space-y-1 text-xs text-slate-600 dark:text-slate-300">
                <p>
                  Last successful sync:{' '}
                  <span className="font-medium text-slate-900 dark:text-slate-100">
                    {formatDateTime(gallery.lastScanCompletedAt)}
                  </span>
                </p>
                {gallery.pendingReason && (
                  <p>
                    Reason: <span className="font-medium">{gallery.pendingReason}</span>
                  </p>
                )}
                {gallery.lastError && (
                  <p className="text-rose-600 dark:text-rose-400">
                    Last error: {gallery.lastError}
                    {gallery.consecutiveFailures > 0
                      ? ` (${gallery.consecutiveFailures} failed attempt${gallery.consecutiveFailures === 1 ? '' : 's'})`
                      : ''}
                  </p>
                )}
              </div>
            ) : null}
          </div>

          <Button
            variant="secondary"
            size="sm"
            disabled={scanGallery.isPending}
            onClick={() => scanGallery.mutate()}
          >
            <RefreshCw
              className={`h-3.5 w-3.5 ${scanGallery.isPending ? 'animate-spin' : ''}`}
              aria-hidden="true"
            />
            Scan Immich &amp; sync albums
          </Button>
        </div>
      </Card>

      {stagingQuery.data?.enabled && (
        <Card className="p-5">
          <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
            <div>
              <div className="flex items-center gap-2.5">
                <h2 className="text-sm font-semibold text-slate-900 dark:text-slate-100">
                  Local-First Staging
                </h2>
                <StatusBadge tone={stagingQuery.data.staging.healthy ? 'success' : 'warning'}>
                  {stagingQuery.data.staging.healthy ? 'Healthy' : 'Attention'}
                </StatusBadge>
              </div>
              <div className="mt-2 space-y-1 text-xs text-slate-600 dark:text-slate-300">
                <p>
                  Disk used:{' '}
                  <span className="font-medium text-slate-900 dark:text-slate-100">
                    {formatBytes(stagingQuery.data.staging.usedBytes)} /{' '}
                    {formatBytes(stagingQuery.data.staging.maxBytes)}
                  </span>
                </p>
                <p>
                  Uploading to R2:{' '}
                  <span className="font-medium">{stagingQuery.data.staging.pendingFiles}</span>
                  {' • '}Ready to flush:{' '}
                  <span className="font-medium">{stagingQuery.data.staging.cleanupPendingFiles}</span>
                  {(stagingQuery.data.staging.tempFiles ?? 0) > 0 && (
                    <>
                      {' • '}Temp:{' '}
                      <span className="font-medium">{stagingQuery.data.staging.tempFiles}</span>
                    </>
                  )}
                  {(stagingQuery.data.staging.failedFiles ?? 0) > 0 && (
                    <>
                      {' • '}Failed:{' '}
                      <span className="font-medium text-rose-600 dark:text-rose-400">
                        {stagingQuery.data.staging.failedFiles}
                      </span>
                    </>
                  )}
                </p>
                <p className="text-[11px] text-slate-500 dark:text-slate-400">
                  Files move into local staging only after R2 verification and stay here until you flush manually.
                </p>
                {stagingQuery.data.staging.unhealthyReason && (
                  <p className="text-amber-600 dark:text-amber-400">
                    {stagingQuery.data.staging.unhealthyReason}
                  </p>
                )}
              </div>
            </div>
            <div className="flex flex-wrap gap-2">
              <Button
                size="sm"
                variant="secondary"
                disabled={verifyStaging.isPending || flushStaging.isPending}
                onClick={() => verifyStaging.mutate()}
              >
                <RefreshCw
                  className={`h-3.5 w-3.5 ${verifyStaging.isPending ? 'animate-spin' : ''}`}
                  aria-hidden="true"
                />
                Verify staging
              </Button>
              <Button
                size="sm"
                variant="secondary"
                disabled={flushStaging.isPending || verifyStaging.isPending}
                onClick={() => setConfirmFlushStaging(true)}
              >
                Flush staging
              </Button>
            </div>
          </div>
        </Card>
      )}

      <ConfirmDialog
        open={confirmFlushStaging}
        destructive={false}
        busy={flushStaging.isPending}
        title="Flush local staging?"
        description="Removes orphaned inactive temp files (protecting pending R2 uploads) and deletes local staged copies that pass live R2 verification. Files not yet verified in R2 stay safely on disk."
        confirmLabel="Flush verified files"
        onCancel={() => {
          if (!flushStaging.isPending) setConfirmFlushStaging(false);
        }}
        onConfirm={() => flushStaging.mutate()}
      />
      {stagingQuery.data?.memory && (
        <Card className="p-5">
          {(() => {
            const mem = stagingQuery.data.memory;
            const sysPct =
              mem.system.totalBytes > 0
                ? Math.min(100, Math.round((mem.system.usedBytes / mem.system.totalBytes) * 100))
                : 0;
            const hist = mem.history ?? [];
            const winLabel = formatWindow(mem.windowSeconds);
            return (
              <div className="space-y-4">
                <div className="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
                  <div className="flex items-center gap-2.5">
                    <Activity className="h-4 w-4 text-sky-600 dark:text-sky-400" aria-hidden="true" />
                    <h2 className="text-sm font-semibold text-slate-900 dark:text-slate-100">
                      Memory &amp; Mount Activity
                    </h2>
                    <StatusBadge tone={mem.leakWarning ? 'warning' : 'success'}>
                      {mem.leakWarning ? 'Check leak' : 'Stable'}
                    </StatusBadge>
                  </div>
                  <div className="flex items-center gap-2 text-xs text-slate-500 dark:text-slate-400">
                    <span>Window: {winLabel} ({hist.length} pts)</span>
                    <Button
                      size="sm"
                      variant="ghost"
                      disabled={stagingQuery.isFetching}
                      onClick={() => void stagingQuery.refetch()}
                    >
                      <RefreshCw
                        className={`h-3.5 w-3.5 ${stagingQuery.isFetching ? 'animate-spin' : ''}`}
                        aria-hidden="true"
                      />
                    </Button>
                  </div>
                </div>

                {!mem.supported ? (
                  <p className="text-xs text-slate-500 dark:text-slate-400">
                    {mem.unavailableMsg || 'Memory telemetry is unavailable on this host.'}
                  </p>
                ) : (
                  <>
                    {mem.leakWarning && (
                      <p className="rounded-lg border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-800 dark:border-amber-800/60 dark:bg-amber-950/40 dark:text-amber-200">
                        {mem.leakWarning}
                      </p>
                    )}

                    <div>
                      <div className="flex items-center justify-between text-xs text-slate-600 dark:text-slate-300">
                        <span>Host RAM</span>
                        <span className="font-medium text-slate-900 dark:text-slate-100">
                          {formatBytes(mem.system.usedBytes)} / {formatBytes(mem.system.totalBytes)} ({sysPct}%)
                        </span>
                      </div>
                      <div className="mt-1.5 h-2 w-full overflow-hidden rounded-full bg-slate-100 dark:bg-slate-800">
                        <div
                          className={`h-full transition-all ${sysPct > 85 ? 'bg-rose-500' : sysPct > 70 ? 'bg-amber-500' : 'bg-sky-600 dark:bg-sky-500'}`}
                          style={{ width: `${sysPct}%` }}
                        />
                      </div>
                      <p className="mt-1 text-[11px] text-slate-500 dark:text-slate-400">
                        Page cache: {formatBytes(mem.system.cachedBytes)}
                        {' • '}Available: {formatBytes(mem.system.availableBytes)}
                        {mem.system.swapTotalBytes > 0 && (
                          <>
                            {' • '}Swap: {formatBytes(mem.system.swapUsedBytes)} /{' '}
                            {formatBytes(mem.system.swapTotalBytes)}
                          </>
                        )}
                      </p>
                    </div>

                    <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                      <div className="rounded-xl border border-slate-200 p-3 dark:border-slate-800">
                        <div className="flex items-center justify-between text-xs">
                          <span className="font-medium text-slate-700 dark:text-slate-200">mergerfs</span>
                          <span className="text-[11px] text-slate-500 dark:text-slate-400">
                            {mem.mergerfs.found ? formatSignedDelta(mem.mergerfs.deltaBytes) : 'not found'}
                          </span>
                        </div>
                        <p className="mt-1 text-lg font-bold text-slate-900 dark:text-slate-100">
                          {mem.mergerfs.found ? formatBytes(mem.mergerfs.rssBytes) : '—'}
                        </p>
                        <p className="text-[11px] text-slate-500 dark:text-slate-400">
                          {mem.mergerfs.found
                            ? `PID ${mem.mergerfs.pid} • ${mem.mergerfs.threads} threads${mem.mergerfs.swapBytes > 0 ? ` • swap ${formatBytes(mem.mergerfs.swapBytes)}` : ''}`
                            : 'Daemon not visible in /proc'}
                        </p>
                        <Sparkline
                          values={hist.map((h) => h.mergerfsRssBytes)}
                          strokeClass="text-sky-600 dark:text-sky-400"
                          label="mergerfs RSS trend"
                        />
                      </div>

                      <div className="rounded-xl border border-slate-200 p-3 dark:border-slate-800">
                        <div className="flex items-center justify-between text-xs">
                          <span className="font-medium text-slate-700 dark:text-slate-200">rclone</span>
                          <span className="text-[11px] text-slate-500 dark:text-slate-400">
                            {mem.rclone.found ? formatSignedDelta(mem.rclone.deltaBytes) : 'not found'}
                          </span>
                        </div>
                        <p className="mt-1 text-lg font-bold text-slate-900 dark:text-slate-100">
                          {mem.rclone.found ? formatBytes(mem.rclone.rssBytes) : '—'}
                        </p>
                        <p className="text-[11px] text-slate-500 dark:text-slate-400">
                          {mem.rclone.found
                            ? `PID ${mem.rclone.pid} • ${mem.rclone.threads} threads${mem.rclone.swapBytes > 0 ? ` • swap ${formatBytes(mem.rclone.swapBytes)}` : ''}`
                            : 'Daemon not visible in /proc'}
                        </p>
                        <Sparkline
                          values={hist.map((h) => h.rcloneRssBytes)}
                          strokeClass="text-emerald-600 dark:text-emerald-400"
                          label="rclone RSS trend"
                        />
                      </div>

                      <div className="rounded-xl border border-slate-200 p-3 dark:border-slate-800">
                        <div className="flex items-center justify-between text-xs">
                          <span className="font-medium text-slate-700 dark:text-slate-200">photo-vault</span>
                          <span className="text-[11px] text-slate-500 dark:text-slate-400">
                            {formatSignedDelta(mem.photoVault.deltaBytes)}
                          </span>
                        </div>
                        <p className="mt-1 text-lg font-bold text-slate-900 dark:text-slate-100">
                          {formatBytes(mem.photoVault.rssBytes)}
                        </p>
                        <p className="text-[11px] text-slate-500 dark:text-slate-400">
                          Heap {formatBytes(mem.photoVault.goHeapAllocBytes)} • {mem.photoVault.goroutines} goroutines
                        </p>
                        <Sparkline
                          values={hist.map((h) => h.photoVaultRssBytes)}
                          strokeClass="text-violet-600 dark:text-violet-400"
                          label="photo-vault RSS trend"
                        />
                      </div>
                    </div>
                    <div className="flex flex-wrap items-center justify-between gap-2 border-t border-slate-100 pt-3 dark:border-slate-800">
                      <p className="text-[11px] text-slate-500 dark:text-slate-400">
                        Releases unused Go heap back to the OS. Linux page cache is reclaimed automatically.
                      </p>
                      <div className="flex flex-wrap gap-2">
                        <Button
                          size="sm"
                          variant="secondary"
                          disabled={flushMemory.isPending}
                          onClick={() => flushMemory.mutate(false)}
                        >
                          Flush memory
                        </Button>
                        <Button
                          size="sm"
                          variant="ghost"
                          disabled={flushMemory.isPending}
                          onClick={() => flushMemory.mutate(true)}
                        >
                          Flush + rclone cache
                        </Button>
                      </div>
                    </div>
                  </>
                )}
              </div>
            );
          })()}
        </Card>
      )}
    </div>
  );
}
