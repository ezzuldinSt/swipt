package main

import (
	"fmt"
	"net"
	"os"
	"strconv"

	"github.com/swipt-automation/swipt/internal/computer"
	"github.com/swipt-automation/swipt/internal/editors"

	"github.com/spf13/cobra"
)

const dapHelp = `Speak the Debug Adapter Protocol on the standard streams, for an editor that
starts its debug adapter as a program. The editor debugs apps of the device
through the server that runs on this computer.

Zed, in .zed/settings.json and .zed/debug.json of a project:

  { "dap": { "CodeLLDB": { "binary": "PATH/swipt-server", "args": ["dap"] } } }

  [ { "label": "Run on iPhone", "adapter": "CodeLLDB", "request": "launch",
      "bundleId": "com.example.app", "cwd": "$ZED_WORKTREE_ROOT" } ]

An editor that connects to a port instead, connects to the server's own.`

// editorCommands are what editors need to debug through the server.
func editorCommands() []*cobra.Command {
	var port int
	dap := &cobra.Command{
		Use:          "dap [--port PORT]",
		Short:        "Debug from an editor that starts its debug adapter as a program",
		Long:         dapHelp,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(command *cobra.Command, _ []string) error {
			if port == 0 {
				var err error
				if port, err = computer.ServerPort(); err != nil {
					return err
				}
			}
			return editors.Bridge(net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), os.Stdin, os.Stdout)
		},
	}
	dap.Flags().IntVar(&port, "port", 0, "the server's port (default: the one it keeps)")
	var file string
	vscode := &cobra.Command{
		Use:          "vscode [-o FILE]",
		Short:        "Write the extension for Visual Studio Code that debugs through the server",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(command *cobra.Command, _ []string) error {
			data, err := editors.VSCodeExtension()
			if err != nil {
				return err
			}
			if err = os.WriteFile(file, data, 0o644); err != nil {
				return err
			}
			fmt.Fprintln(command.OutOrStdout(), "Install it with: code --install-extension", file)
			return nil
		},
	}
	vscode.Flags().StringVarP(&file, "output", "o", "swipt-debug.vsix", "the file to write")
	return []*cobra.Command{dap, vscode}
}
