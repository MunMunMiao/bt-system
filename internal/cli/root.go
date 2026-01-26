package cli

import (
	"github.com/spf13/cobra"

	"bt-system/internal/config"
)

var rootCmd = &cobra.Command{
	Use:   "bt-system",
	Short: "BT resource indexing and publishing system",
	PersistentPreRun: func(cmd *cobra.Command, args []string) {
		cfg := config.Load(cmd.Name(), cmd.Flags())
		initLogging(cfg.LogLevel, cfg.LogFormat)
	},
}

func Execute() error {
	return rootCmd.Execute()
}

func init() {
	rootCmd.AddCommand(serverCmd)
	rootCmd.AddCommand(workerCmd)
	rootCmd.AddCommand(agentCmd)
}
