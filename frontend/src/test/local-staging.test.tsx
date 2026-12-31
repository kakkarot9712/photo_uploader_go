import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import App from '../App';

describe('local-first staging upload mode', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
    window.localStorage.clear();
  });

  it('uses local-first staging when meta.localStagingEnabled is true and skips /complete', async () => {
    const user = userEvent.setup();
    window.localStorage.setItem('photo-vault:session-token', 'sess-local-1');
    window.history.pushState({}, '', '/upload');

    let submittedBody: { uploadMode?: string; files: Array<{ filename: string }> } | null = null;
    let completeCalled = false;

    const xhrOpen = vi.fn();
    const xhrSetHeader = vi.fn();
    const xhrSend = vi.fn();
    class FakeXHR {
      status = 202;
      responseText = '{"lifecycleState":"STAGED_LOCALLY"}';
      upload = { onprogress: null as null | ((e: ProgressEvent) => void) };
      onload: null | (() => void) = null;
      onerror: null | (() => void) = null;
      onabort: null | (() => void) = null;
      open = xhrOpen;
      setRequestHeader = xhrSetHeader;
      abort = vi.fn();
      send = (body: unknown) => {
        xhrSend(body);
        this.onload?.();
      };
    }
    vi.stubGlobal('XMLHttpRequest', FakeXHR);

    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith('/api/v1/auth/session')) {
          return new Response(
            JSON.stringify({
              authenticated: true,
              username: 'admin',
              csrfToken: 'csrf-local-1',
              expiresAt: new Date(Date.now() + 3600_000).toISOString(),
            }),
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
              allowedMimeTypes: ['image/jpeg'],
              presignedUrlTtlSeconds: 600,
              localStagingEnabled: true,
            }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          );
        }
        if (url.endsWith('/api/v1/uploads/batches') && init?.method === 'POST') {
          submittedBody = JSON.parse(String(init.body));
          return new Response(
            JSON.stringify({
              batchId: 'batch-local-1',
              uploadMode: 'local',
              files: [
                {
                  uploadId: 'up-local-1',
                  objectKey: '2026/12/stage.jpg',
                  uploadMode: 'local',
                  uploadUrl: '',
                  localUploadUrl: '/api/v1/uploads/batches/batch-local-1/items/up-local-1/content',
                  method: 'PUT',
                  headers: { 'Content-Type': 'image/jpeg' },
                  expiresAt: new Date(Date.now() + 600_000).toISOString(),
                },
              ],
            }),
            { status: 201, headers: { 'Content-Type': 'application/json' } },
          );
        }
        if (url.endsWith('/complete')) {
          completeCalled = true;
        }
        return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } });
      }),
    );

    render(<App />);
    await screen.findByText(/local-first staging/i);

    const fileInput = document.querySelector('input[type="file"]') as HTMLInputElement;
    const file = new File([new Uint8Array([0xff, 0xd8, 0xff, 0xe0])], 'stage.jpg', {
      type: 'image/jpeg',
    });
    await user.upload(fileInput, file);
    await user.click(screen.getByRole('button', { name: /upload 1 photo/i }));

    expect(await screen.findByText('Staged')).toBeInTheDocument();
    expect(submittedBody!.uploadMode).toBe('local');
    expect(completeCalled).toBe(false);
    expect(xhrOpen).toHaveBeenCalledWith(
      'PUT',
      '/api/v1/uploads/batches/batch-local-1/items/up-local-1/content',
      true,
    );
    expect(xhrSetHeader).toHaveBeenCalledWith('X-CSRF-Token', 'csrf-local-1');
    expect(xhrSetHeader).toHaveBeenCalledWith('Content-Type', 'image/jpeg');
  });

  it('keeps local staging strict and surfaces HTTP 507 error without R2 fallback', async () => {
    const user = userEvent.setup();
    window.history.pushState({}, '', '/upload');

    const xhrOpen = vi.fn();
    class FailingXHR {
      status = 507;
      responseText = JSON.stringify({
        error: {
          code: 'staging_capacity_exceeded',
          message: 'local staging storage capacity exhausted; retry later',
        },
      });
      upload = { onprogress: null as null | ((e: ProgressEvent) => void) };
      onload: null | (() => void) = null;
      onerror: null | (() => void) = null;
      onabort: null | (() => void) = null;
      open = xhrOpen;
      setRequestHeader = vi.fn();
      abort = vi.fn();
      send = () => {
        this.onload?.();
      };
    }
    vi.stubGlobal('XMLHttpRequest', FailingXHR);

    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith('/api/v1/auth/session')) {
          return new Response(
            JSON.stringify({
              authenticated: true,
              username: 'admin',
              csrfToken: 'csrf-local-2',
              expiresAt: new Date(Date.now() + 3600_000).toISOString(),
            }),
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
              allowedMimeTypes: ['image/jpeg'],
              presignedUrlTtlSeconds: 600,
              localStagingEnabled: true,
            }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          );
        }
        if (url.endsWith('/api/v1/uploads/batches') && init?.method === 'POST') {
          return new Response(
            JSON.stringify({
              batchId: 'batch-local-2',
              uploadMode: 'local',
              files: [
                {
                  uploadId: 'up-local-2',
                  objectKey: '2026/12/full.jpg',
                  uploadMode: 'local',
                  uploadUrl: 'https://r2.should-not-be-used.example/full.jpg',
                  localUploadUrl: '/api/v1/uploads/batches/batch-local-2/items/up-local-2/content',
                  method: 'PUT',
                  headers: { 'Content-Type': 'image/jpeg' },
                  expiresAt: new Date(Date.now() + 600_000).toISOString(),
                },
              ],
            }),
            { status: 201, headers: { 'Content-Type': 'application/json' } },
          );
        }
        return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } });
      }),
    );

    render(<App />);
    await screen.findByText(/local-first staging/i);

    const fileInput = document.querySelector('input[type="file"]') as HTMLInputElement;
    const file = new File([new Uint8Array([0xff, 0xd8, 0xff, 0xe0])], 'full.jpg', {
      type: 'image/jpeg',
    });
    await user.upload(fileInput, file);
    await user.click(screen.getByRole('button', { name: /upload 1 photo/i }));

    expect(
      await screen.findByText(/local staging storage capacity exhausted/i),
    ).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /retry full\.jpg/i })).toBeInTheDocument();
    expect(xhrOpen).toHaveBeenCalledTimes(1);
    expect(xhrOpen).toHaveBeenCalledWith(
      'PUT',
      '/api/v1/uploads/batches/batch-local-2/items/up-local-2/content',
      true,
    );
  });

  it('retries HTTP 429 concurrency_limit responses using Retry-After before succeeding', async () => {
    const user = userEvent.setup();
    window.history.pushState({}, '', '/upload');

    let attempts = 0;
    class Retry429XHR {
      status = 202;
      responseText = '';
      upload = { onprogress: null as null | ((e: ProgressEvent) => void) };
      onload: null | (() => void) = null;
      onerror: null | (() => void) = null;
      onabort: null | (() => void) = null;
      open = vi.fn();
      setRequestHeader = vi.fn();
      getResponseHeader = (name: string) =>
        name.toLowerCase() === 'retry-after' ? '0.25' : null;
      abort = vi.fn();
      send = () => {
        attempts++;
        if (attempts === 1) {
          this.status = 429;
          this.responseText = JSON.stringify({
            error: {
              code: 'concurrency_limit',
              message: 'too many concurrent staged uploads; retry shortly',
            },
          });
        } else {
          this.status = 202;
          this.responseText = '{"lifecycleState":"STAGED_LOCALLY"}';
        }
        this.onload?.();
      };
    }
    vi.stubGlobal('XMLHttpRequest', Retry429XHR);

    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith('/api/v1/auth/session')) {
          return new Response(
            JSON.stringify({
              authenticated: true,
              username: 'admin',
              csrfToken: 'csrf-local-3',
              expiresAt: new Date(Date.now() + 3600_000).toISOString(),
            }),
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
              allowedMimeTypes: ['image/jpeg'],
              presignedUrlTtlSeconds: 600,
              localStagingEnabled: true,
              localStagingMaxConcurrent: 2,
            }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          );
        }
        if (url.endsWith('/api/v1/uploads/batches') && init?.method === 'POST') {
          return new Response(
            JSON.stringify({
              batchId: 'batch-local-3',
              uploadMode: 'local',
              files: [
                {
                  uploadId: 'up-local-3',
                  objectKey: '2026/12/retry.jpg',
                  uploadMode: 'local',
                  uploadUrl: '',
                  localUploadUrl: '/api/v1/uploads/batches/batch-local-3/items/up-local-3/content',
                  method: 'PUT',
                  headers: { 'Content-Type': 'image/jpeg' },
                  expiresAt: new Date(Date.now() + 600_000).toISOString(),
                },
              ],
            }),
            { status: 201, headers: { 'Content-Type': 'application/json' } },
          );
        }
        return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } });
      }),
    );

    render(<App />);
    await screen.findByText(/local-first staging/i);

    const fileInput = document.querySelector('input[type="file"]') as HTMLInputElement;
    const file = new File([new Uint8Array([0xff, 0xd8, 0xff, 0xe0])], 'retry.jpg', {
      type: 'image/jpeg',
    });
    await user.upload(fileInput, file);
    await user.click(screen.getByRole('button', { name: /upload 1 photo/i }));

    expect(await screen.findByText('Staged')).toBeInTheDocument();
    expect(attempts).toBe(2);
  });

  it('renders mergerfs, rclone, and photo-vault memory activity on the dashboard', async () => {
    window.history.pushState({}, '', '/');

    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url.endsWith('/api/v1/auth/session')) {
          return new Response(
            JSON.stringify({
              authenticated: true,
              username: 'admin',
              csrfToken: 'csrf-mem',
              expiresAt: new Date(Date.now() + 3600_000).toISOString(),
            }),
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
              allowedMimeTypes: ['image/jpeg'],
              presignedUrlTtlSeconds: 600,
              localStagingEnabled: true,
            }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          );
        }
        if (url.includes('/api/v1/storage/usage')) {
          return new Response(
            JSON.stringify({
              totalBytes: 1024,
              objectCount: 1,
              quotaBytes: 1024 * 1024,
              remainingBytes: 1024 * 1024 - 1024,
              reservedBytes: 0,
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
        if (url.endsWith('/api/v1/storage/staging')) {
          return new Response(
            JSON.stringify({
              enabled: true,
              staging: {
                usedBytes: 16 * 1024 * 1024,
                maxBytes: 2 * 1024 * 1024 * 1024,
                pendingFiles: 1,
                processingFiles: 2,
                cleanupPendingFiles: 0,
                healthy: true,
              },
              memory: {
                supported: true,
                sampledAt: new Date().toISOString(),
                windowSeconds: 900,
                leakWarning: 'mergerfs RSS grew significantly over the monitoring window',
                system: {
                  totalBytes: 4 * 1024 * 1024 * 1024,
                  usedBytes: 1.5 * 1024 * 1024 * 1024,
                  availableBytes: 2.5 * 1024 * 1024 * 1024,
                  cachedBytes: 512 * 1024 * 1024,
                  swapTotalBytes: 2 * 1024 * 1024 * 1024,
                  swapUsedBytes: 0,
                },
                mergerfs: {
                  found: true,
                  pid: 412,
                  rssBytes: 90 * 1024 * 1024,
                  swapBytes: 0,
                  threads: 12,
                  deltaBytes: 50 * 1024 * 1024,
                },
                rclone: {
                  found: true,
                  pid: 318,
                  rssBytes: 64 * 1024 * 1024,
                  swapBytes: 0,
                  threads: 9,
                  deltaBytes: 2 * 1024 * 1024,
                },
                photoVault: {
                  pid: 510,
                  rssBytes: 28 * 1024 * 1024,
                  swapBytes: 0,
                  goHeapAllocBytes: 9 * 1024 * 1024,
                  goHeapInuseBytes: 12 * 1024 * 1024,
                  goSysBytes: 20 * 1024 * 1024,
                  goroutines: 18,
                  deltaBytes: 0,
                },
                history: [
                  {
                    ts: 1000,
                    mergerfsRssBytes: 40 * 1024 * 1024,
                    rcloneRssBytes: 62 * 1024 * 1024,
                    photoVaultRssBytes: 28 * 1024 * 1024,
                    systemUsedBytes: 1024 * 1024 * 1024,
                  },
                  {
                    ts: 1900,
                    mergerfsRssBytes: 90 * 1024 * 1024,
                    rcloneRssBytes: 64 * 1024 * 1024,
                    photoVaultRssBytes: 28 * 1024 * 1024,
                    systemUsedBytes: 1.5 * 1024 * 1024 * 1024,
                  },
                ],
              },
            }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          );
        }
        return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } });
      }),
    );

    render(<App />);
    expect(await screen.findByText('Memory & Mount Activity')).toBeInTheDocument();
    expect(screen.getByText('Check leak')).toBeInTheDocument();
    expect(screen.getByText('mergerfs')).toBeInTheDocument();
    expect(screen.getByText('rclone')).toBeInTheDocument();
    expect(screen.getByText('photo-vault')).toBeInTheDocument();
    expect(screen.getByRole('img', { name: 'mergerfs RSS trend' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Flush memory' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Flush + rclone cache' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Flush staging' })).toBeInTheDocument();
  });
});
