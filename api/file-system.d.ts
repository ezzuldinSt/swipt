export declare const dataDirectory: DirectoryHandle;
/**
 * Holds the files Swipt keeps for the Swiplet by default: screen recordings and their exports, and application icons.
 * The system may delete its contents when storage runs low; clearing the Swiplet's data or deleting the Swiplet removes it.
 */
export declare const cacheDirectory: DirectoryHandle;
export declare const assets: DirectoryHandle;

/**
 * The sandbox container of an installed app on the device: its Documents, Library and tmp, read
 * and written through the device's house_arrest service. The device opens the whole container of
 * an app it can debug, a development build; with documents set, it opens the Documents directory
 * alone, which an App Store app with file sharing on allows too. The handles' uri is
 * app://BUNDLE-ID/PATH; their files are read with text(), bytes() or stream(), or copied to
 * dataDirectory, and have no path on this computer.
 *
 * @example
 * const container = applicationContainer("com.example.app");
 * for (const entry of await container.directory("Documents").list()) {
 *   console.log(entry.name);
 * }
 * const text = await container.file("Library/Preferences/com.example.app.plist").bytes();
 */
export declare function applicationContainer(
  bundleId: string,
  options?: { readonly documents?: boolean },
): DirectoryHandle;

export interface FileStat {
  readonly size: number;
  readonly modified: number;
}

export interface DirectoryHandle {
  readonly uri: string;
  readonly name: string;
  file(path: string): FileHandle;
  directory(path: string): DirectoryHandle;
  exists(): Promise<boolean>;
  create(): Promise<void>;
  list(): Promise<(FileHandle | DirectoryHandle)[]>;
  delete(): Promise<void>;
}

export interface FileHandle {
  readonly uri: string;
  readonly name: string;
  stat(): Promise<FileStat | null>;
  text(): Promise<string>;
  bytes(): Promise<Uint8Array>;
  stream(): ReadableStream<Uint8Array>;
  write(
    data:
      | string
      | ArrayBuffer
      | ArrayBufferView
      | Blob
      | ReadableStream<ArrayBuffer | ArrayBufferView>,
  ): Promise<void>;
  copy(to: FileHandle): Promise<void>;
  move(to: FileHandle): Promise<void>;
  delete(): Promise<void>;
}
