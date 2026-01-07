package cli

import "github.com/spf13/cobra"

var rootCmd = &cobra.Command{
	Use:   "bt-system",
	Short: "BT resource indexing and publishing system",
}

func Execute() error {
	return rootCmd.Execute()
}

func init() {
	rootCmd.AddCommand(serverCmd)
	rootCmd.AddCommand(workerCmd)
	rootCmd.AddCommand(agentCmd)
}
