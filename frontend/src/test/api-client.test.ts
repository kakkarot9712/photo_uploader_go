import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  ApiError,
  apiRequest,
  buildApiUrl,
  setCsrfToken,
  setUnauthorizedHandler,
} from '../api/client';
import {
  clearSessionToken,
  saveSessionToken,
  setSavedServerBaseUrl,
} from '../platform/auth-storage';

describe('api client', () => {
  beforeEach(async () => {
    setCsrfToken(null);
    setUnauthorizedHandler(null);
    await clearSessionToken();
    setSavedServerBaseUrl('');
    vi.stubEnv('VITE_API_BASE_URL', '');
    vi.restoreAllMocks();
  });

  it('uses relative URLs in self-hosted mode and normalizes HTTP/HTTPS/schemeless URLs', () => {
    expect(buildApiUrl('/api/v1/photos')).toBe('/api/v1/photos');
    setSavedServerBaseUrl('https://pi.tailnet.ts.net/');
    expect(buildApiUrl('/api/v1/photos')).toBe('https://pi.tailnet.ts.net/api/v1/photos');
    setSavedServerBaseUrl('http://192.168.1.20:8080/');
    expect(buildApiUrl('/api/v1/photos')).toBe('http://192.168.1.20:8080/api/v1/photos');
    setSavedServerBaseUrl('192.168.1.20:8080');
    expect(buildApiUrl('/api/v1/photos')).toBe('http://192.168.1.20:8080/api/v1/photos');
    setSavedServerBaseUrl('ftp://invalid.example');
    expect(buildApiUrl('/api/v1/photos')).toBe('/api/v1/photos');
  });

  it('attaches Bearer Authorization and X-CSRF-Token headers with credentials omitted', async () => {
    await saveSessionToken('tok-xyz');
    setCsrfToken('csrf-abc');
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ ok: true }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    );
    vi.stubGlobal('fetch', fetchMock);

    await apiRequest('/api/v1/gallery/scan', { method: 'POST' });

    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    const headers = init.headers as Headers;
    expect(headers.get('Authorization')).toBe('Bearer tok-xyz');
    expect(headers.get('X-CSRF-Token')).toBe('csrf-abc');
    expect(headers.get('X-Auth-Mode')).toBeNull();
    expect(init.credentials).toBe('omit');
    expect(init.cache).toBe('no-store');
  });

  it('triggers unauthorized handler on 401 and throws ApiError', async () => {
    const onUnauthorized = vi.fn();
    setUnauthorizedHandler(onUnauthorized);
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue(
        new Response(JSON.stringify({ error: { code: 'unauthorized', message: 'expired' } }), {
          status: 401,
          headers: { 'Content-Type': 'application/json' },
        }),
      ),
    );

    await expect(apiRequest('/api/v1/photos')).rejects.toMatchObject({
      status: 401,
      code: 'unauthorized',
      isUnauthorized: true,
    });
    expect(onUnauthorized).toHaveBeenCalledTimes(1);
  });

  it('reports clear network error when backend / Tailscale is unreachable', async () => {
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('Failed to fetch')));

    await expect(apiRequest('/api/v1/storage/usage')).rejects.toBeInstanceOf(ApiError);
    await expect(apiRequest('/api/v1/storage/usage')).rejects.toMatchObject({
      isNetworkError: true,
      code: 'network_error',
    });
  });
});
