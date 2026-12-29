package lldb

import (
	"cmp"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

// Toolchain is an LLDB on this computer.
type Toolchain struct {
	// Adapter is its lldb-dap.
	Adapter string
	// Swift tells that it comes with a Swift toolchain, so that it reads Swift: LLVM's own
	// LLDB does not.
	Swift bool
}

// EnvironmentVariable names the lldb-dap to use, or the folder it is in, over the ones found.
const EnvironmentVariable = "SWIPT_LLDB"

func adapterName() string {
	if runtime.GOOS == "windows" {
		return "lldb-dap.exe"
	}
	return "lldb-dap"
}

// repaired are the versions of Swift whose LLDB for Windows repairs.py knows. Another one shows
// an app's own classes as what they are declared as, so a newer one beside is not taken for it:
// TestRepairs tells whether a version can be added.
var repaired = []string{"6.4.2", "6.4.4"}

// repairOrder puts the versions first that are known, where that matters.
func repairOrder(path string) int {
	if runtime.GOOS != "windows" {
		return 0
	}
	for _, version := range repaired {
		for part := range strings.SplitSeq(filepath.ToSlash(withoutVariant(path)), "/") {
			if part == version {
				return 0
			}
		}
	}
	return 1
}

// Find finds an LLDB: the one the environment names, then the newest Swift toolchain, on
// Windows of those whose LLDB is known, then what is on PATH.
func Find() (Toolchain, error) {
	name := adapterName()
	if named := os.Getenv(EnvironmentVariable); named != "" {
		if info, err := os.Stat(named); err == nil && info.IsDir() {
			named = filepath.Join(named, name)
		}
		if _, err := os.Stat(named); err != nil {
			return Toolchain{}, E.Cause(err, "find the LLDB ", EnvironmentVariable, " names")
		}
		return Toolchain{Adapter: named, Swift: isSwift(named)}, nil
	}
	var found []string
	for _, pattern := range toolchainPatterns() {
		matches, _ := filepath.Glob(filepath.Join(pattern, name))
		slices.SortFunc(matches, func(a, b string) int {
			// Of one version, the build that does not check its own work: a check that fails
			// ends LLDB in the middle of a session.
			return cmp.Or(cmp.Compare(repairOrder(a), repairOrder(b)), compareVersions(withoutVariant(b), withoutVariant(a)), strings.Compare(variantOrder(a), variantOrder(b)))
		})
		found = append(found, matches...)
	}
	if path, err := exec.LookPath(name); err == nil {
		found = append(found, path)
	}
	if runtime.GOOS == "darwin" {
		if path, err := exec.Command("xcrun", "-f", name).Output(); err == nil {
			found = append(found, strings.TrimSpace(string(path)))
		}
	}
	var first string
	for _, path := range found {
		if isSwift(path) {
			return Toolchain{Adapter: path, Swift: true}, nil
		}
		if first == "" {
			first = path
		}
	}
	if first != "" {
		return Toolchain{Adapter: first}, nil
	}
	return Toolchain{}, E.New("no LLDB was found on this computer: install a Swift toolchain (swift.org/install), or name the folder of an ", name, " in ", EnvironmentVariable)
}

// checkedVariant is what Swift's installer for Windows calls the build with its checks on.
const checkedVariant = "+Asserts"

// Checked tells that this LLDB is the build of Swift's that checks its own work and ends when
// a check fails, which it does for some Swift expressions the other build compiles.
func (t Toolchain) Checked() bool {
	return strings.Contains(t.Adapter, checkedVariant)
}

// Known tells whether this LLDB reads an app's Swift as Xcode's does: one of Swift for Windows
// only when repairs.py knows its version.
func (t Toolchain) Known() bool { return !t.Swift || repairOrder(t.Adapter) == 0 }

// KnownVersions names the versions of Swift that repairs.py knows.
func KnownVersions() string { return strings.Join(repaired, " or ") }

func withoutVariant(path string) string {
	return strings.ReplaceAll(strings.ReplaceAll(path, checkedVariant, ""), "+NoAsserts", "")
}

func variantOrder(path string) string {
	if strings.Contains(path, checkedVariant) {
		return "1"
	}
	return "0"
}

// isSwift tells whether an lldb-dap is a Swift toolchain's, which has the compiler beside it.
func isSwift(adapter string) bool {
	compiler := "swiftc"
	if runtime.GOOS == "windows" {
		compiler += ".exe"
	}
	_, err := os.Stat(filepath.Join(filepath.Dir(adapter), compiler))
	return err == nil
}

// toolchainPatterns are the folders Swift's installers put toolchains in.
func toolchainPatterns() []string {
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "windows":
		return []string{
			filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "Swift", "Toolchains", "*", "usr", "bin"),
			filepath.Join(os.Getenv("ProgramFiles"), "Swift", "Toolchains", "*", "usr", "bin"),
			filepath.Join(os.Getenv("SystemDrive")+`\`, "Library", "Developer", "Toolchains", "*", "usr", "bin"),
			filepath.Join(os.Getenv("ProgramFiles"), "LLVM", "bin"),
		}
	case "darwin":
		return []string{"/Applications/Xcode*.app/Contents/Developer/Toolchains/XcodeDefault.xctoolchain/usr/bin", "/Library/Developer/Toolchains/*/usr/bin"}
	}
	return []string{filepath.Join(home, ".local", "share", "swiftly", "toolchains", "*", "usr", "bin"), "/usr/share/swift/usr/bin", "/opt/swift*/usr/bin"}
}

// compareVersions orders paths by the numbers in them, so 6.10 comes after 6.9.
func compareVersions(a, b string) int {
	split := func(text string) []string {
		var out []string
		for start := 0; start < len(text); {
			end := start + 1
			digit := isDigit(text[start])
			for end < len(text) && isDigit(text[end]) == digit {
				end++
			}
			out = append(out, text[start:end])
			start = end
		}
		return out
	}
	return slices.CompareFunc(split(a), split(b), func(a, b string) int {
		left, leftErr := strconv.Atoi(a)
		right, rightErr := strconv.Atoi(b)
		if leftErr == nil && rightErr == nil {
			return left - right
		}
		return strings.Compare(a, b)
	})
}

func isDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

// environment is what the adapter runs with. On Windows its libraries are found through
// PATH: the toolchain's own, the Swift runtime's and Python's, which Swift's installer puts
// beside the toolchains.
func (t Toolchain) environment(environment []string) []string {
	if runtime.GOOS != "windows" {
		return environment
	}
	folders := []string{filepath.Dir(t.Adapter)}
	// …\Swift\Toolchains\<version>\usr\bin\lldb-dap.exe
	root := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(t.Adapter)))))
	version, _, _ := strings.Cut(filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(t.Adapter)))), "+")
	for _, pattern := range []string{filepath.Join(root, "Runtimes", version, "usr", "bin"), filepath.Join(root, "Python-*"), filepath.Join(root, "Python-*", "usr", "bin")} {
		matches, _ := filepath.Glob(pattern)
		folders = append(folders, matches...)
	}
	out := slices.Clone(environment)
	for index, variable := range out {
		if name, value, _ := strings.Cut(variable, "="); strings.EqualFold(name, "PATH") {
			out[index] = name + "=" + strings.Join(append(folders, value), string(os.PathListSeparator))
			return out
		}
	}
	return append(out, "PATH="+strings.Join(folders, string(os.PathListSeparator)))
}
