import {
  find,
  perform,
  scroll,
  setText,
  snapshot,
  tap,
  waitFor as waitForElement,
} from "./accessibility";
import * as deviceModule from "./device";
import { decode, handleOf, RasterImage } from "./image";
import * as inputModule from "./input";
import { locate } from "./locate";
import { marks } from "./marks";
import {
  find as findOnScreen,
  frames,
  openRecording,
  record,
  screenshot,
  waitFor,
  waitForChange,
  waitForStable,
} from "./screen";

export const accessibility = Object.freeze({
  snapshot,
  find,
  waitFor: waitForElement,
  tap,
  scroll,
  setText,
  perform,
});
export const input = Object.freeze({ ...inputModule });
export const device = Object.freeze({ ...deviceModule });
export const screen = Object.freeze({
  screenshot,
  find: findOnScreen,
  locate,
  marks,
  frames,
  waitFor,
  waitForChange,
  waitForStable,
  record,
  openRecording,
});
export const image = Object.freeze({ decode });
export { handleOf, RasterImage };
