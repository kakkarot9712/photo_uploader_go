import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import App from '../App';
import { clearSessionToken } from '../platform/auth-storage';

describe('authentication flow', () => {
  beforeEach(async () => {
    vi.restoreAllMocks();
    await clearSessionToken();
    window.history.pushState({}, '', '/');
  });

  it('redirects unauthenticated users to login and signs in with Bearer token', async () => {
    const user = userEvent.setup();
    let sawBearerOnUsage = false;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const headers = new Headers(init?.headers);
      if (url.endsWith('/api/v1/auth/session')) {
        return new Response(
          JSON.stringify({ error: { code: 'unauthorized', message: 'not authenticated' } }),
          { status: 401, headers: { 'Content-Type': 'application/json' } },
        );
      }
      if (url.endsWith('/api/v1/auth/login')) {
        return new Response(
          JSON.stringify({
            authenticated: true,
            username: 'admin',
            csrfToken: 'csrf-123',
            sessionToken: 'bearer-tok-123',
            expiresAt: new Date(Date.now() + 3600_000).toISOString(),
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      if (url.endsWith('/api/v1/storage/usage')) {
        sawBearerOnUsage = headers.get('Authorization') === 'Bearer bearer-tok-123';
        return new Response(
          JSON.stringify({
            totalBytes: 1024 * 1024 * 500,
            objectCount: 120,
            quotaBytes: 30 * 1024 * 1024 * 1024,
            remainingBytes: 29 * 1024 * 1024 * 1024,
            reservedBytes: 0,
            pendingUploadCount: 0,
            cachedAt: new Date().toISOString(),
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      if (url.endsWith('/api/v1/gallery/status')) {
        return new Response(
          JSON.stringify({ pending: false, syncInProgress: false, consecutiveFailures: 0 }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      if (url.endsWith('/api/v1/meta')) {
        return new Response(
          JSON.stringify({
            version: '1.0.0',
            maxUploadSizeBytes: 100 * 1024 * 1024,
            maxBatchSize: 100,
            maxStorageBytes: 30 * 1024 * 1024 * 1024,
            allowedMimeTypes: ['image/jpeg', 'image/png'],
            presignedUrlTtlSeconds: 600,
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      return new Response('{}', { status: 404 });
    });
    vi.stubGlobal('fetch', fetchMock);

    render(<App />);

    expect(await screen.findByRole('button', { name: /sign in/i })).toBeInTheDocument();

    await user.type(screen.getByLabelText(/^password$/i), 'super-secret');
    await user.click(screen.getByRole('button', { name: /sign in/i }));

    await waitFor(() => {
      expect(screen.getByRole('heading', { name: /dashboard/i })).toBeInTheDocument();
    });
    expect(await screen.findByText('120')).toBeInTheDocument();
    expect(screen.getByText(/up to date/i)).toBeInTheDocument();
    expect(sawBearerOnUsage).toBe(true);
    expect(localStorage.getItem('pv_session_token')).toBe('bearer-tok-123');
  });

  it('shows disconnected backend warning when Tailscale/Pi cannot be reached', async () => {
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('Failed to fetch')));
    render(<App />);

    expect(await screen.findByText(/backend unreachable/i)).toBeInTheDocument();
  });
});
