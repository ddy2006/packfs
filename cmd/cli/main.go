package main

import (
	"os"

	"github.com/ddy2006/packfs/cmd/cli/arcset"
	"github.com/ddy2006/packfs/cmd/cli/dataset"
	dbcmd "github.com/ddy2006/packfs/cmd/cli/db"
	"github.com/ddy2006/packfs/cmd/cli/fs"
	"github.com/ddy2006/packfs/cmd/cli/shard"
	"github.com/ddy2006/packfs/cmd/cli/stripe"
)

func main() {
	rootCmd.AddCommand(dataset.Command())
	rootCmd.AddCommand(arcset.Command())
	rootCmd.AddCommand(dbcmd.Command())
	rootCmd.AddCommand(shard.Command())
	rootCmd.AddCommand(stripe.Command())
	rootCmd.AddCommand(fs.Command())
	os.Exit(executeRoot())
}
