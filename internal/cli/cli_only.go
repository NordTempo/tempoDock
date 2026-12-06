//go:build dockcli

package cli

import "github.com/spf13/cobra"

const cliOnly = true

func serverCommands() []*cobra.Command { return nil }

func helperMain([]string) (int, bool) { return 0, false }
