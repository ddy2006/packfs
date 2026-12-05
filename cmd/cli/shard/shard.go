// Package shard provides CLI commands for shard management.
package shard

import (
	"github.com/spf13/cobra"
)

// Command returns the shard parent command with all subcommands registered.
func Command() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "shard",
		Short: "Manage shards",
	}

	cmd.AddCommand(packCmd())
	cmd.AddCommand(preloadCmd())
	cmd.AddCommand(unpackCmd())
	cmd.AddCommand(ecCmd())
	cmd.AddCommand(padCmd())
	cmd.AddCommand(recoverCmd())
	cmd.AddCommand(verifyCmd())
	cmd.AddCommand(pathCmd())
	cmd.AddCommand(copyCmd())
	return cmd
}
