import { useCallback, useEffect, useState } from 'react';
import { getSavedServerBaseUrl, setSavedServerBaseUrl } from '../platform/auth-storage';
import { sanitizeDisplayUrl } from '../utils/upload-policy';

const CONCURRENCY_KEY = 'pv_upload_concurrency';
const IMMICH_URL_KEY = 'pv_immich_url_override';

export const DEFAULT_UPLOAD_CONCURRENCY = 4;
export const MIN_UPLOAD_CONCURRENCY = 1;
export const MAX_UPLOAD_CONCURRENCY = 8;

function clampConcurrency(n: number): number {
  if (!Number.isFinite(n)) return DEFAULT_UPLOAD_CONCURRENCY;
  return Math.max(MIN_UPLOAD_CONCURRENCY, Math.min(MAX_UPLOAD_CONCURRENCY, Math.round(n)));
}

function readConcurrency(): number {
  try {
    const raw = localStorage.getItem(CONCURRENCY_KEY);
    if (!raw) return DEFAULT_UPLOAD_CONCURRENCY;
    return clampConcurrency(Number(raw));
  } catch {
    return DEFAULT_UPLOAD_CONCURRENCY;
  }
}

function readImmichOverride(): string {
  try {
    return localStorage.getItem(IMMICH_URL_KEY) ?? '';
  } catch {
    return '';
  }
}

export function useSettings() {
  const [concurrency, setConcurrencyState] = useState<number>(readConcurrency);
  const [immichUrlOverride, setImmichUrlOverrideState] = useState<string>(readImmichOverride);
  const [serverBaseUrl, setServerBaseUrlState] = useState<string>(getSavedServerBaseUrl);

  const setConcurrency = useCallback((value: number) => {
    const clamped = clampConcurrency(value);
    setConcurrencyState(clamped);
    try {
      localStorage.setItem(CONCURRENCY_KEY, String(clamped));
    } catch {
      // Ignore storage errors.
    }
  }, []);

  const setImmichUrlOverride = useCallback((raw: string) => {
    const clean = raw.trim() ? sanitizeDisplayUrl(raw) : '';
    setImmichUrlOverrideState(clean);
    try {
      if (clean) {
        localStorage.setItem(IMMICH_URL_KEY, clean);
      } else {
        localStorage.removeItem(IMMICH_URL_KEY);
      }
    } catch {
      // Ignore storage errors.
    }
  }, []);

  const setServerBaseUrl = useCallback((raw: string) => {
    const clean = raw.trim() ? sanitizeDisplayUrl(raw) : '';
    setServerBaseUrlState(clean);
    setSavedServerBaseUrl(clean);
  }, []);

  useEffect(() => {
    const onStorage = (e: StorageEvent) => {
      if (e.key === CONCURRENCY_KEY) setConcurrencyState(readConcurrency());
      if (e.key === IMMICH_URL_KEY) setImmichUrlOverrideState(readImmichOverride());
    };
    window.addEventListener('storage', onStorage);
    return () => window.removeEventListener('storage', onStorage);
  }, []);

  const resolveImmichUrl = useCallback(
    (backendImmichPublicUrl?: string): string => {
      if (immichUrlOverride) return immichUrlOverride;
      const envUrl = sanitizeDisplayUrl(import.meta.env.VITE_IMMICH_URL);
      if (envUrl) return envUrl;
      return sanitizeDisplayUrl(backendImmichPublicUrl);
    },
    [immichUrlOverride],
  );

  return {
    concurrency,
    setConcurrency,
    immichUrlOverride,
    setImmichUrlOverride,
    serverBaseUrl,
    setServerBaseUrl,
    resolveImmichUrl,
  };
}
