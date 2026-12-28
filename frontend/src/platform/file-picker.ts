/**
 * Returns the HTML accept attribute suited for both desktop file pickers and
 * mobile OS photo libraries without forcing re-encoding or compression.
 */
export const PHOTO_ACCEPT_ATTR =
  'image/jpeg,image/png,image/webp,image/heic,image/heif,image/gif,image/avif,image/tiff,.jpg,.jpeg,.png,.webp,.heic,.heif,.gif,.avif,.tif,.tiff';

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
