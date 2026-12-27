const outside = () => {
  throw new Error(
    "@swipt/api/accessibility runs inside Swipt; build the swiplet with `swipt project build`",
  );
};

export const snapshot = outside;
export const find = outside;
export const waitFor = outside;
export const tap = outside;
export const scroll = outside;
export const setText = outside;
export const perform = outside;
