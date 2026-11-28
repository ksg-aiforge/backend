package app

import (
	"github.com/spf13/cobra"

	"git.limits.run/ksg/ai_forge/backend/cmd/ai-forge/app/agent"
	"git.limits.run/ksg/ai_forge/backend/cmd/ai-forge/app/api"
	"git.limits.run/ksg/ai_forge/backend/cmd/ai-forge/app/catalog"
	"git.limits.run/ksg/ai_forge/backend/cmd/ai-forge/app/initial"
)

func NewCommand(version string) *cobra.Command {
	command := &cobra.Command{
		Use:          "ai-forge",
		Short:        "AI Forge procurement ingestion",
		Version:      version,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
	}
	command.AddCommand(
		agent.NewCommand(version),
		initial.NewCommand(version),
		catalog.NewCommand(version),
		agent.NewFixtureExportCommand(),
		agent.NewTenderStateReconcileCommand(),
		agent.NewSubjectFirstRequeueCommand(),
		api.NewCommand(version),
	)

	return command
}
