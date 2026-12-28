// Debugs apps of an iPhone through the Swipt server of this computer, which speaks the Debug
// Adapter Protocol on the port it serves its API on.
const vscode = require("vscode");
const fs = require("fs");
const os = require("os");
const path = require("path");

// The server keeps its port in its folder.
function settingsFile() {
  switch (process.platform) {
    case "win32":
      return path.join(process.env.LOCALAPPDATA || path.join(os.homedir(), "AppData", "Local"), "Swipt", "server.json");
    case "darwin":
      return path.join(os.homedir(), "Library", "Application Support", "Swipt", "server.json");
    default:
      return path.join(process.env.XDG_CONFIG_HOME || path.join(os.homedir(), ".config"), "swipt", "server.json");
  }
}

function serverPort() {
  const chosen = vscode.workspace.getConfiguration("swipt").get("port");
  if (chosen) {
    return chosen;
  }
  try {
    return JSON.parse(fs.readFileSync(settingsFile(), "utf8")).port;
  } catch (error) {
    throw new Error(`No Swipt server was found on this computer (${error.message}). Start swipt-server, or set swipt.port.`);
  }
}

exports.activate = (context) => {
  context.subscriptions.push(
    vscode.debug.registerDebugAdapterDescriptorFactory("swipt", {
      createDebugAdapterDescriptor: () => new vscode.DebugAdapterServer(serverPort(), "127.0.0.1"),
    }),
    vscode.debug.registerDebugConfigurationProvider("swipt", {
      async resolveDebugConfiguration(folder, configuration) {
        if (!configuration.type) {
          // Run without a launch.json.
          Object.assign(configuration, { type: "swipt", request: "launch", name: "Run on iPhone" });
        }
        if (!configuration.bundleId && !configuration.pid && !configuration.session) {
          configuration.bundleId = await vscode.window.showInputBox({ prompt: "The bundle identifier of the app to debug", placeHolder: "com.example.app" });
          if (!configuration.bundleId) {
            return undefined;
          }
        }
        if (!configuration.cwd && folder) {
          configuration.cwd = folder.uri.fsPath;
        }
        return configuration;
      },
    }),
  );
};

exports.deactivate = () => {};
