// Package arcset provides CLI commands for arcset management.
package arcset

import (
	"github.com/spf13/cobra"
)

// Command returns the arcset parent command with all subcommands registered.
func Command() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "arcset",
		Short: "Manage arcsets",
	}

	cmd.AddCommand(createCmd())
	cmd.AddCommand(appendCmd())
	cmd.AddCommand(importShardCmd())
	cmd.AddCommand(importDataCmd())
	cmd.AddCommand(importECCmd())
	cmd.AddCommand(addReplicaCmd())
	cmd.AddCommand(removeReplicaCmd())
	cmd.AddCommand(validateCmd())
	cmd.AddCommand(recoverCmd())
	cmd.AddCommand(completeCmd())
	cmd.AddCommand(expandCmd())
	cmd.AddCommand(exportCmd())
	cmd.AddCommand(listCmd())
	cmd.AddCommand(showCmd())
	return cmd
}
