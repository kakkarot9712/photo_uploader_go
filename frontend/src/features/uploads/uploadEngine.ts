import type { ApiErrorEnvelope, PresignedFile } from '../../types/api';

export interface PutUploadCallbacks {
  onProgress: (loaded: number, total: number) => void;
  signal?: AbortSignal;
}

export interface LocalStagingUploadOptions extends PutUploadCallbacks {
  token?: string | null;
  csrfToken?: string | null;
}

export class UploadCancelledError extends Error {
  constructor() {
    super('Upload cancelled');
    this.name = 'UploadCancelledError';
  }
}

export class UploadHttpError extends Error {
  readonly status: number;
  readonly isExpired: boolean;
  readonly retryAfterMs?: number;

  constructor(message: string, status: number, isExpired = false, retryAfterMs?: number) {
    super(message);
    this.name = 'UploadHttpError';
    this.status = status;
    this.isExpired = isExpired;
    this.retryAfterMs = retryAfterMs;
  }
}

export function parseRetryAfterMs(headerValue: string | null | undefined, fallbackMs = 2000): number {
  if (!headerValue) return fallbackMs;
  const trimmed = headerValue.trim();
  const seconds = Number(trimmed);
  if (Number.isFinite(seconds) && seconds > 0) {
    return Math.min(15_000, Math.max(250, Math.round(seconds * 1000)));
  }
  return fallbackMs;
}

export function isPresignedExpired(expiresAtIso?: string, skewMs = 15_000): boolean {
  if (!expiresAtIso) return false;
  const expiresAt = Date.parse(expiresAtIso);
  if (Number.isNaN(expiresAt)) return false;
  return Date.now() + skewMs >= expiresAt;
}

/**
 * Streams a File directly to Cloudflare R2 via its presigned PUT URL using XMLHttpRequest
 * so we get accurate byte-level upload progress without loading the entire file into JS memory
 * and without touching or re-encoding EXIF/image bytes.
 */
export function putFileToPresignedUrl(
  file: File,
  presigned: PresignedFile,
  { onProgress, signal }: PutUploadCallbacks,
): Promise<void> {
  return new Promise<void>((resolve, reject) => {
    if (signal?.aborted) {
      reject(new UploadCancelledError());
      return;
    }

    const xhr = new XMLHttpRequest();
    xhr.open(presigned.method || 'PUT', presigned.uploadUrl, true);

    // Apply backend-signed headers (Host is already stripped by the Go backend).
    for (const [key, value] of Object.entries(presigned.headers || {})) {
      if (key.toLowerCase() === 'host' || key.toLowerCase() === 'content-length') {
        continue;
      }
      xhr.setRequestHeader(key, value);
    }

    const onAbort = () => {
      xhr.abort();
      reject(new UploadCancelledError());
    };

    const cleanup = () => {
      signal?.removeEventListener('abort', onAbort);
    };

    signal?.addEventListener('abort', onAbort, { once: true });

    xhr.upload.onprogress = (event) => {
      if (event.lengthComputable) {
        onProgress(event.loaded, event.total);
      } else {
        onProgress(event.loaded, file.size);
      }
    };

    xhr.onload = () => {
      cleanup();
      if (xhr.status >= 200 && xhr.status < 300) {
        onProgress(file.size, file.size);
        resolve();
        return;
      }
      const responseText = (xhr.responseText || '').toLowerCase();
      const expired =
        xhr.status === 403 &&
        (responseText.includes('expired') || responseText.includes('request has expired'));
      reject(
        new UploadHttpError(
          expired
            ? 'Presigned upload URL expired.'
            : `Storage rejected upload (HTTP ${xhr.status}).`,
          xhr.status,
          expired,
        ),
      );
    };

    xhr.onerror = () => {
      cleanup();
      reject(
        new UploadHttpError(
          'Network or CORS error uploading directly to Cloudflare R2.',
          0,
          false,
        ),
      );
    };

    xhr.onabort = () => {
      cleanup();
      reject(new UploadCancelledError());
    };

    // Pass the raw File object directly so the browser streams it from disk without ArrayBuffer copying.
    xhr.send(file);
  });
}

/**
 * Streams a raw File directly to the Photo Vault backend local-first staging endpoint
 * (`PUT /api/v1/uploads/batches/{batchId}/items/{uploadId}/content`) using XMLHttpRequest
 * for accurate progress without buffering the file in JS memory or re-encoding bytes.
 */
export function putFileToLocalStaging(
  file: File,
  url: string,
  contentType: string,
  { token, csrfToken, onProgress, signal }: LocalStagingUploadOptions,
): Promise<void> {
  return new Promise<void>((resolve, reject) => {
    if (signal?.aborted) {
      reject(new UploadCancelledError());
      return;
    }

    const xhr = new XMLHttpRequest();
    xhr.open('PUT', url, true);
    xhr.setRequestHeader('Content-Type', contentType || file.type || 'application/octet-stream');
    if (token) {
      xhr.setRequestHeader('Authorization', `Bearer ${token}`);
    }
    if (csrfToken) {
      xhr.setRequestHeader('X-CSRF-Token', csrfToken);
    }

    const onAbort = () => {
      xhr.abort();
      reject(new UploadCancelledError());
    };

    const cleanup = () => {
      signal?.removeEventListener('abort', onAbort);
    };

    signal?.addEventListener('abort', onAbort, { once: true });

    xhr.upload.onprogress = (event) => {
      if (event.lengthComputable) {
        onProgress(event.loaded, event.total);
      } else {
        onProgress(event.loaded, file.size);
      }
    };

    xhr.onload = () => {
      cleanup();
      if (xhr.status >= 200 && xhr.status < 300) {
        onProgress(file.size, file.size);
        resolve();
        return;
      }
      let message = `Local staging rejected upload (HTTP ${xhr.status}).`;
      if (xhr.responseText) {
        try {
          const payload = JSON.parse(xhr.responseText) as Partial<ApiErrorEnvelope>;
          if (payload?.error?.message) {
            message = payload.error.message;
          }
        } catch {
          // Non-JSON error response; keep HTTP status message.
        }
      }
      const retryAfterMs =
        xhr.status === 429
          ? parseRetryAfterMs(
              typeof xhr.getResponseHeader === 'function'
                ? xhr.getResponseHeader('Retry-After')
                : null,
            )
          : undefined;
      reject(new UploadHttpError(message, xhr.status, false, retryAfterMs));
    };

    xhr.onerror = () => {
      cleanup();
      reject(
        new UploadHttpError(
          'Network error uploading to local staging server. Check that your server is reachable and retry.',
          0,
          false,
        ),
      );
    };

    xhr.onabort = () => {
      cleanup();
      reject(new UploadCancelledError());
    };

    // Pass the raw File object directly so the browser streams original bytes from disk.
    xhr.send(file);
  });
}

/**
 * Runs async tasks with bounded concurrency (default 4).
 */
export async function runWithConcurrency<T>(
  items: T[],
  concurrency: number,
  worker: (item: T) => Promise<void>,
): Promise<void> {
  const limit = Math.max(1, Math.min(8, Math.floor(concurrency)));
  let nextIdx = 0;

  const workers = Array.from({ length: Math.min(limit, items.length) }, async () => {
    while (nextIdx < items.length) {
      const current = nextIdx++;
      await worker(items[current]);
    }
  });

  await Promise.all(workers);
}
