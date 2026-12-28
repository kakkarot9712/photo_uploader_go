import { RefreshCw, X } from 'lucide-react';
import { useRegisterSW } from 'virtual:pwa-register/react';
import { isNativePlatform } from '../platform';
import { Button } from './Button';

export function PwaUpdatePrompt() {
  if (isNativePlatform()) {
    return null;
  }
  return <PwaUpdateBannerInner />;
}

function PwaUpdateBannerInner() {
  const {
    needRefresh: [needRefresh, setNeedRefresh],
    updateServiceWorker,
  } = useRegisterSW();

  if (!needRefresh) return null;

  return (
    <div
      role="status"
      className="fixed right-4 bottom-20 left-4 z-40 mx-auto flex max-w-md items-center justify-between gap-3 rounded-xl border border-sky-200 bg-white p-3.5 shadow-lg md:bottom-5 md:left-auto dark:border-sky-800 dark:bg-slate-900"
    >
      <div className="flex items-center gap-2.5 text-sm">
        <RefreshCw className="h-4 w-4 shrink-0 text-sky-600 dark:text-sky-400" aria-hidden="true" />
        <span className="font-medium text-slate-900 dark:text-slate-100">
          Update available
        </span>
      </div>
      <div className="flex items-center gap-1.5">
        <Button size="sm" onClick={() => void updateServiceWorker(true)}>
          Reload
        </Button>
        <Button
          size="sm"
          variant="ghost"
          aria-label="Dismiss update notification"
          onClick={() => setNeedRefresh(false)}
        >
          <X className="h-4 w-4" />
        </Button>
      </div>
    </div>
  );
}
