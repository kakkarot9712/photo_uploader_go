import type { AppMetaResponse } from '../types/api';

const EXT_TO_MIME: Record<string, string> = {
  '.jpg': 'image/jpeg',
  '.jpeg': 'image/jpeg',
  '.jpe': 'image/jpeg',
  '.png': 'image/png',
  '.webp': 'image/webp',
  '.heic': 'image/heic',
  '.heif': 'image/heif',
  '.hif': 'image/heif',
  '.gif': 'image/gif',
  '.avif': 'image/avif',
  '.tif': 'image/tiff',
  '.tiff': 'image/tiff',
};

export const DEFAULT_ALLOWED_MIMES = [
  'image/jpeg',
  'image/png',
  'image/webp',
  'image/heic',
  'image/heif',
  'image/gif',
  'image/avif',
  'image/tiff',
];

export const DEFAULT_MAX_FILE_BYTES = 100 * 1024 * 1024;
export const DEFAULT_MAX_BATCH_SIZE = 100;

export function getExtension(filename: string): string {
  const dot = filename.lastIndexOf('.');
  if (dot < 0) return '';
  return filename.slice(dot).toLowerCase();
}

/**
 * Resolves a reliable MIME type without modifying file bytes or stripping EXIF.
 * Falls back to the extension map for mobile browsers/HEIC files that report empty file.type.
 */
export function resolveFileMimeType(file: File): string {
  const reported = (file.type || '').split(';')[0].trim().toLowerCase();
  if (reported && reported !== 'application/octet-stream') {
    if (reported === 'image/jpg') return 'image/jpeg';
    return reported;
  }
  const ext = getExtension(file.name);
  return EXT_TO_MIME[ext] ?? reported;
}

export interface FileValidationResult {
  valid: boolean;
  contentType: string;
  error?: string;
}

export function validatePhotoFile(file: File, meta?: AppMetaResponse | null): FileValidationResult {
  const allowed = meta?.allowedMimeTypes?.length ? meta.allowedMimeTypes : DEFAULT_ALLOWED_MIMES;
  const maxBytes = meta?.maxUploadSizeBytes ?? DEFAULT_MAX_FILE_BYTES;
  const contentType = resolveFileMimeType(file);

  if (!file.name.trim()) {
    return { valid: false, contentType, error: 'File has an empty name.' };
  }
  if (file.size <= 0) {
    return { valid: false, contentType, error: 'File is empty.' };
  }
  if (file.size > maxBytes) {
    const mb = Math.round(maxBytes / (1024 * 1024));
    return { valid: false, contentType, error: `Exceeds maximum file size of ${mb} MB.` };
  }
  if (!contentType || !allowed.includes(contentType)) {
    return {
      valid: false,
      contentType,
      error: contentType ? `Unsupported format (${contentType}).` : 'Unsupported or unknown image format.',
    };
  }
  return { valid: true, contentType };
}

export function sanitizeDisplayUrl(raw?: string): string {
  const trimmed = (raw || '').trim();
  if (!trimmed) return '';
  try {
    const parsed = new URL(trimmed);
    if (parsed.protocol === 'http:' || parsed.protocol === 'https:') {
      return trimmed.replace(/\/+$/, '');
    }
  } catch {
    return '';
  }
  return '';
}

export function normalizeBaseUrl(raw?: string): string {
  const trimmed = (raw || '').trim();
  if (!trimmed) return '';
  const candidate = trimmed.includes('://') ? trimmed : `http://${trimmed}`;
  try {
    const parsed = new URL(candidate);
    if (parsed.protocol === 'http:' || parsed.protocol === 'https:') {
      return candidate.replace(/\/+$/, '');
    }
  } catch {
    return '';
  }
  return '';
}
