import { ServerOff, WifiOff } from 'lucide-react';
import { useNetwork } from '../hooks/useNetwork';

export function OfflineBanner() {
  const { online, backendReachable } = useNetwork();

  if (!online) {
    return (
      <div
        role="status"
        className="flex items-center justify-center gap-2 bg-amber-600 px-4 py-2 text-xs font-medium text-white"
      >
        <WifiOff className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
        <span>You are offline. Uploads require internet and Tailscale access to your Raspberry Pi.</span>
      </div>
    );
  }

  if (!backendReachable) {
    return (
      <div
        role="status"
        className="flex items-center justify-center gap-2 bg-rose-700 px-4 py-2 text-xs font-medium text-white"
      >
        <ServerOff className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
        <span>Backend unreachable. Verify your Raspberry Pi is running and Tailscale is connected.</span>
      </div>
    );
  }

  return null;
}
