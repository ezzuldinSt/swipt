export const dataDirectory = undefined;
export const cacheDirectory = undefined;
export const assets = undefined;
export const applicationContainer = () => {
  throw new Error(
    "@swipt/api/file-system runs inside Swipt; build the swiplet with `swipt project build`",
  );
};
