import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import {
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
import { ErrorBanner } from '../components/ErrorBanner';
import { LoadingState } from '../components/LoadingState';
import { StatusBadge } from '../components/StatusBadge';
import { useSettings } from '../hooks/useSettings';
import { useToast } from '../hooks/useToast';
import { openExternalUrl } from '../platform/external-links';
import { formatBytes, formatDateTime, formatRelativeTime } from '../utils/format';

export function DashboardPage() {
  const queryClient = useQueryClient();
  const { showToast } = useToast();
  const { resolveImmichUrl } = useSettings();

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
    enabled: metaQuery.data?.localStagingEnabled === true,
    refetchInterval: (query) => {
      const s = query.state.data?.staging;
      if (s && (s.pendingFiles > 0 || s.processingFiles > 0 || s.cleanupPendingFiles > 0)) {
        return 5_000;
      }
      return 30_000;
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
            Sync Immich now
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
                  Pending: <span className="font-medium">{stagingQuery.data.staging.pendingFiles}</span>
                  {' • '}Processing in Immich:{' '}
                  <span className="font-medium">{stagingQuery.data.staging.processingFiles}</span>
                  {' • '}Cleanup pending:{' '}
                  <span className="font-medium">{stagingQuery.data.staging.cleanupPendingFiles}</span>
                  {(stagingQuery.data.staging.retainedFiles ?? 0) > 0 && (
                    <>
                      {' • '}Retained:{' '}
                      <span className="font-medium">{stagingQuery.data.staging.retainedFiles}</span>
                    </>
                  )}
                </p>
                {stagingQuery.data.staging.unhealthyReason && (
                  <p className="text-amber-600 dark:text-amber-400">
                    {stagingQuery.data.staging.unhealthyReason}
                  </p>
                )}
              </div>
            </div>
          </div>
        </Card>
      )}
    </div>
  );
}
