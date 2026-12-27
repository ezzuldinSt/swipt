import { inspect } from "../shared/inspect";
import { hoist, replHead } from "./head";
import { native } from "./native";

export interface Position {
  file: string;
  line: number;
  column: number;
}

export interface Frame extends Position {
  function: string;
}

const keptInputs = 256;
const inputColumns = new Map<string, [output: number, input: number][][]>();

export const setInputColumns = (
  id: string,
  columns: [output: number, input: number][][],
): void => {
  inputColumns.set(id, columns);
  if (inputColumns.size > keptInputs) {
    inputColumns.delete(inputColumns.keys().next().value!);
  }
};

const located = (line: number, column: number): Position => {
  column = line === 1 ? column - native.extensionHead.length : column;
  return native.locate(line, column) ?? { file: "extension.js", line, column };
};

const frame = (
  name: string,
  url: string,
  line: number,
  column: number,
): Frame | undefined => {
  let position: Position;
  if (url === "extension.js") {
    position = located(line, column);
  } else if (/^input-\d+\.js$/.test(url)) {
    const anchors = inputColumns.get(
      url.slice("input-".length, -".js".length),
    )?.[line - 1] ?? [[line === 1 ? replHead.length + 1 : 1, 1]];
    const [output, input] =
      anchors.findLast(([start]) => start <= column) ?? anchors[0];
    position = { file: "input.js", line, column: input + column - output };
  } else {
    return undefined;
  }
  return {
    function: name === "global code" ? "" : name,
    ...position,
    column: Math.max(position.column, 1),
  };
};

// A line of a stack as JavaScriptCore writes it, `name@file:line:column`, and
// as QuickJS does, `    at name (file:line:column)` or `    at file:line:column`.
// Only the first was read, so on the engines that run QuickJS no error told
// where in the script it was thrown.
const stackLine = (
  text: string,
): [name: string, url: string, line: number, column: number] | undefined => {
  const core = /^(.*?)@(.+):(\d+):(\d+)$/.exec(text);
  if (core !== null) {
    return [core[1], core[2], Number(core[3]), Number(core[4])];
  }
  const quick = /^\s*at (?:(.*?) \((.+):(\d+):(\d+)\)|(.+):(\d+):(\d+))$/.exec(
    text,
  );
  if (quick === null) {
    return undefined;
  }
  const name = quick[1] ?? "";
  return [
    name === "<anonymous>" || name === "<eval>" ? "" : name,
    quick[2] ?? quick[5],
    Number(quick[3] ?? quick[6]),
    Number(quick[4] ?? quick[7]),
  ];
};

export const framesOf = (
  error: Error & {
    line?: number;
    column?: number;
    sourceURL?: string;
    fileName?: string;
    lineNumber?: number;
    columnNumber?: number;
  },
): Frame[] => {
  const frames: Frame[] = [];
  for (const text of String(error.stack ?? "").split("\n")) {
    const match = stackLine(text);
    if (match?.[0] === hoist) {
      return [];
    }
    const found = match && frame(...match);
    if (found) {
      frames.push(found);
    }
  }
  const url = error.sourceURL ?? error.fileName;
  const line = error.line ?? error.lineNumber ?? 0;
  if (frames.length === 0 && url !== undefined && line > 0) {
    const found = frame("", url, line, error.column ?? error.columnNumber ?? 1);
    if (found) {
      frames.push(found);
    }
  }
  return frames;
};

const where = (frame: Frame): string => {
  const position = `${frame.file}:${frame.line}:${frame.column}`;
  return frame.function === "" ? position : `${frame.function} (${position})`;
};

export const stackOf = (error: Error): string =>
  framesOf(error)
    .map((item) => `\n    at ${where(item)}`)
    .join("");

export const describe = (error: unknown): string => {
  try {
    if (!(error instanceof Error)) {
      return `Uncaught ${inspect(error)}`;
    }
    return `${error.name}: ${error.message}${stackOf(error)}`;
  } catch {
    return "the thrown value could not be described";
  }
};

export const reportException = (error: unknown): void =>
  native.print("error", describe(error));

export const format = (value: unknown): string => {
  if (typeof value === "string") {
    return value.replace(
      /^(.*)@extension\.js:(\d+):(\d+)$/gm,
      (_text, name: string, line: string, column: string) => {
        const found = located(Number(line), Number(column));
        return `${name}@${found.file}:${found.line}:${found.column}`;
      },
    );
  }
  if (value instanceof Error) {
    return describe(value);
  }
  return inspect(value);
};

export const formatAll = (...values: unknown[]): string =>
  values.map(format).join(" ");

export const jsonOf = (value: unknown): string => {
  try {
    return (
      JSON.stringify(value, (_key, item: unknown) => {
        if (typeof item === "bigint") {
          return String(item);
        }
        if (item instanceof Map) {
          return Object.fromEntries(
            Array.from(item, ([key, entry]) => [
              typeof key === "string" ? key : inspect(key),
              entry,
            ]),
          );
        }
        if (item instanceof Set) {
          return Array.from(item);
        }
        if (item instanceof Error) {
          return { name: item.name, message: item.message };
        }
        if (item instanceof ArrayBuffer) {
          return Array.from(new Uint8Array(item));
        }
        if (item instanceof DataView) {
          return Array.from(
            new Uint8Array(item.buffer, item.byteOffset, item.byteLength),
          );
        }
        if (ArrayBuffer.isView(item)) {
          return Array.from(item as unknown as ArrayLike<unknown>);
        }
        return item;
      }) ?? "null"
    );
  } catch {
    return "null";
  }
};
