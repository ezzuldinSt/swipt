import { inspect } from "../shared/inspect";
import { appIntents } from "./app-intents";
import { chunk } from "./chunks";
import { failureOf } from "./errors";
import { modules } from "./extension";
import { dataDirectory } from "./files";
import { jsonOf, setInputColumns } from "./format";
import { native } from "./native";

const show = (image: unknown): void => {
  native.show(chunk("api").handleOf(image, "show's argument").showBytes());
};

const outcome = (value: unknown): string => {
  if (value === undefined) {
    return "";
  }
  const { handleOf, RasterImage } = chunk("api");
  if (value instanceof RasterImage) {
    return JSON.stringify({ image: native.put(handleOf(value).showBytes()) });
  }
  // The script has run by now: a value that cannot be shown is told as that,
  // not as a failure of the script, which a caller would run again.
  let text: string;
  try {
    text = inspect(value);
  } catch (error) {
    text = `<a value that cannot be shown: ${String((error as Error)?.message ?? error)}>`;
  }
  return `{"text":${JSON.stringify(text)},"json":${jsonOf(value)}}`;
};

export const replGlobals = () => {
  const { accessibility, input, device, screen, image } = chunk("api");
  return {
    accessibility,
    input,
    device,
    screen,
    image,
    dataDirectory: dataDirectory(),
    appIntents,
    show,
  };
};

const namespaces = new Map<string, object>();

const load = (specifier: string, name?: string): unknown => {
  let namespace = namespaces.get(specifier);
  if (namespace === undefined) {
    if (!Object.hasOwn(modules, specifier)) {
      throw new TypeError(
        `the REPL can't import ${JSON.stringify(specifier)}; it can import ${Object.keys(modules).join(", ")}`,
      );
    }
    const exported = modules[specifier]() as { __esModule?: boolean };
    const descriptors: PropertyDescriptorMap =
      Object.getOwnPropertyDescriptors(exported);
    delete descriptors.__esModule;
    if (!exported.__esModule) {
      descriptors.default = { value: exported, enumerable: true };
    }
    descriptors[Symbol.toStringTag] = { value: "Module" };
    namespace = Object.freeze(Object.create(null, descriptors)) as object;
    namespaces.set(specifier, namespace);
  }
  if (name === undefined) {
    return namespace;
  }
  if (!(name in namespace)) {
    throw new SyntaxError(
      `the module ${JSON.stringify(specifier)} has no export named ${JSON.stringify(name)}`,
    );
  }
  return (namespace as Record<string, unknown>)[name];
};

const dynamicImport = async (specifier: unknown): Promise<unknown> =>
  load(String(specifier));

// A script's variables outlive it, so one called screen or image takes the
// place of the SDK's for the rest of the session. That may be meant, as an
// image shown by the next script; it is told once, since the failure it
// leads to later, "screen.find is not a function", does not say why.
const replaced = new Set<string>();
const tellReplaced = () => {
  for (const [name, value] of Object.entries(replGlobals())) {
    if (
      !replaced.has(name) &&
      name !== "dataDirectory" &&
      (globalThis as Record<string, unknown>)[name] !== value
    ) {
      replaced.add(name);
      console.warn(
        `the variable ${name} stands in place of the SDK's ${name} in the scripts after this one, until the session is reset; give it another name to keep both`,
      );
    }
  }
};

export function launch(
  script: (
    staticImport: typeof load,
    importCall: typeof dynamicImport,
  ) => Promise<unknown>,
  columns: [output: number, input: number][][],
  id: string,
  request: string,
): void {
  const { args = [], program }: { args?: string[]; program: boolean } =
    JSON.parse(request);
  setInputColumns(id, columns);
  Object.defineProperty(globalThis, "args", {
    value: args,
    writable: true,
    configurable: true,
    enumerable: false,
  });
  void script(load, dynamicImport)
    .then((value) => {
      tellReplaced();
      return program ? "" : outcome(value);
    })
    .then(
      (output) => native.finish("", output, id),
      (error) => native.finish(failureOf(error), "", id),
    );
}
