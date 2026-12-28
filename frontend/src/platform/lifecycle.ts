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

/**
 * Registers Android hardware back button handling.
 * Returns true in callback if handled (e.g., navigated back or closed dialog),
 * otherwise exits/minimizes app on root route.
 */
export function subscribeBackButton(handler: () => boolean): () => void {
  if (!isNativePlatform()) {
    return () => {};
  }
  let removed = false;
  let removeFn: (() => Promise<void>) | null = null;
  void App.addListener('backButton', ({ canGoBack }) => {
    const handled = handler();
    if (!handled && !canGoBack) {
      void App.exitApp();
    }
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
