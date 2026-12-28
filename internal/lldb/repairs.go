package lldb

import (
	_ "embed"
	"os"
	"path/filepath"
	"runtime"
)

//go:embed repairs.py
var repairsScript []byte

//go:embed formats.py
var formatsScript []byte

// Scripts answers what LLDB imports before it debugs, written into a folder: the script that
// repairs in this LLDB what keeps it from debugging an app as Xcode's does, where there is
// something it knows to repair, and the one that shows values LLDB's own formatters pass by.
func (t Toolchain) Scripts(folder string) ([]string, error) {
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return nil, err
	}
	var files []string
	write := func(name string, content []byte) error {
		file := filepath.Join(folder, name)
		files = append(files, file)
		return os.WriteFile(file, content, 0o644)
	}
	if runtime.GOOS == "windows" {
		if err := write("swipt_repairs.py", repairsScript); err != nil {
			return nil, err
		}
	}
	if err := write("swipt_formats.py", formatsScript); err != nil {
		return nil, err
	}
	return files, nil
}
