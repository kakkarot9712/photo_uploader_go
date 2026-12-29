import { App } from '@capacitor/app';
import { isNativePlatform } from './index';

export function subscribeAppResume(onResume: () => void): () => void {
  if (isNativePlatform()) {
    let removed = false;
    let removeFn: (() => Promise<void>) | null = null;
    void App.addListener('appStateChange', ({ isActive }) => {
      if (isActive) onResume();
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

  const onVisibility = () => {
    if (document.visibilityState === 'visible') {
      onResume();
    }
  };
  document.addEventListener('visibilitychange', onVisibility);
  return () => document.removeEventListener('visibilitychange', onVisibility);
}

const backHandlers: Array<() => boolean> = [];
let backListenerInstalled = false;

/**
 * Registers Android hardware back button handling using a LIFO stack so modals
 * and pickers intercept Back before route navigation.
 * Returns true in callback if handled, otherwise exits/minimizes app on root route.
 */
export function subscribeBackButton(handler: () => boolean): () => void {
  if (!isNativePlatform()) {
    return () => {};
  }
  backHandlers.push(handler);
  if (!backListenerInstalled) {
    backListenerInstalled = true;
    void App.addListener('backButton', ({ canGoBack }) => {
      for (let i = backHandlers.length - 1; i >= 0; i--) {
        if (backHandlers[i]()) {
          return;
        }
      }
      if (!canGoBack) {
        void App.exitApp();
      }
    });
  }
  return () => {
    const idx = backHandlers.lastIndexOf(handler);
    if (idx !== -1) {
      backHandlers.splice(idx, 1);
    }
  };
}
