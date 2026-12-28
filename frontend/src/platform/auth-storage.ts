import { SecureStorage } from '@aparajita/capacitor-secure-storage';
import { isNativePlatform } from './index';

const SESSION_TOKEN_KEY = 'pv_native_session_token';
const BACKEND_URL_KEY = 'pv_server_base_url';

// In-memory fallback only for current tab lifetime (never persisted to localStorage for tokens).
let inMemoryToken: string | null = null;

/**
 * Stores the opaque session token strictly in OS secure storage (Keychain / Keystore)
 * on Capacitor native platforms. On web/PWA, HttpOnly cookies are used instead and this is a no-op.
 */
export async function saveNativeSessionToken(token: string | null): Promise<void> {
  inMemoryToken = token;
  if (!isNativePlatform()) {
    return;
  }
  try {
    if (token) {
      await SecureStorage.set(SESSION_TOKEN_KEY, token);
    } else {
      await SecureStorage.remove(SESSION_TOKEN_KEY);
    }
  } catch {
    // Keep in-memory copy so current app session continues working safely.
  }
}

export async function loadNativeSessionToken(): Promise<string | null> {
  if (!isNativePlatform()) {
    return null;
  }
  if (inMemoryToken) {
    return inMemoryToken;
  }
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

export async function clearNativeSessionToken(): Promise<void> {
  inMemoryToken = null;
  if (!isNativePlatform()) {
    return;
  }
  try {
    await SecureStorage.remove(SESSION_TOKEN_KEY);
  } catch {
    // Ignore removal errors when already absent.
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
