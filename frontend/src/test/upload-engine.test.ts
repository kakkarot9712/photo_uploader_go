import { describe, expect, it, vi } from 'vitest';
import {
  isPresignedExpired,
  runWithConcurrency,
} from '../features/uploads/uploadEngine';
import { resolveFileMimeType, validatePhotoFile } from '../utils/upload-policy';

describe('upload policy & engine', () => {
  it('resolves MIME type from extension when mobile browsers omit file.type', () => {
    const heic = new File([new Uint8Array([1, 2, 3])], 'IMG_0001.HEIC', { type: '' });
    expect(resolveFileMimeType(heic)).toBe('image/heic');
    expect(validatePhotoFile(heic).valid).toBe(true);
  });

  it('rejects empty, oversized, and unsupported files', () => {
    const empty = new File([], 'empty.jpg', { type: 'image/jpeg' });
    expect(validatePhotoFile(empty).valid).toBe(false);

    const text = new File(['hello'], 'notes.txt', { type: 'text/plain' });
    expect(validatePhotoFile(text).valid).toBe(false);

    const big = new File([new Uint8Array(1024)], 'big.jpg', { type: 'image/jpeg' });
    expect(
      validatePhotoFile(big, {
        version: '1.0.0',
        maxUploadSizeBytes: 512,
        maxBatchSize: 10,
        maxStorageBytes: 1024 * 1024,
        allowedMimeTypes: ['image/jpeg'],
        presignedUrlTtlSeconds: 600,
      }).valid,
    ).toBe(false);
  });

  it('detects expired presigned URLs with safety skew', () => {
    expect(isPresignedExpired(new Date(Date.now() - 1000).toISOString())).toBe(true);
    expect(isPresignedExpired(new Date(Date.now() + 5000).toISOString(), 15_000)).toBe(true);
    expect(isPresignedExpired(new Date(Date.now() + 60_000).toISOString(), 15_000)).toBe(false);
  });

  it('bounds concurrent upload execution to the configured limit', async () => {
    let active = 0;
    let peak = 0;
    const worker = vi.fn(async () => {
      active++;
      peak = Math.max(peak, active);
      await new Promise((r) => setTimeout(r, 15));
      active--;
    });

    await runWithConcurrency([1, 2, 3, 4, 5, 6, 7], 3, worker);
    expect(worker).toHaveBeenCalledTimes(7);
    expect(peak).toBeLessThanOrEqual(3);
    expect(peak).toBeGreaterThan(1);
  });
});
