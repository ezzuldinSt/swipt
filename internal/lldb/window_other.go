//go:build !windows

package lldb

import "os/exec"

func hideWindow(*exec.Cmd) {}

func endWithUs(*exec.Cmd) {}
