import { SecureStorage } from '@aparajita/capacitor-secure-storage';
import { isNativePlatform } from './index';

const SESSION_TOKEN_KEY = 'pv_session_token';
const BACKEND_URL_KEY = 'pv_server_base_url';

// In-memory cache for current tab/app lifetime.
let inMemoryToken: string | null = null;

/**
 * Stores the opaque Bearer session token:
 * - On Capacitor native platforms: OS secure storage (Keychain / Keystore).
 * - On web/PWA: localStorage so sessions persist across page reloads and tabs.
 */
export async function saveSessionToken(token: string | null): Promise<void> {
  inMemoryToken = token;
  if (isNativePlatform()) {
    try {
      if (token) {
        await SecureStorage.set(SESSION_TOKEN_KEY, token);
      } else {
        await SecureStorage.remove(SESSION_TOKEN_KEY);
      }
    } catch {
      // Keep in-memory copy so current app session continues working.
    }
    return;
  }
  try {
    if (token) {
      localStorage.setItem(SESSION_TOKEN_KEY, token);
    } else {
      localStorage.removeItem(SESSION_TOKEN_KEY);
    }
  } catch {
    // Ignore storage unavailability (private browsing, etc.).
  }
}

export async function loadSessionToken(): Promise<string | null> {
  if (inMemoryToken) {
    return inMemoryToken;
  }
  if (isNativePlatform()) {
    try {
      const val = await SecureStorage.get(SESSION_TOKEN_KEY);
      if (typeof val === 'string' && val.length > 0) {
        inMemoryToken = val;
        return val;
      }
      return null;
    } catch {
      return null;
    }
  }
  try {
    const val = localStorage.getItem(SESSION_TOKEN_KEY);
    if (val && val.length > 0) {
      inMemoryToken = val;
      return val;
    }
    return null;
  } catch {
    return null;
  }
}

export async function clearSessionToken(): Promise<void> {
  inMemoryToken = null;
  if (isNativePlatform()) {
    try {
      await SecureStorage.remove(SESSION_TOKEN_KEY);
    } catch {
      // Ignore removal errors when already absent.
    }
    return;
  }
  try {
    localStorage.removeItem(SESSION_TOKEN_KEY);
  } catch {
    // Ignore storage unavailability.
  }
}

/**
 * Persists a user-configured Tailscale backend URL (non-secret URL, not a credential).
 * Used primarily in native Capacitor apps where the server URL may be configured on first launch.
 */
export function getSavedServerBaseUrl(): string {
  try {
    return localStorage.getItem(BACKEND_URL_KEY) ?? '';
  } catch {
    return '';
  }
}

export function setSavedServerBaseUrl(url: string): void {
  try {
    const trimmed = url.trim().replace(/\/+$/, '');
    if (trimmed) {
      localStorage.setItem(BACKEND_URL_KEY, trimmed);
    } else {
      localStorage.removeItem(BACKEND_URL_KEY);
    }
  } catch {
    // Ignore storage unavailability (private browsing, etc.).
  }
}
