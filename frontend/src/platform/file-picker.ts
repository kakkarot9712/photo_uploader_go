/**
 * Returns the HTML accept attribute suited for both desktop file pickers and
 * mobile OS photo libraries without forcing re-encoding or compression.
 */
export const PHOTO_ACCEPT_ATTR =
  'image/jpeg,image/png,image/webp,image/heic,image/heif,image/gif,image/avif,image/tiff,.jpg,.jpeg,.png,.webp,.heic,.heif,.gif,.avif,.tif,.tiff';

export interface PickedFile {
  file: File;
  folder?: string;
}

export interface FolderNormalizationResult {
  value: string;
  error?: string;
}

/**
 * Validates and normalizes a relative destination folder prefix.
 * Empty string or "/" means default upload layout (YYYY/MM/).
 */
export function normalizeFolderPrefix(raw?: string): FolderNormalizationResult {
  const trimmed = (raw ?? '').trim();
  if (!trimmed || trimmed === '/') {
    return { value: '' };
  }
  if (trimmed.includes('\\') || /[\x00-\x1f\x7f]/.test(trimmed)) {
    return { value: '', error: 'Folder path contains invalid characters.' };
  }
  const withoutOuterSlashes = trimmed.replace(/^\/+/, '').replace(/\/+$/, '');
  if (!withoutOuterSlashes) {
    return { value: '' };
  }
  const segments = withoutOuterSlashes.split('/');
  for (const seg of segments) {
    if (!seg || seg === '.' || seg === '..') {
      return { value: '', error: 'Folder path cannot contain empty, ".", or ".." segments.' };
    }
  }
  return { value: `${withoutOuterSlashes}/` };
}

/**
 * Joins an optional base prefix and a relative folder prefix (both trailing-slash normalized).
 */
export function joinFolderPrefixes(base?: string, relative?: string): string {
  const b = (base ?? '').replace(/^\/+|\/+$/g, '');
  const r = (relative ?? '').replace(/^\/+|\/+$/g, '');
  if (b && r) return `${b}/${r}/`;
  if (b) return `${b}/`;
  if (r) return `${r}/`;
  return '';
}

/**
 * Extracts the relative folder path from a File selected via a directory input
 * (e.g. "Trips/Goa/IMG_001.jpg" -> "Trips/Goa/").
 */
export function extractRelativeFolder(file: File): string {
  const rel = (file as File & { webkitRelativePath?: string }).webkitRelativePath ?? '';
  if (!rel) return '';
  const idx = rel.lastIndexOf('/');
  if (idx <= 0) return '';
  return normalizeFolderPrefix(rel.slice(0, idx)).value;
}

export function extractFilesFromDataTransfer(dt: DataTransfer): File[] {
  const files: File[] = [];
  if (dt.items && dt.items.length > 0) {
    for (let i = 0; i < dt.items.length; i++) {
      const item = dt.items[i];
      if (item.kind === 'file') {
        const file = item.getAsFile();
        if (file) files.push(file);
      }
    }
  } else if (dt.files) {
    for (let i = 0; i < dt.files.length; i++) {
      files.push(dt.files[i]);
    }
  }
  return files;
}

interface FsEntryLike {
  isFile: boolean;
  isDirectory: boolean;
  name: string;
  file?: (success: (file: File) => void, error?: (err: unknown) => void) => void;
  createReader?: () => {
    readEntries: (success: (entries: FsEntryLike[]) => void, error?: (err: unknown) => void) => void;
  };
}

function readAllDirectoryEntries(entry: FsEntryLike): Promise<FsEntryLike[]> {
  return new Promise((resolve) => {
    const reader = entry.createReader?.();
    if (!reader) {
      resolve([]);
      return;
    }
    const collected: FsEntryLike[] = [];
    const readNext = () => {
      reader.readEntries(
        (batch) => {
          if (batch.length === 0) {
            resolve(collected);
            return;
          }
          collected.push(...batch);
          readNext();
        },
        () => resolve(collected),
      );
    };
    readNext();
  });
}

async function walkEntry(entry: FsEntryLike, currentFolder: string, out: PickedFile[]): Promise<void> {
  if (entry.isFile && entry.file) {
    const file = await new Promise<File | null>((resolve) => {
      entry.file!(
        (f) => resolve(f),
        () => resolve(null),
      );
    });
    if (file) {
      out.push({ file, folder: currentFolder || undefined });
    }
    return;
  }
  if (entry.isDirectory) {
    const nextFolder = joinFolderPrefixes(currentFolder, entry.name);
    const children = await readAllDirectoryEntries(entry);
    for (const child of children) {
      await walkEntry(child, nextFolder, out);
    }
  }
}

/**
 * Extracts dropped files and recursively traverses dropped folders while preserving
 * each file's relative folder path as a prefix.
 */
export async function extractDroppedPickedFiles(dt: DataTransfer): Promise<PickedFile[]> {
  const items = dt.items;
  if (!items || items.length === 0) {
    return extractFilesFromDataTransfer(dt).map((file) => ({
      file,
      folder: extractRelativeFolder(file) || undefined,
    }));
  }

  const entries: FsEntryLike[] = [];
  let hasEntryApi = false;
  for (let i = 0; i < items.length; i++) {
    const item = items[i] as DataTransferItem & { webkitGetAsEntry?: () => FsEntryLike | null };
    if (item.kind !== 'file') continue;
    if (typeof item.webkitGetAsEntry === 'function') {
      hasEntryApi = true;
      const entry = item.webkitGetAsEntry();
      if (entry) entries.push(entry);
    }
  }

  if (!hasEntryApi || entries.length === 0) {
    return extractFilesFromDataTransfer(dt).map((file) => ({
      file,
      folder: extractRelativeFolder(file) || undefined,
    }));
  }

  const results: PickedFile[] = [];
  for (const entry of entries) {
    await walkEntry(entry, '', results);
  }
  return results;
}
