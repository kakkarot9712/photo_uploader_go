import { Capacitor, registerPlugin } from '@capacitor/core';

export type MediaPermissionStatus = 'granted' | 'limited' | 'denied';

export interface MediaPermissionResult {
  status: MediaPermissionStatus;
  hasMediaLocation: boolean;
}

export interface DeviceAlbum {
  id: string;
  name: string;
  count: number;
  coverId: string;
}

export interface DevicePhoto {
  id: string;
  name: string;
  mimeType: string;
  size: number;
  width: number;
  height: number;
  dateModified: number;
  bucketId: string;
  bucketName: string;
  previewUrl: string;
  /** Present immediately when the cached grid thumbnail already exists on disk. */
  thumbUrl?: string;
}

export interface PreparedOriginal {
  id: string;
  name: string;
  mimeType: string;
  size: number;
  dateModified: number;
  bucketName: string;
  url: string;
}

interface DeviceGalleryPlugin {
  checkMediaPermission(): Promise<MediaPermissionResult>;
  requestMediaPermission(): Promise<MediaPermissionResult>;
  getAlbums(): Promise<{ totalCount: number; albums: DeviceAlbum[] }>;
  listPhotos(options: {
    bucketId?: string;
    limit?: number;
    offset?: number;
    thumbSize?: number;
  }): Promise<{ photos: DevicePhoto[]; hasMore: boolean }>;
  getThumbnail(options: { id: string; size?: number }): Promise<{ url: string }>;
  prepareOriginals(options: { ids: string[] }): Promise<{ files: PreparedOriginal[] }>;
}

const nativePlugin = registerPlugin<DeviceGalleryPlugin>('DeviceGallery');

const thumbCache = new Map<string, string>();

export function isDeviceGallerySupported(): boolean {
  return Capacitor.isNativePlatform() && Capacitor.getPlatform() === 'android';
}

export const deviceGallery = {
  checkPermission: () => nativePlugin.checkMediaPermission(),
  requestPermission: () => nativePlugin.requestMediaPermission(),
  getAlbums: () => nativePlugin.getAlbums(),
  listPhotos: (options: { bucketId?: string; limit?: number; offset?: number; thumbSize?: number }) =>
    nativePlugin.listPhotos(options),
  async getThumbnailUrl(id: string, size = 256): Promise<string> {
    const key = `${id}:${size}`;
    const cached = thumbCache.get(key);
    if (cached) return cached;
    const { url } = await nativePlugin.getThumbnail({ id, size });
    thumbCache.set(key, url);
    return url;
  },
  async loadOriginalFiles(ids: string[]): Promise<File[]> {
    if (ids.length === 0) return [];
    const { files } = await nativePlugin.prepareOriginals({ ids });
    const out: File[] = [];
    for (const meta of files) {
      const resp = await fetch(meta.url);
      if (!resp.ok) {
        throw new Error(`Failed to read original file "${meta.name}".`);
      }
      const blob = await resp.blob();
      const file = new File([blob], meta.name, {
        type: meta.mimeType || blob.type || 'image/jpeg',
        lastModified: meta.dateModified > 0 ? meta.dateModified * 1000 : Date.now(),
      });
      out.push(file);
    }
    return out;
  },
};
