import { Browser } from '@capacitor/browser';
import { isNativePlatform } from './index';
import { sanitizeDisplayUrl } from '../utils/upload-policy';

/**
 * Opens an external http/https URL safely in the system browser on native platforms
 * or a new tab with noopener,noreferrer on web/PWA.
 */
export async function openExternalUrl(rawUrl: string): Promise<void> {
  const safe = sanitizeDisplayUrl(rawUrl);
  if (!safe) return;

  if (isNativePlatform()) {
    try {
      await Browser.open({ url: safe });
      return;
    } catch {
      // Fallback to window.open if system browser call fails.
    }
  }
  window.open(safe, '_blank', 'noopener,noreferrer');
}

/**
 * Triggers a presigned file download without routing bytes through the backend.
 */
export async function triggerDirectDownload(downloadUrl: string, filename: string): Promise<void> {
  if (isNativePlatform()) {
    try {
      await Browser.open({ url: downloadUrl });
      return;
    } catch {
      // Fallback to anchor download.
    }
  }
  const a = document.createElement('a');
  a.href = downloadUrl;
  a.download = filename;
  a.rel = 'noopener noreferrer';
  a.style.display = 'none';
  document.body.appendChild(a);
  a.click();
  document.body.removeChild(a);
}
