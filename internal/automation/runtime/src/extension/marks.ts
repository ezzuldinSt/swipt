import type { Point, Rect } from "@swipt/api";
import type { TapResult } from "@swipt/api/accessibility";
import type {
  ScreenMark,
  ScreenMarks as ScreenMarksInterface,
} from "@swipt/api/screen";

import { snapshot as readSnapshot, tap as tapElement } from "./accessibility";
import type { AccessibilityElement } from "./elements";
import { imageResult, rectOf, run, type RasterImage } from "./image";
import { tap as tapPoint } from "./input";
import { optionsOf, signalOf, type Options } from "./options";

// The roles that hold other elements rather than being tapped themselves, the
// ones that show content, and the ones that say nothing of what an element is
// (internal/device/view.go structuralRoles, contentRoles, genericRoles).
const structural = [
  "application",
  "window",
  "alert",
  "sheet",
  "dialog",
  "popover",
  "navigationBar",
  "tabBar",
  "toolbar",
  "statusBar",
  "table",
  "collectionView",
  "outline",
  "webView",
  "keyboard",
  "menu",
  "picker",
  "segmentedControl",
  "tabGroup",
  "radioGroup",
  "scrollView",
];
const content = ["text", "heading", "image"];
const generic = ["other", "element", "group"];

const defaultLimit = 150;
const largestLimit = 400;
// With fewer marks than this from accessibility, as on a game or a canvas,
// the text of the frame is read too.
const sparse = 3;
// An element thinner than this in either direction is a hairline or a
// separator, not something to tap.
const smallest = 4;
const clipped = 80;

const isControl = (element: AccessibilityElement): boolean =>
  !structural.includes(element.role) &&
  !content.includes(element.role) &&
  !generic.includes(element.role) &&
  element.role !== "cell";

const textOf = (element: AccessibilityElement): string =>
  element.label ?? element.value ?? element.placeholder ?? "";

const clip = (text: string): string => {
  const line = text.replace(/\s+/g, " ").trim();
  const characters = [...line];
  return characters.length <= clipped
    ? line
    : `${characters.slice(0, clipped - 1).join("")}…`;
};

const overlap = (a: Rect, b: Rect): Rect | null => {
  const left = Math.max(a[0], b[0]);
  const top = Math.max(a[1], b[1]);
  const right = Math.min(a[0] + a[2], b[0] + b[2]);
  const bottom = Math.min(a[1] + a[3], b[1] + b[3]);
  return right - left > 0 && bottom - top > 0
    ? [left, top, right - left, bottom - top]
    : null;
};

const holds = (frame: Rect, at: Point): boolean =>
  at[0] >= frame[0] &&
  at[0] <= frame[0] + frame[2] &&
  at[1] >= frame[1] &&
  at[1] <= frame[1] + frame[3];

interface Found {
  source: "accessibility" | "text";
  role: string;
  text: string;
  frame: Rect;
  point: Point;
  element?: AccessibilityElement;
}

// collect walks a tree for what a tap can aim at: every control and cell that
// shows on the screen, and outside of those the text and images that stand
// alone, which apps often make tappable without saying so. The keys of the
// keyboard are left out: text goes in with input.type.
const collect = (
  root: AccessibilityElement,
  screen: Rect,
  area: Rect | undefined,
  out: Found[],
): void => {
  const visit = (element: AccessibilityElement, covered: boolean) => {
    if (element.role === "keyboard" || element.inert) {
      return;
    }
    const control = isControl(element) || element.role === "cell";
    const shown =
      element.frame !== undefined &&
      element.point !== undefined &&
      !element.offScreen &&
      holds(screen, element.point) &&
      (area === undefined || holds(area, element.point));
    const visible =
      shown && element.frame !== undefined
        ? overlap(element.frame, screen)
        : null;
    const sized =
      visible !== null && visible[2] >= smallest && visible[3] >= smallest;
    const text = textOf(element);
    const alone =
      !covered &&
      !structural.includes(element.role) &&
      text !== "" &&
      !element.children.some((child) => child.frame !== undefined);
    if (sized && (control || alone)) {
      out.push({
        source: "accessibility",
        role: element.role,
        text,
        frame: visible!,
        point: element.point!,
        element,
      });
    }
    for (const child of element.children) {
      visit(child, covered || control);
    }
  };
  visit(root, false);
};

// ordered puts the marks in reading order: rows from the top, each from the
// left. A mark joins the row whose first mark spans its middle.
const ordered = (found: Found[]): Found[] => {
  const byTop = [...found].sort(
    (a, b) => a.frame[1] - b.frame[1] || a.frame[0] - b.frame[0],
  );
  const rows: Found[][] = [];
  for (const mark of byTop) {
    const middle = mark.frame[1] + mark.frame[3] / 2;
    const row = rows[rows.length - 1];
    if (
      row !== undefined &&
      middle >= row[0].frame[1] &&
      middle <= row[0].frame[1] + row[0].frame[3]
    ) {
      row.push(mark);
    } else {
      rows.push([mark]);
    }
  }
  return rows.flatMap((row) => row.sort((a, b) => a.frame[0] - b.frame[0]));
};

const elements = new WeakMap<ScreenMark, AccessibilityElement>();

export class ScreenMarks implements ScreenMarksInterface {
  declare readonly app: string;
  declare readonly image: RasterImage;
  declare readonly marks: readonly ScreenMark[];
  declare readonly truncated?: true;

  get(id: number): ScreenMark {
    const mark = this.marks.find((it) => it.id === id);
    if (mark === undefined) {
      throw new RangeError(
        this.marks.length === 0
          ? `there is no mark ${id}: the screen has no marks`
          : `there is no mark ${id}: the marks are 1 to ${this.marks.length}`,
      );
    }
    return mark;
  }

  tap(id: number, options?: Options): Promise<TapResult> {
    const mark = this.get(id);
    const element = elements.get(mark);
    if (element !== undefined) {
      return tapElement(element, options);
    }
    const { observe } = optionsOf(options, [
      "timeoutMs",
      "verify",
      "recover",
      "observe",
      "scroll",
    ]);
    return tapPoint(mark.point, {
      verify: true,
      ...(observe === undefined ? {} : { observe }),
      ...(signalOf(options) === undefined ? {} : { signal: signalOf(options) }),
    } as Options);
  }

  toString(): string {
    const lines = this.marks.map((mark) => {
      const parts = [`#${mark.id}`, mark.role];
      if (mark.text !== "") {
        parts.push(JSON.stringify(clip(mark.text)));
      }
      const element = elements.get(mark);
      if (
        element?.value !== undefined &&
        element.value !== mark.text &&
        !element.secure
      ) {
        parts.push(`value=${JSON.stringify(clip(element.value))}`);
      }
      for (const flag of ["disabled", "selected", "focused"] as const) {
        if (element?.[flag]) {
          parts.push(flag);
        }
      }
      if (mark.source === "text") {
        parts.push("(read off the screen)");
      }
      parts.push(`[${mark.frame.map(Math.round).join(",")}]`);
      return parts.join(" ");
    });
    const head = `${this.app}: ${this.marks.length} marks${this.truncated ? ", more left out" : ""}`;
    return [head, ...lines].join("\n");
  }
}

export const marks = async (options?: Options): Promise<ScreenMarks> => {
  const {
    text,
    region,
    limit = defaultLimit,
    scale = 1,
  } = optionsOf(options, ["text", "region", "limit", "scale"]);
  if (text !== undefined && typeof text !== "boolean") {
    throw new TypeError("text must be a boolean");
  }
  if (
    typeof limit !== "number" ||
    !Number.isInteger(limit) ||
    limit < 1 ||
    limit > largestLimit
  ) {
    throw new RangeError(`limit must be an integer from 1 to ${largestLimit}`);
  }
  if (typeof scale !== "number" || !(scale > 0 && scale <= 1)) {
    throw new RangeError("scale must be above 0 and at most 1");
  }
  const area = region === undefined ? undefined : rectOf(region, "region");
  const signal = signalOf(options);
  const [snapshot, frame] = await Promise.all([
    readSnapshot(signal === undefined ? undefined : { signal }),
    imageResult(run("screen.get", {}, [], signal)),
  ]);
  const screen = frame.frame;
  const found: Found[] = [];
  collect(snapshot.root, screen, area, found);
  if (snapshot.system !== undefined) {
    collect(snapshot.system, screen, area, found);
  }
  if (text === true || (text === undefined && found.length < sparse)) {
    const lines = await frame.recognizeText({
      ...(signal === undefined ? {} : { signal }),
      ...(area === undefined ? {} : { region: area }),
    });
    for (const line of lines) {
      const center = line.center as Point;
      if (
        line.text.trim() === "" ||
        found.some(
          (mark) => mark.element !== undefined && holds(mark.frame, center),
        )
      ) {
        continue;
      }
      found.push({
        source: "text",
        role: "text",
        text: line.text,
        frame: line.frame as Rect,
        point: center,
      });
    }
  }
  const inOrder = ordered(found);
  const kept = inOrder.slice(0, limit as number);
  const listed = kept.map((mark, index) => {
    const frozen: ScreenMark = Object.freeze({
      id: index + 1,
      source: mark.source,
      role: mark.role,
      text: mark.text,
      frame: Object.freeze(mark.frame) as Rect,
      point: Object.freeze(mark.point) as Point,
      ...(mark.element === undefined ? {} : { element: mark.element }),
    });
    if (mark.element !== undefined) {
      elements.set(frozen, mark.element);
    }
    return frozen;
  });
  const base = scale === 1 ? frame : frame.resize(scale as number);
  const image = base.annotate(listed);
  const result = Object.create(ScreenMarks.prototype) as ScreenMarks;
  Object.assign(result, {
    app: snapshot.app,
    image,
    marks: Object.freeze(listed),
    ...(inOrder.length > kept.length ? { truncated: true } : {}),
  });
  return Object.freeze(result);
};
