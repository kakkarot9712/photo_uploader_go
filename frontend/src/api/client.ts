import type { ApiErrorEnvelope } from '../types/api';
import { isNativePlatform } from '../platform';
import { getSavedServerBaseUrl, loadNativeSessionToken } from '../platform/auth-storage';
import { normalizeBaseUrl } from '../utils/upload-policy';

export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  readonly isNetworkError: boolean;
  readonly isUnauthorized: boolean;

  constructor(message: string, status: number, code: string, isNetworkError = false) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
    this.isNetworkError = isNetworkError;
    this.isUnauthorized = status === 401;
  }
}

let inMemoryCsrfToken: string | null = null;
let onUnauthorizedHandler: (() => void) | null = null;
let onBackendReachabilityChange: ((reachable: boolean) => void) | null = null;

export function setCsrfToken(token: string | null): void {
  inMemoryCsrfToken = token;
}

export function getCsrfToken(): string | null {
  return inMemoryCsrfToken;
}

export function setUnauthorizedHandler(fn: (() => void) | null): void {
  onUnauthorizedHandler = fn;
}

export function setBackendReachabilityListener(fn: ((reachable: boolean) => void) | null): void {
  onBackendReachabilityChange = fn;
}

/**
 * Resolves the active API base URL:
 * 1. Explicit user-configured server URL (for native apps / custom Tailscale hostname).
 * 2. Build-time VITE_API_BASE_URL (for Mode 2 static hosting or preconfigured Mode 3 builds).
 * 3. Empty string '' (for Mode 1 self-hosted same-origin requests).
 */
export function resolveApiBaseUrl(): string {
  const saved = normalizeBaseUrl(getSavedServerBaseUrl());
  if (saved) return saved;
  return normalizeBaseUrl(import.meta.env.VITE_API_BASE_URL);
}

export function buildApiUrl(path: string): string {
  const base = resolveApiBaseUrl();
  if (!base) return path;
  return `${base}${path.startsWith('/') ? path : `/${path}`}`;
}

export interface RequestOptions extends Omit<RequestInit, 'body'> {
  body?: unknown;
  skipAuthCallback?: boolean;
  skipCsrf?: boolean;
  authModeHeader?: boolean;
}

const STATE_CHANGING_METHODS = new Set(['POST', 'PUT', 'PATCH', 'DELETE']);

export async function apiRequest<T>(path: string, options: RequestOptions = {}): Promise<T> {
  const method = (options.method ?? 'GET').toUpperCase();
  const headers = new Headers(options.headers);

  if (options.body !== undefined && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json');
  }

  if (isNativePlatform()) {
    const nativeToken = await loadNativeSessionToken();
    if (nativeToken && !headers.has('Authorization')) {
      headers.set('Authorization', `Bearer ${nativeToken}`);
    }
    if (options.authModeHeader) {
      headers.set('X-Auth-Mode', 'bearer');
    }
  }

  if (STATE_CHANGING_METHODS.has(method) && !options.skipCsrf && inMemoryCsrfToken) {
    headers.set('X-CSRF-Token', inMemoryCsrfToken);
  }

  const url = buildApiUrl(path);
  let response: Response;
  try {
    response = await fetch(url, {
      ...options,
      method,
      headers,
      credentials: 'include',
      cache: 'no-store',
      body: options.body !== undefined ? JSON.stringify(options.body) : undefined,
    });
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') {
      throw new ApiError('Request was cancelled.', 0, 'aborted', false);
    }
    onBackendReachabilityChange?.(false);
    const target = resolveApiBaseUrl() || window.location.origin;
    throw new ApiError(
      `Cannot reach the Photo Vault backend (${target}). Check that your Raspberry Pi is online and Tailscale is connected.`,
      0,
      'network_error',
      true,
    );
  }

  onBackendReachabilityChange?.(true);

  if (!response.ok) {
    let code = 'request_failed';
    let message = `Request failed (${response.status}).`;
    try {
      const payload = (await response.json()) as Partial<ApiErrorEnvelope>;
      if (payload?.error?.code) code = payload.error.code;
      if (payload?.error?.message) message = payload.error.message;
    } catch {
      // Response body was not JSON.
    }

    if (response.status === 401 && !options.skipAuthCallback) {
      onUnauthorizedHandler?.();
    }
    throw new ApiError(message, response.status, code, false);
  }

  if (response.status === 204) {
    return undefined as T;
  }

  return (await response.json()) as T;
}
