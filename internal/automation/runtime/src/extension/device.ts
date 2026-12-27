import type { ObservableState } from "@swipt/api";
import type {
  ApplicationStateEvent,
  CrashReport,
  DeviceInfo,
  DisplayState,
  InstalledApplication,
  InstallOptions,
  InstallProgress,
  LogEntry,
  LogOptions,
  SimulatedLocation,
} from "@swipt/api/device";
import type { FileHandle } from "@swipt/api/file-system";

import { invoke, stream } from "./async";
import { fileLocation, fileOf, handleOfPath } from "./files";
import { act, check, optionsOf, signalOf, type Options } from "./options";

const state = <T>(name: string): ObservableState<T> =>
  Object.freeze({
    get: (options?: Options) =>
      invoke<T>("device.state", [name], {
        signal: signalOf(check(options, [])),
      }),
    values: (options?: Options) =>
      stream<T>("device.state", [name], signalOf(check(options, [])), "latest"),
  });

const bundleIdOf = (bundleId: unknown): string => {
  if (typeof bundleId !== "string") {
    throw new TypeError("the bundle ID must be a string");
  }
  return bundleId;
};

export const info = (options?: Options) =>
  invoke<DeviceInfo>("device.info", [], {
    signal: signalOf(check(options, [])),
  });
export const foregroundApplication = state<string>("foreground");
export const locked = state<boolean>("locked");
export const displayState = state<DisplayState>("display");
export const simulatedLocation = Object.freeze({
  ...state<SimulatedLocation | null>("simulatedLocation"),
  set: (location: SimulatedLocation | null, options?: Options) => {
    if (location === undefined) {
      throw new TypeError("the location must be an object or null");
    }
    return act("device.setSimulatedLocation", [location], check(options, []));
  },
});
export const unlock = (options?: Options) =>
  act("device.unlock", [], check(options, []));

export const applicationEvents = (options?: Options) =>
  stream<ApplicationStateEvent>(
    "device.applicationEvents",
    [],
    signalOf(check(options, [])),
    "all",
    (value) => Object.freeze(value as ApplicationStateEvent),
  );
export const logs = (options?: LogOptions) =>
  stream<LogEntry>(
    "device.logs",
    [optionsOf(options, ["process", "pid", "subsystem", "category", "level"])],
    signalOf(options),
    "all",
    (value) => Object.freeze(value as LogEntry),
  );
const reportNameOf = (name: unknown): string => {
  if (typeof name !== "string") {
    throw new TypeError("the crash report's name must be a string");
  }
  return name;
};

export const crashReports = (options?: Options) =>
  invoke<CrashReport[]>("device.crashReports", [], {
    signal: signalOf(check(options, [])),
  });
export const crashReport = (name: string, options?: Options) =>
  invoke<string>("device.crashReport", [reportNameOf(name)], {
    signal: signalOf(check(options, [])),
  });
export const deleteCrashReport = (name: string, options?: Options) =>
  act("device.deleteCrashReport", [reportNameOf(name)], check(options, []));
export const installedApplications = (options?: Options) =>
  invoke<InstalledApplication[]>("device.installedApplications", [], {
    signal: signalOf(check(options, [])),
  });
export const applicationIcon = async (bundleId: string, options?: Options) =>
  handleOfPath(
    await invoke<string>("device.applicationIcon", [bundleIdOf(bundleId)], {
      signal: signalOf(check(options, [])),
    }),
  );
export const launchApplication = (
  bundleId: string,
  options?: Options & { readonly url?: string; readonly restart?: boolean },
) =>
  act(
    "device.launchApplication",
    [bundleIdOf(bundleId), optionsOf(options, ["url", "restart"])],
    options,
  );

export const runningApplications = (options?: Options) =>
  invoke<{ bundleId: string; name: string; pids: number[] }[]>(
    "device.runningApplications",
    [],
    { signal: signalOf(check(options, [])) },
  );
export const terminateApplication = (bundleId: string, options?: Options) =>
  invoke<boolean>("device.terminateApplication", [bundleIdOf(bundleId)], {
    signal: signalOf(check(options, [])),
  });

type InstallEvent =
  | InstallProgress
  | { readonly installed: InstalledApplication }
  | { readonly done: true };

const progressOf = (
  options: unknown,
): ((progress: InstallProgress) => void) | undefined => {
  const { onProgress } = check(options, ["onProgress"]);
  if (onProgress !== undefined && typeof onProgress !== "function") {
    throw new TypeError("onProgress must be a function");
  }
  return onProgress as ((progress: InstallProgress) => void) | undefined;
};

export const installApplication = async (
  file: FileHandle | string,
  options?: InstallOptions,
): Promise<InstalledApplication> => {
  const onProgress = progressOf(options);
  const location = fileLocation(fileOf(file, "the build"))!;
  for await (const event of stream<InstallEvent>(
    "device.install",
    [location.root, location.path],
    signalOf(options),
    "all",
  )) {
    if ("installed" in event) {
      return Object.freeze(event.installed);
    }
    if (!("done" in event)) {
      onProgress?.(Object.freeze(event));
    }
  }
  throw new Error("the installation ended without a result");
};

export const uninstallApplication = async (
  bundleId: string,
  options?: InstallOptions,
): Promise<void> => {
  const onProgress = progressOf(options);
  for await (const event of stream<InstallEvent>(
    "device.uninstall",
    [bundleIdOf(bundleId)],
    signalOf(options),
    "all",
  )) {
    if ("done" in event || "installed" in event) {
      return;
    }
    onProgress?.(Object.freeze(event));
  }
};

export const pasteboard = (options?: Options) =>
  invoke<string | null>("device.pasteboard", [], {
    signal: signalOf(check(options, [])),
  });
export const setPasteboard = (text: string | null, options?: Options) => {
  if (text !== null && typeof text !== "string") {
    throw new TypeError("the text must be a string or null");
  }
  return act("device.setPasteboard", [text], check(options, []));
};
