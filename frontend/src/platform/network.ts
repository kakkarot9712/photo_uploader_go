import { Network } from '@capacitor/network';
import { isNativePlatform } from './index';

export interface NetworkState {
  connected: boolean;
  connectionType: string;
}

export async function getCurrentNetworkState(): Promise<NetworkState> {
  if (isNativePlatform()) {
    try {
      const status = await Network.getStatus();
      return {
        connected: status.connected,
        connectionType: status.connectionType,
      };
    } catch {
      // Fallback to navigator.onLine.
    }
  }
  return {
    connected: typeof navigator !== 'undefined' ? navigator.onLine : true,
    connectionType: 'unknown',
  };
}

export function subscribeNetworkChanges(cb: (state: NetworkState) => void): () => void {
  if (isNativePlatform()) {
    let removed = false;
    let removeFn: (() => Promise<void>) | null = null;
    void Network.addListener('networkStatusChange', (status) => {
      cb({
        connected: status.connected,
        connectionType: status.connectionType,
      });
    }).then((handle) => {
      if (removed) {
        void handle.remove();
      } else {
        removeFn = () => handle.remove();
      }
    });
    return () => {
      removed = true;
      if (removeFn) void removeFn();
    };
  }

  const onOnline = () => cb({ connected: true, connectionType: 'unknown' });
  const onOffline = () => cb({ connected: false, connectionType: 'none' });
  window.addEventListener('online', onOnline);
  window.addEventListener('offline', onOffline);
  return () => {
    window.removeEventListener('online', onOnline);
    window.removeEventListener('offline', onOffline);
  };
}
