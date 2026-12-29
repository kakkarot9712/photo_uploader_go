import { useEffect } from 'react';
import { NavLink, Outlet, useLocation, useNavigate } from 'react-router-dom';
import {
  Images,
  LayoutDashboard,
  Settings,
  UploadCloud,
  ExternalLink,
  LogOut,
} from 'lucide-react';
import { useQuery } from '@tanstack/react-query';
import { api } from '../api/endpoints';
import { useAuth } from '../hooks/useAuth';
import { useSettings } from '../hooks/useSettings';
import { useUploadQueue } from '../features/uploads/UploadQueueProvider';
import { openExternalUrl } from '../platform/external-links';
import { subscribeBackButton } from '../platform/lifecycle';
import { OfflineBanner } from '../components/OfflineBanner';

const NAV_ITEMS = [
  { to: '/', label: 'Dashboard', icon: LayoutDashboard, end: true },
  { to: '/upload', label: 'Upload', icon: UploadCloud, end: false },
  { to: '/photos', label: 'Photos', icon: Images, end: false },
  { to: '/settings', label: 'Settings', icon: Settings, end: false },
];

export function AppLayout() {
  const { session, logout } = useAuth();
  const { resolveImmichUrl } = useSettings();
  const { counts, isRunning } = useUploadQueue();
  const navigate = useNavigate();
  const location = useLocation();

  const { data: meta } = useQuery({
    queryKey: ['app-meta'],
    queryFn: api.meta,
    staleTime: 10 * 60 * 1000,
  });

  const immichUrl = resolveImmichUrl(meta?.immichPublicUrl);

  // Android hardware back button handling.
  useEffect(() => {
    return subscribeBackButton(() => {
      if (location.pathname !== '/') {
        navigate(-1);
        return true;
      }
      return false;
    });
  }, [location.pathname, navigate]);

  return (
    <div className="flex min-h-screen flex-col bg-slate-50 md:flex-row dark:bg-slate-950">
      {/* Desktop sidebar */}
      <aside className="hidden md:flex md:w-60 md:shrink-0 md:flex-col md:border-r md:border-slate-200 md:bg-white dark:md:border-slate-800 dark:md:bg-slate-900">
        <div className="flex h-16 items-center gap-2.5 border-b border-slate-200 px-5 dark:border-slate-800">
          <img src="/favicon.svg" alt="" className="h-8 w-8 rounded-lg" />
          <div className="min-w-0">
            <p className="truncate text-sm font-semibold text-slate-900 dark:text-slate-100">
              Photo Vault
            </p>
            <p className="truncate text-xs text-slate-500 dark:text-slate-400">
              {session?.username ?? 'Admin'}
            </p>
          </div>
        </div>

        <nav className="flex-1 space-y-1 p-3" aria-label="Primary">
          {NAV_ITEMS.map(({ to, label, icon: Icon, end }) => (
            <NavLink
              key={to}
              to={to}
              end={end}
              className={({ isActive }) =>
                `flex items-center justify-between rounded-lg px-3 py-2.5 text-sm font-medium transition-colors ${
                  isActive
                    ? 'bg-sky-50 text-sky-700 dark:bg-sky-950/60 dark:text-sky-300'
                    : 'text-slate-600 hover:bg-slate-100 hover:text-slate-900 dark:text-slate-300 dark:hover:bg-slate-800 dark:hover:text-slate-100'
                }`
              }
            >
              <span className="flex items-center gap-2.5">
                <Icon className="h-4 w-4" aria-hidden="true" />
                {label}
              </span>
              {to === '/upload' && (isRunning || counts.queued > 0) && (
                <span className="rounded-full bg-sky-600 px-2 py-0.5 text-[11px] font-semibold text-white">
                  {counts.active + counts.queued}
                </span>
              )}
            </NavLink>
          ))}
        </nav>

        <div className="space-y-1 border-t border-slate-200 p-3 dark:border-slate-800">
          {immichUrl && (
            <button
              type="button"
              onClick={() => void openExternalUrl(immichUrl)}
              className="flex w-full items-center gap-2.5 rounded-lg px-3 py-2 text-sm font-medium text-slate-600 transition-colors hover:bg-slate-100 hover:text-slate-900 dark:text-slate-300 dark:hover:bg-slate-800"
            >
              <ExternalLink className="h-4 w-4" aria-hidden="true" />
              Open Immich
            </button>
          )}
          <button
            type="button"
            onClick={() => void logout()}
            className="flex w-full items-center gap-2.5 rounded-lg px-3 py-2 text-sm font-medium text-slate-600 transition-colors hover:bg-rose-50 hover:text-rose-700 dark:text-slate-300 dark:hover:bg-rose-950/40 dark:hover:text-rose-300"
          >
            <LogOut className="h-4 w-4" aria-hidden="true" />
            Sign out
          </button>
        </div>
      </aside>

      {/* Main area */}
      <div className="flex min-w-0 flex-1 flex-col">
        <header className="sticky top-0 z-20 flex items-center justify-between border-b border-slate-200 bg-white/95 pt-[calc(0.75rem+var(--safe-top))] pr-[calc(1rem+var(--safe-right))] pb-3 pl-[calc(1rem+var(--safe-left))] backdrop-blur md:hidden dark:border-slate-800 dark:bg-slate-900/95">
          <div className="flex items-center gap-2">
            <img src="/favicon.svg" alt="" className="h-7 w-7 rounded-md" />
            <span className="text-sm font-semibold text-slate-900 dark:text-slate-100">
              Photo Vault
            </span>
          </div>
          {immichUrl && (
            <button
              type="button"
              onClick={() => void openExternalUrl(immichUrl)}
              className="inline-flex items-center gap-1.5 rounded-lg border border-slate-200 px-2.5 py-1.5 text-xs font-medium text-slate-700 dark:border-slate-700 dark:text-slate-200"
            >
              Immich
              <ExternalLink className="h-3.5 w-3.5" aria-hidden="true" />
            </button>
          )}
        </header>

        <OfflineBanner />

        <main className="mx-auto w-full max-w-5xl flex-1 pt-5 pr-[calc(1rem+var(--safe-right))] pb-[calc(6rem+var(--safe-bottom))] pl-[calc(1rem+var(--safe-left))] md:py-8 md:pr-[calc(2rem+var(--safe-right))] md:pl-[calc(2rem+var(--safe-left))]">
          <Outlet />
        </main>

        {/* Mobile bottom navigation */}
        <nav
          aria-label="Mobile navigation"
          className="safe-pb safe-px fixed right-0 bottom-0 left-0 z-30 border-t border-slate-200 bg-white/95 backdrop-blur md:hidden dark:border-slate-800 dark:bg-slate-900/95"
        >
          <div className="grid grid-cols-4">
            {NAV_ITEMS.map(({ to, label, icon: Icon, end }) => (
              <NavLink
                key={to}
                to={to}
                end={end}
                className={({ isActive }) =>
                  `relative flex flex-col items-center justify-center gap-1 py-2.5 text-[11px] font-medium transition-colors ${
                    isActive
                      ? 'text-sky-600 dark:text-sky-400'
                      : 'text-slate-500 dark:text-slate-400'
                  }`
                }
              >
                <span className="relative">
                  <Icon className="h-5 w-5" aria-hidden="true" />
                  {to === '/upload' && (isRunning || counts.queued > 0) && (
                    <span className="absolute -top-1 -right-2 h-2 w-2 rounded-full bg-sky-500" />
                  )}
                </span>
                <span>{label}</span>
              </NavLink>
            ))}
          </div>
        </nav>
      </div>
    </div>
  );
}
