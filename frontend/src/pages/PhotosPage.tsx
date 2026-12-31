import { useMemo, useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  ChevronRight,
  Download,
  Folder,
  Images,
  RefreshCw,
  Search,
  Trash2,
} from 'lucide-react';
import { api } from '../api/endpoints';
import { Button } from '../components/Button';
import { Card } from '../components/Card';
import { ConfirmDialog } from '../components/ConfirmDialog';
import { EmptyState } from '../components/EmptyState';
import { ErrorBanner } from '../components/ErrorBanner';
import { LoadingState } from '../components/LoadingState';
import { useToast } from '../hooks/useToast';
import { triggerDirectDownload } from '../platform/external-links';
import type { PhotoView } from '../types/api';
import { folderLabel, formatBytes, formatDateTime } from '../utils/format';

const PAGE_SIZE = 50;

export function PhotosPage() {
  const queryClient = useQueryClient();
  const { showToast } = useToast();

  const [folder, setFolder] = useState('');
  const [browseFolders, setBrowseFolders] = useState(false);
  const [searchInput, setSearchInput] = useState('');
  const [activeQuery, setActiveQuery] = useState('');
  const [cursorHistory, setCursorHistory] = useState<string[]>([]);
  const currentCursor = cursorHistory[cursorHistory.length - 1] ?? '';

  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set());
  const [deleteTarget, setDeleteTarget] = useState<
    | { mode: 'single'; photo: PhotoView }
    | { mode: 'bulk'; ids: string[] }
    | { mode: 'folder'; folderPath: string }
    | null
  >(null);
  const [bulkDeleting, setBulkDeleting] = useState(false);

  const photosQuery = useQuery({
    queryKey: ['photos', folder, browseFolders, activeQuery, currentCursor],
    queryFn: () =>
      api.listPhotos({
        limit: PAGE_SIZE,
        cursor: currentCursor || undefined,
        folder: folder || undefined,
        delimiter: browseFolders && !activeQuery,
        q: activeQuery || undefined,
      }),
  });

  const data = photosQuery.data;
  const photos = data?.photos ?? [];
  const folders = data?.folders ?? [];

  const breadcrumbs = useMemo(() => {
    if (!folder) return [];
    const parts = folder.replace(/\/+$/, '').split('/').filter(Boolean);
    return parts.map((label, idx) => ({
      label,
      path: `${parts.slice(0, idx + 1).join('/')}/`,
    }));
  }, [folder]);

  const navigateFolder = (nextFolder: string) => {
    setFolder(nextFolder);
    setCursorHistory([]);
    setSelectedIds(new Set());
  };

  const applySearch = () => {
    setActiveQuery(searchInput.trim());
    setCursorHistory([]);
    setSelectedIds(new Set());
  };

  const toggleSelect = (id: string) => {
    setSelectedIds((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  const toggleSelectAll = () => {
    if (selectedIds.size === photos.length && photos.length > 0) {
      setSelectedIds(new Set());
    } else {
      setSelectedIds(new Set(photos.map((p) => p.photoId)));
    }
  };

  const downloadMutation = useMutation({
    mutationFn: async (photo: PhotoView) => {
      const res = await api.getPhotoDownload(photo.photoId);
      await triggerDirectDownload(res.downloadUrl, photo.filename);
    },
    onError: (err) => {
      showToast(err instanceof Error ? err.message : 'Download failed.', 'error');
    },
  });

  const handleConfirmDelete = async () => {
    if (!deleteTarget) return;
    setBulkDeleting(true);
    try {
      if (deleteTarget.mode === 'folder') {
        const target = deleteTarget.folderPath;
        try {
          const res = await api.deleteFolder(target);
          if (res.failedCount > 0) {
            showToast(
              `Deleted ${res.deletedCount} file${res.deletedCount === 1 ? '' : 's'} from "${folderLabel(target)}", ${res.failedCount} failed.`,
              'warning',
            );
          } else if (res.hasMore) {
            showToast(
              `Deleted ${res.deletedCount} files from "${folderLabel(target)}". Delete again to remove remaining files.`,
              'warning',
            );
          } else {
            showToast(
              `Deleted folder "${folderLabel(target)}" (${res.deletedCount} file${res.deletedCount === 1 ? '' : 's'}).`,
              'success',
            );
          }
          if (folder === target && !res.hasMore && res.failedCount === 0) {
            const parts = target.replace(/\/+$/, '').split('/').filter(Boolean);
            parts.pop();
            navigateFolder(parts.length > 0 ? `${parts.join('/')}/` : '');
          }
        } catch (err) {
          showToast(err instanceof Error ? err.message : 'Failed to delete folder.', 'error');
        }
        await Promise.all([
          queryClient.invalidateQueries({ queryKey: ['photos'] }),
          queryClient.invalidateQueries({ queryKey: ['photo-folders'] }),
          queryClient.invalidateQueries({ queryKey: ['storage-usage'] }),
          queryClient.invalidateQueries({ queryKey: ['gallery-status'] }),
        ]);
        return;
      }

      const ids =
        deleteTarget.mode === 'single' ? [deleteTarget.photo.photoId] : deleteTarget.ids;

      let deletedCount = 0;
      let failedCount = 0;
      for (const id of ids) {
        try {
          await api.deletePhoto(id);
          deletedCount++;
        } catch {
          failedCount++;
        }
      }

      if (deletedCount > 0) {
        showToast(
          `Deleted ${deletedCount} photo${deletedCount === 1 ? '' : 's'}.`,
          failedCount > 0 ? 'warning' : 'success',
        );
      }
      if (failedCount > 0) {
        showToast(
          `Failed to delete ${failedCount} photo${failedCount === 1 ? '' : 's'}.`,
          'error',
        );
      }

      setSelectedIds(new Set());
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['photos'] }),
        queryClient.invalidateQueries({ queryKey: ['storage-usage'] }),
        queryClient.invalidateQueries({ queryKey: ['gallery-status'] }),
      ]);
    } finally {
      setBulkDeleting(false);
      setDeleteTarget(null);
    }
  };

  const allSelected = photos.length > 0 && selectedIds.size === photos.length;

  return (
    <div className="space-y-5">
      <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
        <div>
          <h1 className="text-2xl font-bold tracking-tight text-slate-900 dark:text-slate-100">
            Photos
          </h1>
          <p className="mt-0.5 text-sm text-slate-500 dark:text-slate-400">
            Manage stored originals. Browse thumbnails and albums in Immich.
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {selectedIds.size > 0 && (
            <Button
              size="sm"
              variant="danger"
              onClick={() =>
                setDeleteTarget({ mode: 'bulk', ids: Array.from(selectedIds) })
              }
            >
              <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
              Delete ({selectedIds.size})
            </Button>
          )}
          {folder && (
            <Button
              size="sm"
              variant="ghost"
              onClick={() => setDeleteTarget({ mode: 'folder', folderPath: folder })}
              className="text-rose-600 hover:bg-rose-50 dark:text-rose-400 dark:hover:bg-rose-950/40"
            >
              <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
              Delete folder
            </Button>
          )}
          <Button
            size="sm"
            variant="secondary"
            onClick={() => void photosQuery.refetch()}
            disabled={photosQuery.isFetching}
          >
            <RefreshCw
              className={`h-3.5 w-3.5 ${photosQuery.isFetching ? 'animate-spin' : ''}`}
              aria-hidden="true"
            />
            Refresh
          </Button>
        </div>
      </div>

      {/* Search & breadcrumbs */}
      <Card className="p-3.5">
        <form
          className="flex gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            applySearch();
          }}
        >
          <div className="relative flex-1">
            <Search
              className="pointer-events-none absolute top-1/2 left-3 h-4 w-4 -translate-y-1/2 text-slate-400"
              aria-hidden="true"
            />
            <input
              type="search"
              placeholder="Search by filename…"
              value={searchInput}
              onChange={(e) => setSearchInput(e.target.value)}
              className="block w-full rounded-lg border border-slate-300 bg-white py-2 pr-3 pl-9 text-sm text-slate-900 placeholder:text-slate-400 focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20 focus:outline-none dark:border-slate-700 dark:bg-slate-950 dark:text-slate-100"
            />
          </div>
          <Button type="submit" variant="secondary">
            Search
          </Button>
          {activeQuery && (
            <Button
              variant="ghost"
              onClick={() => {
                setSearchInput('');
                setActiveQuery('');
                setCursorHistory([]);
              }}
            >
              Clear
            </Button>
          )}
        </form>

        <div className="mt-3 flex flex-wrap items-center justify-between gap-2 text-xs text-slate-600 dark:text-slate-400">
          <div className="flex flex-wrap items-center gap-1">
            <button
              type="button"
              onClick={() => navigateFolder('')}
              className={`rounded px-1.5 py-0.5 font-medium hover:bg-slate-100 dark:hover:bg-slate-800 ${
                !folder ? 'text-sky-700 dark:text-sky-400' : ''
              }`}
            >
              Root
            </button>
            {breadcrumbs.map((crumb) => (
              <span key={crumb.path} className="inline-flex items-center gap-1">
                <ChevronRight className="h-3.5 w-3.5 opacity-60" aria-hidden="true" />
                <button
                  type="button"
                  onClick={() => navigateFolder(crumb.path)}
                  className={`rounded px-1.5 py-0.5 font-medium hover:bg-slate-100 dark:hover:bg-slate-800 ${
                    folder === crumb.path ? 'text-sky-700 dark:text-sky-400' : ''
                  }`}
                >
                  {crumb.label}
                </button>
              </span>
            ))}
          </div>
          {!activeQuery && (
            <button
              type="button"
              onClick={() => {
                setBrowseFolders((v) => !v);
                setCursorHistory([]);
                setSelectedIds(new Set());
              }}
              className="inline-flex items-center gap-1.5 rounded-md border border-slate-200 px-2.5 py-1 font-medium text-slate-700 hover:bg-slate-50 dark:border-slate-700 dark:text-slate-200 dark:hover:bg-slate-800"
            >
              <Folder className="h-3.5 w-3.5" aria-hidden="true" />
              {browseFolders ? 'Show all photos' : 'Browse folders'}
            </button>
          )}
        </div>
      </Card>

      {photosQuery.isError && (
        <ErrorBanner
          title="Unable to load photos"
          message={photosQuery.error instanceof Error ? photosQuery.error.message : 'Request failed.'}
          action={
            <Button size="sm" variant="secondary" onClick={() => void photosQuery.refetch()}>
              Retry
            </Button>
          }
        />
      )}

      {/* Folder chips */}
      {folders.length > 0 && !activeQuery && (
        <div className="flex flex-wrap gap-2">
          {folders.map((f) => (
            <div
              key={f}
              className="inline-flex items-center overflow-hidden rounded-lg border border-slate-200 bg-white transition-colors hover:border-sky-300 dark:border-slate-800 dark:bg-slate-900 dark:hover:border-sky-700"
            >
              <button
                type="button"
                onClick={() => navigateFolder(f)}
                className="inline-flex items-center gap-2 px-3 py-2 text-sm font-medium text-slate-700 hover:bg-sky-50 dark:text-slate-200 dark:hover:bg-sky-950/40"
              >
                <Folder className="h-4 w-4 text-sky-500" aria-hidden="true" />
                {folderLabel(f)}
              </button>
              <button
                type="button"
                aria-label={`Delete folder ${folderLabel(f)}`}
                onClick={() => setDeleteTarget({ mode: 'folder', folderPath: f })}
                className="border-l border-slate-200 px-2 py-2 text-slate-400 transition-colors hover:bg-rose-50 hover:text-rose-600 dark:border-slate-800 dark:hover:bg-rose-950/40 dark:hover:text-rose-400"
              >
                <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
              </button>
            </div>
          ))}
        </div>
      )}

      {photosQuery.isLoading ? (
        <LoadingState label="Loading photos…" />
      ) : photos.length === 0 ? (
        browseFolders && folders.length > 0 && !activeQuery ? (
          <p className="rounded-xl border border-slate-200 bg-white/60 px-4 py-6 text-center text-sm text-slate-500 dark:border-slate-800 dark:bg-slate-900/50 dark:text-slate-400">
            Select a folder above to view photos inside it.
          </p>
        ) : (
          <EmptyState
            icon={<Images className="h-6 w-6" aria-hidden="true" />}
            title={activeQuery ? 'No matching photos' : 'No photos in this folder'}
            description={
              activeQuery
                ? `No filenames matched "${activeQuery}".`
                : 'Upload photos to see them listed here.'
            }
          />
        )
      ) : (
        <Card className="overflow-hidden">
          <div className="flex items-center justify-between border-b border-slate-100 px-4 py-2.5 text-xs text-slate-500 dark:border-slate-800 dark:text-slate-400">
            <label className="inline-flex cursor-pointer items-center gap-2 font-medium">
              <input
                type="checkbox"
                checked={allSelected}
                onChange={toggleSelectAll}
                className="h-4 w-4 rounded border-slate-300 text-sky-600 focus:ring-sky-500"
              />
              <span>
                {selectedIds.size > 0
                  ? `${selectedIds.size} selected`
                  : `Select all (${photos.length})`}
              </span>
            </label>
          </div>

          <ul className="divide-y divide-slate-100 dark:divide-slate-800">
            {photos.map((photo) => {
              const checked = selectedIds.has(photo.photoId);
              return (
                <li
                  key={photo.photoId}
                  className="flex flex-col gap-2 px-4 py-3 sm:flex-row sm:items-center sm:justify-between"
                >
                  <div className="flex min-w-0 items-start gap-3 sm:items-center">
                    <input
                      type="checkbox"
                      aria-label={`Select ${photo.filename}`}
                      checked={checked}
                      onChange={() => toggleSelect(photo.photoId)}
                      className="mt-1 h-4 w-4 shrink-0 rounded border-slate-300 text-sky-600 focus:ring-sky-500 sm:mt-0"
                    />
                    <div className="min-w-0 flex-1">
                      <p className="truncate text-sm font-medium text-slate-900 dark:text-slate-100">
                        {photo.filename}
                      </p>
                      <p className="truncate text-xs text-slate-500 dark:text-slate-400">
                        {formatBytes(photo.size)} • {formatDateTime(photo.lastModified)}
                      </p>
                    </div>
                  </div>

                  <div className="flex shrink-0 items-center gap-1.5 pl-7 sm:pl-0">
                    <Button
                      size="sm"
                      variant="secondary"
                      aria-label={`Download ${photo.filename}`}
                      onClick={() => downloadMutation.mutate(photo)}
                    >
                      <Download className="h-3.5 w-3.5" aria-hidden="true" />
                      Download
                    </Button>
                    <Button
                      size="sm"
                      variant="ghost"
                      aria-label={`Delete ${photo.filename}`}
                      onClick={() => setDeleteTarget({ mode: 'single', photo })}
                      className="text-rose-600 hover:bg-rose-50 dark:text-rose-400 dark:hover:bg-rose-950/40"
                    >
                      <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                    </Button>
                  </div>
                </li>
              );
            })}
          </ul>
        </Card>
      )}

      {/* Pagination */}
      {(cursorHistory.length > 0 || data?.hasMore) && (
        <div className="flex items-center justify-between">
          <Button
            size="sm"
            variant="secondary"
            disabled={cursorHistory.length === 0}
            onClick={() => {
              setCursorHistory((prev) => prev.slice(0, -1));
              setSelectedIds(new Set());
            }}
          >
            Previous page
          </Button>
          <span className="text-xs text-slate-500 dark:text-slate-400">
            Page {cursorHistory.length + 1}
          </span>
          <Button
            size="sm"
            variant="secondary"
            disabled={!data?.hasMore || !data?.nextContinuationToken}
            onClick={() => {
              if (!data?.nextContinuationToken) return;
              setCursorHistory((prev) => [...prev, data.nextContinuationToken!]);
              setSelectedIds(new Set());
            }}
          >
            Next page
          </Button>
        </div>
      )}

      <ConfirmDialog
        open={deleteTarget !== null}
        destructive
        busy={bulkDeleting}
        title={
          deleteTarget?.mode === 'folder'
            ? `Delete folder "${folderLabel(deleteTarget.folderPath)}"?`
            : deleteTarget?.mode === 'bulk'
              ? `Delete ${deleteTarget.ids.length} photos?`
              : 'Delete photo?'
        }
        description={
          deleteTarget?.mode === 'folder'
            ? `This permanently deletes all photos and subfolders inside "${deleteTarget.folderPath}" from Cloudflare R2 and schedules an Immich gallery refresh.`
            : deleteTarget?.mode === 'bulk'
              ? `This permanently deletes ${deleteTarget.ids.length} original files from Cloudflare R2 and schedules an Immich gallery refresh.`
              : deleteTarget
                ? `This permanently deletes "${deleteTarget.photo.filename}" from Cloudflare R2 and schedules an Immich gallery refresh.`
                : ''
        }
        confirmLabel="Delete permanently"
        onCancel={() => {
          if (!bulkDeleting) setDeleteTarget(null);
        }}
        onConfirm={() => void handleConfirmDelete()}
      />
    </div>
  );
}
