package lldb

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// SDKVariable names the iOS SDK to use over the ones found.
const SDKVariable = "SWIPT_IOS_SDK"

// FindSDK finds an iOS SDK on this computer, or answers none: LLDB compiles Swift expressions
// against its modules. Without one it still reads Swift values and describes them, by what
// the app itself says of its types.
func FindSDK() string {
	if named := os.Getenv(SDKVariable); named != "" {
		return named
	}
	if runtime.GOOS == "darwin" {
		if path, err := exec.Command("xcrun", "--sdk", "iphoneos", "--show-sdk-path").Output(); err == nil {
			return strings.TrimSpace(string(path))
		}
		return ""
	}
	home, _ := os.UserHomeDir()
	config, _ := os.UserConfigDir()
	for _, folder := range []string{
		// Swift's own folders for the SDKs of other systems, where xtool puts Xcode's.
		filepath.Join(home, ".swiftpm", "swift-sdks"), filepath.Join(config, "swiftpm", "swift-sdks"), filepath.Join(home, ".config", "swiftpm", "swift-sdks"),
	} {
		found, _ := filepath.Glob(filepath.Join(folder, "darwin*.artifactbundle", "Developer", "Platforms", "iPhoneOS.platform", "Developer", "SDKs", "iPhoneOS*.sdk"))
		if len(found) > 0 {
			slices.SortFunc(found, func(a, b string) int { return compareVersions(b, a) })
			return found[0]
		}
	}
	return ""
}
