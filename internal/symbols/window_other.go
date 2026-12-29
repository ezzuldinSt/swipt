//go:build !windows

package symbols

import "os/exec"

func hideWindow(*exec.Cmd) {}
