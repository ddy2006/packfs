// Package dataset provides CLI commands for dataset management.
package dataset

import (
	"github.com/spf13/cobra"
)

// Command returns the dataset parent command with all subcommands registered.
func Command() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "dataset",
		Short: "Manage datasets",
	}

	cmd.AddCommand(createCmd())
	cmd.AddCommand(importShardCmd())
	cmd.AddCommand(addReplicaCmd())
	cmd.AddCommand(removeReplicaCmd())
	cmd.AddCommand(markBuiltCmd())
	cmd.AddCommand(deleteCmd())
	cmd.AddCommand(registerCmd())
	cmd.AddCommand(syncCmd())
	cmd.AddCommand(touchAccessCmd())
	cmd.AddCommand(listShardsCmd())
	cmd.AddCommand(listFilesCmd())
	cmd.AddCommand(readFileCmd())
	cmd.AddCommand(listCmd())
	return cmd
}
