import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  ExternalLink,
  LogOut,
  Monitor,
  Moon,
  RefreshCw,
  Sun,
} from 'lucide-react';
import { api } from '../api/endpoints';
import { resolveApiBaseUrl } from '../api/client';
import { Button } from '../components/Button';
import { Card } from '../components/Card';
import { useAuth } from '../hooks/useAuth';
import {
  MAX_UPLOAD_CONCURRENCY,
  MIN_UPLOAD_CONCURRENCY,
  useSettings,
} from '../hooks/useSettings';
import { useTheme, type ThemeMode } from '../hooks/useTheme';
import { useToast } from '../hooks/useToast';
import { getPlatform } from '../platform';
import { openExternalUrl } from '../platform/external-links';
import { formatBytes } from '../utils/format';

const THEME_OPTIONS: { value: ThemeMode; label: string; icon: typeof Sun }[] = [
  { value: 'light', label: 'Light', icon: Sun },
  { value: 'dark', label: 'Dark', icon: Moon },
  { value: 'system', label: 'System', icon: Monitor },
];

export function SettingsPage() {
  const { logout, session } = useAuth();
  const { theme, setTheme } = useTheme();
  const {
    concurrency,
    setConcurrency,
    immichUrlOverride,
    setImmichUrlOverride,
    serverBaseUrl,
    setServerBaseUrl,
    resolveImmichUrl,
  } = useSettings();
  const { showToast } = useToast();
  const queryClient = useQueryClient();

  const { data: meta } = useQuery({
    queryKey: ['app-meta'],
    queryFn: api.meta,
    staleTime: 10 * 60 * 1000,
  });

  const [immichDraft, setImmichDraft] = useState(immichUrlOverride);
  const [serverDraft, setServerDraft] = useState(serverBaseUrl);

  const scanMutation = useMutation({
    mutationFn: api.triggerGalleryScan,
    onSuccess: (data) => {
      queryClient.setQueryData(['gallery-status'], data.status);
      showToast('Immich gallery scan queued.', 'success');
    },
    onError: (err) => {
      showToast(err instanceof Error ? err.message : 'Failed to trigger scan.', 'error');
    },
  });

  const effectiveImmichUrl = resolveImmichUrl(meta?.immichPublicUrl);
  const effectiveApiUrl = resolveApiBaseUrl() || 'Same-origin (self-hosted)';

  return (
    <div className="space-y-6">
      <div>
        <h1 className="text-2xl font-bold tracking-tight text-slate-900 dark:text-slate-100">
          Settings
        </h1>
        <p className="mt-0.5 text-sm text-slate-500 dark:text-slate-400">
          Appearance, upload preferences, gallery integration, and connection info
        </p>
      </div>

      {/* Theme */}
      <Card className="p-5">
        <h2 className="text-sm font-semibold text-slate-900 dark:text-slate-100">Appearance</h2>
        <p className="mt-0.5 text-xs text-slate-500 dark:text-slate-400">
          Choose light, dark, or match your device theme.
        </p>
        <div className="mt-3 grid grid-cols-3 gap-2 sm:max-w-sm">
          {THEME_OPTIONS.map(({ value, label, icon: Icon }) => (
            <button
              key={value}
              type="button"
              onClick={() => setTheme(value)}
              className={`flex items-center justify-center gap-2 rounded-lg border px-3 py-2.5 text-sm font-medium transition-colors ${
                theme === value
                  ? 'border-sky-500 bg-sky-50 text-sky-700 dark:border-sky-500 dark:bg-sky-950/60 dark:text-sky-300'
                  : 'border-slate-200 text-slate-600 hover:bg-slate-50 dark:border-slate-700 dark:text-slate-300 dark:hover:bg-slate-800'
              }`}
            >
              <Icon className="h-4 w-4" aria-hidden="true" />
              {label}
            </button>
          ))}
        </div>
      </Card>

      {/* Upload concurrency */}
      <Card className="p-5">
        <div className="flex items-center justify-between">
          <div>
            <h2 className="text-sm font-semibold text-slate-900 dark:text-slate-100">
              Simultaneous uploads
            </h2>
            <p className="mt-0.5 text-xs text-slate-500 dark:text-slate-400">
              Bounded concurrent direct-to-R2 PUT transfers (default 4).
            </p>
          </div>
          <span className="rounded-lg bg-slate-100 px-3 py-1 text-sm font-bold text-slate-900 dark:bg-slate-800 dark:text-slate-100">
            {concurrency}
          </span>
        </div>
        <input
          type="range"
          min={MIN_UPLOAD_CONCURRENCY}
          max={MAX_UPLOAD_CONCURRENCY}
          step={1}
          value={concurrency}
          aria-label="Simultaneous uploads"
          onChange={(e) => setConcurrency(Number(e.target.value))}
          className="mt-4 w-full accent-sky-600"
        />
        <div className="mt-1 flex justify-between text-[11px] text-slate-400">
          <span>{MIN_UPLOAD_CONCURRENCY}</span>
          <span>4 (default)</span>
          <span>{MAX_UPLOAD_CONCURRENCY}</span>
        </div>
      </Card>

      {/* Immich Gallery */}
      <Card className="space-y-4 p-5">
        <div>
          <h2 className="text-sm font-semibold text-slate-900 dark:text-slate-100">
            Immich Gallery
          </h2>
          <p className="mt-0.5 text-xs text-slate-500 dark:text-slate-400">
            Override the link to your private Immich gallery (HTTP or HTTPS URL).
          </p>
        </div>

        <div className="flex flex-col gap-2 sm:flex-row">
          <input
            type="url"
            placeholder={meta?.immichPublicUrl || 'http://192.168.1.10:2283'}
            value={immichDraft}
            onChange={(e) => setImmichDraft(e.target.value)}
            className="block flex-1 rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-900 placeholder:text-slate-400 focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20 focus:outline-none dark:border-slate-700 dark:bg-slate-950 dark:text-slate-100"
          />
          <Button
            variant="secondary"
            onClick={() => {
              setImmichUrlOverride(immichDraft);
              showToast('Immich URL preference saved.', 'success');
            }}
          >
            Save URL
          </Button>
        </div>

        <div className="flex flex-wrap gap-2">
          <Button
            size="sm"
            variant="secondary"
            disabled={scanMutation.isPending}
            onClick={() => scanMutation.mutate()}
          >
            <RefreshCw
              className={`h-3.5 w-3.5 ${scanMutation.isPending ? 'animate-spin' : ''}`}
              aria-hidden="true"
            />
            Scan Immich &amp; sync albums
          </Button>
          {effectiveImmichUrl && (
            <Button
              size="sm"
              variant="ghost"
              onClick={() => void openExternalUrl(effectiveImmichUrl)}
            >
              <ExternalLink className="h-3.5 w-3.5" aria-hidden="true" />
              Open Immich
            </Button>
          )}
        </div>
      </Card>

      {/* Connection & Backend Info */}
      <Card className="space-y-4 p-5">
        <div>
          <h2 className="text-sm font-semibold text-slate-900 dark:text-slate-100">
            Backend Connection
          </h2>
          <p className="mt-0.5 text-xs text-slate-500 dark:text-slate-400">
            Leave blank for self-hosted same-origin mode. Set an HTTP or HTTPS backend URL for
            external hosting or mobile apps.
          </p>
        </div>

        <div className="flex flex-col gap-2 sm:flex-row">
          <input
            type="text"
            inputMode="url"
            autoCapitalize="none"
            autoCorrect="off"
            placeholder="http://192.168.1.10:8080 or https://pi.tailnet.ts.net"
            value={serverDraft}
            onChange={(e) => setServerDraft(e.target.value)}
            className="block flex-1 rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-900 placeholder:text-slate-400 focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20 focus:outline-none dark:border-slate-700 dark:bg-slate-950 dark:text-slate-100"
          />
          <Button
            variant="secondary"
            onClick={() => {
              setServerBaseUrl(serverDraft);
              showToast('Backend URL saved. Reload or sign in again to apply.', 'info');
            }}
          >
            Save
          </Button>
        </div>

        <dl className="grid grid-cols-1 gap-2 border-t border-slate-100 pt-4 text-xs sm:grid-cols-2 dark:border-slate-800">
          <div>
            <dt className="text-slate-500 dark:text-slate-400">Active API endpoint</dt>
            <dd className="truncate font-medium text-slate-900 dark:text-slate-100">
              {effectiveApiUrl}
            </dd>
          </div>
          <div>
            <dt className="text-slate-500 dark:text-slate-400">Platform</dt>
            <dd className="font-medium capitalize text-slate-900 dark:text-slate-100">
              {getPlatform()}
            </dd>
          </div>
          <div>
            <dt className="text-slate-500 dark:text-slate-400">Backend version</dt>
            <dd className="font-medium text-slate-900 dark:text-slate-100">
              {meta?.version ?? '—'}
            </dd>
          </div>
          <div>
            <dt className="text-slate-500 dark:text-slate-400">Frontend version</dt>
            <dd className="font-medium text-slate-900 dark:text-slate-100">1.0.0</dd>
          </div>
          {meta && (
            <>
              <div>
                <dt className="text-slate-500 dark:text-slate-400">Max file size</dt>
                <dd className="font-medium text-slate-900 dark:text-slate-100">
                  {formatBytes(meta.maxUploadSizeBytes)}
                </dd>
              </div>
              <div>
                <dt className="text-slate-500 dark:text-slate-400">Max batch size</dt>
                <dd className="font-medium text-slate-900 dark:text-slate-100">
                  {meta.maxBatchSize} files
                </dd>
              </div>
            </>
          )}
        </dl>
      </Card>

      {/* Account / Logout */}
      <Card className="flex flex-col gap-3 p-5 sm:flex-row sm:items-center sm:justify-between">
        <div>
          <h2 className="text-sm font-semibold text-slate-900 dark:text-slate-100">Session</h2>
          <p className="mt-0.5 text-xs text-slate-500 dark:text-slate-400">
            Signed in as <span className="font-medium">{session?.username ?? 'admin'}</span>
          </p>
        </div>
        <Button variant="danger" size="sm" onClick={() => void logout()}>
          <LogOut className="h-4 w-4" aria-hidden="true" />
          Sign out
        </Button>
      </Card>
    </div>
  );
}
