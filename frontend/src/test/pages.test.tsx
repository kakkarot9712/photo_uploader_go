import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import App from '../App';

describe('photos & upload pages', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  it('lists photos and asks for confirmation before deleting', async () => {
    const user = userEvent.setup();
    window.history.pushState({}, '', '/photos');

    const deleteCalled = vi.fn();
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith('/api/v1/auth/session')) {
          return new Response(
            JSON.stringify({
              authenticated: true,
              username: 'admin',
              csrfToken: 'csrf-123',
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
            }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          );
        }
        if (url.includes('/api/v1/photos?')) {
          return new Response(
            JSON.stringify({
              photos: [
                {
                  photoId: 'id-1',
                  objectKey: 'galleries/personal/2026/12/vacation.jpg',
                  filename: 'vacation.jpg',
                  size: 2048000,
                  lastModified: '2026-12-28T10:00:00Z',
                },
              ],
              folders: ['2026/'],
              hasMore: false,
            }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          );
        }
        if (url.endsWith('/api/v1/photos/id-1') && init?.method === 'DELETE') {
          deleteCalled();
          return new Response(
            JSON.stringify({ ok: true, photoId: 'id-1', gallerySyncScheduled: true }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          );
        }
        return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } });
      }),
    );

    render(<App />);

    expect(await screen.findByText('vacation.jpg')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: '2026' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /browse folders/i })).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: /delete vacation\.jpg/i }));
    expect(screen.getByRole('dialog')).toBeInTheDocument();
    expect(deleteCalled).not.toHaveBeenCalled();

    await user.click(screen.getByRole('button', { name: /delete permanently/i }));
    await waitFor(() => {
      expect(deleteCalled).toHaveBeenCalledTimes(1);
    });
  });

  it('queues selected files on the upload page and handles cancellation', async () => {
    const user = userEvent.setup();
    window.history.pushState({}, '', '/upload');

    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url.endsWith('/api/v1/auth/session')) {
          return new Response(
            JSON.stringify({
              authenticated: true,
              username: 'admin',
              csrfToken: 'csrf-123',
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
              allowedMimeTypes: ['image/jpeg', 'image/png'],
              presignedUrlTtlSeconds: 600,
            }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          );
        }
        return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } });
      }),
    );

    render(<App />);
    await screen.findByRole('heading', { name: /upload photos/i });

    const fileInput = document.querySelector('input[type="file"]') as HTMLInputElement;
    const file = new File([new Uint8Array([0xff, 0xd8, 0xff, 0xe0])], 'sunset.jpg', {
      type: 'image/jpeg',
    });
    await user.upload(fileInput, file);

    expect(await screen.findByText('sunset.jpg')).toBeInTheDocument();
    expect(screen.getByText('Queued')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: /cancel sunset\.jpg/i }));
    expect((await screen.findAllByText('Cancelled')).length).toBeGreaterThanOrEqual(1);
    expect(screen.getByRole('button', { name: /retry sunset\.jpg/i })).toBeInTheDocument();
  });

  it('converts destination folder and folder uploads into R2 prefixes', async () => {
    const user = userEvent.setup();
    window.history.pushState({}, '', '/upload');

    let submittedBody: { files: Array<{ filename: string; folder?: string }> } | null = null;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith('/api/v1/auth/session')) {
          return new Response(
            JSON.stringify({
              authenticated: true,
              username: 'admin',
              csrfToken: 'csrf-123',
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
            }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          );
        }
        if (url.endsWith('/api/v1/uploads/batches') && init?.method === 'POST') {
          submittedBody = JSON.parse(String(init.body));
          return new Response(JSON.stringify({ error: { code: 'stop', message: 'stop' } }), {
            status: 400,
            headers: { 'Content-Type': 'application/json' },
          });
        }
        return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } });
      }),
    );

    render(<App />);
    await screen.findByRole('heading', { name: /upload photos/i });

    const folderPrefixInput = screen.getByLabelText(/destination folder/i);
    await user.type(folderPrefixInput, 'Trips');

    const folderInput = document.querySelector('input[webkitdirectory]') as HTMLInputElement;
    const file = new File([new Uint8Array([0xff, 0xd8, 0xff, 0xe0])], 'beach.jpg', {
      type: 'image/jpeg',
    });
    Object.defineProperty(file, 'webkitRelativePath', {
      value: 'Goa/Day1/beach.jpg',
    });
    await user.upload(folderInput, file);

    expect(await screen.findByText('beach.jpg')).toBeInTheDocument();
    expect(screen.getByText(/Trips\/Goa\/Day1\//)).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: /upload 1 photo/i }));
    await waitFor(() => {
      expect(submittedBody).not.toBeNull();
    });
    expect(submittedBody!.files[0].folder).toBe('Trips/Goa/Day1/');
  });
});
