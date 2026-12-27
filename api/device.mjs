const outside = () => {
  throw new Error(
    "@swipt/api/device runs inside Swipt; build the swiplet with `swipt project build`",
  );
};

export const info = outside;
export const foregroundApplication = undefined;
export const locked = undefined;
export const displayState = undefined;
export const unlock = outside;
export const applicationEvents = outside;
export const logs = outside;
export const crashReports = outside;
export const crashReport = outside;
export const deleteCrashReport = outside;
export const installedApplications = outside;
export const applicationIcon = outside;
export const launchApplication = outside;
export const runningApplications = outside;
export const terminateApplication = outside;
export const installApplication = outside;
export const uninstallApplication = outside;
export const pasteboard = outside;
export const setPasteboard = outside;
export const simulatedLocation = undefined;
