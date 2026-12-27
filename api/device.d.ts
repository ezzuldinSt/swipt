import type { CallOptions, ObservableState } from "./index";
import type { FileHandle } from "./file-system";

export type DisplayState = "off" | "dimmed" | "inactiveOn" | "activeOn";

export interface DeviceInfo {
  readonly name: string;
  readonly model: string;
  readonly os: string;
  readonly build: string;
  readonly language: string;
  readonly screen: {
    readonly width: number;
    readonly height: number;
    readonly scale: number;
    readonly orientation: "portrait" | "portraitUpsideDown" | "landscape";
  };
}

export interface InstalledApplication {
  readonly bundleId: string;
  readonly name: string;
  readonly version?: string;
  readonly build?: string;
}

export interface RunningApplication {
  readonly bundleId: string;
  readonly name: string;
  /** The processes of its bundle: its own first, then those of its extensions. */
  readonly pids: readonly number[];
}

export interface ApplicationStateEvent {
  readonly type: "launch" | "foreground" | "background";
  readonly bundleId: string;
  readonly pid: number;
  readonly time: number;
}

export interface SimulatedLocation {
  readonly latitude: number;
  readonly longitude: number;
}

/** The os_log types of <os/log.h>, from the least severe: debug, info, default (notice), error and fault. */
export type LogLevel = "debug" | "info" | "default" | "error" | "fault";

export interface LogEntry {
  /** Milliseconds since the epoch. */
  readonly time: number;
  readonly pid: number;
  /** The name of the process's executable, such as "MobileSafari". */
  readonly process: string;
  readonly level: LogLevel | (string & {});
  /** The os_log subsystem and category; an NSLog line has none. */
  readonly subsystem?: string;
  readonly category?: string;
  readonly message: string;
}

export interface LogOptions extends CallOptions {
  /** Only this process: the name of its executable, or the bundle ID of an installed app, whose extensions count too. */
  readonly process?: string;
  /** Only this process ID; the device then sends nothing else. */
  readonly pid?: number;
  readonly subsystem?: string;
  readonly category?: string;
  /** The least severe level delivered; the default, debug, delivers every level. */
  readonly level?: LogLevel;
}

export interface CrashReport {
  /** The report's file name, such as "Example-2026-11-07-101112.ips". */
  readonly name: string;
  /** The name of the process that crashed. */
  readonly process: string;
  readonly bundleId?: string;
  /** When it crashed, in milliseconds since the epoch; 0 when the report does not say. */
  readonly date: number;
  /** Apple's kind of report: "309" for a crash, "298" for a jetsam (memory) event. */
  readonly bugType?: string;
  readonly os?: string;
  /** The app's version, with its build in parentheses. */
  readonly version?: string;
  readonly pid?: number;
  /** The Mach exception and signal, such as "EXC_CRASH (SIGABRT)", with its subtype when there is one. */
  readonly exception?: string;
  /** Why the process ended, such as "SIGNAL 6: Abort trap: 6" or a watchdog's explanation. */
  readonly termination?: string;
}

export interface InstallProgress {
  /**
   * "Uploading" while the build goes to the device, then the installation proxy's stages, such as
   * "VerifyingApplication" and "InstallingApplication"; an uninstall has "RemovingApplication".
   */
  readonly stage: string;
  /** 0 to 100, or -1 before the device says. */
  readonly percent: number;
}

export interface InstallOptions extends CallOptions {
  readonly onProgress?: (progress: InstallProgress) => void;
}

export declare function info(options?: CallOptions): Promise<DeviceInfo>;
export declare const foregroundApplication: ObservableState<string>;
export declare const locked: ObservableState<boolean>;
export declare const displayState: ObservableState<DisplayState>;
export declare function unlock(options?: CallOptions): Promise<void>;

export declare function applicationEvents(
  options?: CallOptions,
): AsyncIterable<ApplicationStateEvent>;
/**
 * The unified log as it is written: the NSLog and os_log messages of every process, or of the
 * one picked. Entries arrive in order; a stream read too slowly ends with an error once 1000
 * entries wait unread, so narrow an idle stream to the app in hand.
 *
 * @example
 * for await (const entry of device.logs({ process: "com.example.app", level: "info" })) {
 *   console.log(entry.level, entry.subsystem, entry.category, entry.message);
 * }
 */
export declare function logs(options?: LogOptions): AsyncIterable<LogEntry>;
/** The device's crash reports, newest first, after it moved pending ones into place. */
export declare function crashReports(
  options?: CallOptions,
): Promise<CrashReport[]>;
/** A report's text: its JSON header line, then the JSON body of the .ips file. */
export declare function crashReport(
  name: string,
  options?: CallOptions,
): Promise<string>;
export declare function deleteCrashReport(
  name: string,
  options?: CallOptions,
): Promise<void>;
export declare function installedApplications(
  options?: CallOptions,
): Promise<InstalledApplication[]>;
/** Answers a PNG file in cacheDirectory. */
export declare function applicationIcon(
  bundleId: string,
  options?: CallOptions,
): Promise<FileHandle>;
export declare function launchApplication(
  bundleId: string,
  options?: CallOptions & { url?: string; restart?: boolean },
): Promise<void>;
/**
 * Installs a build: an .ipa in dataDirectory, cacheDirectory or the assets, or a path in
 * dataDirectory, signed for this device as a development or ad hoc build. An app that is
 * installed is replaced, keeping its data. Answers the app the build holds.
 *
 * @example
 * const app = await device.installApplication("builds/Example.ipa", {
 *   onProgress: ({ stage, percent }) => console.log(stage, percent),
 * });
 * await device.launchApplication(app.bundleId);
 */
export declare function installApplication(
  file: FileHandle | string,
  options?: InstallOptions,
): Promise<InstalledApplication>;
/** The installed apps that have a process now, in the front or behind it, by bundle identifier. */
export declare function runningApplications(
  options?: CallOptions,
): Promise<RunningApplication[]>;
/**
 * Ends an app's processes, as a swipe up in the app switcher does, and waits until they are
 * gone; its next launch starts it afresh. Answers whether it was running. SpringBoard is refused.
 */
export declare function terminateApplication(
  bundleId: string,
  options?: CallOptions,
): Promise<boolean>;
/** Removes an app and its data. */
export declare function uninstallApplication(
  bundleId: string,
  options?: InstallOptions,
): Promise<void>;

export declare function pasteboard(
  options?: CallOptions,
): Promise<string | null>;
export declare function setPasteboard(
  text: string | null,
  options?: CallOptions,
): Promise<void>;

/**
 * The WGS-84 location Swipt simulates, kept across restarts of Swipt until it is
 * set to null or the swiplet that set it is removed. iOS reports the real location
 * while Swipt is not connected to the device, and has no call that reads the
 * simulated location back, so get answers what Swipt last set.
 */
export declare const simulatedLocation: ObservableState<SimulatedLocation | null> & {
  set(location: SimulatedLocation | null, options?: CallOptions): Promise<void>;
};
