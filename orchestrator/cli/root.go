package cli

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

var Version = "dev"

type globalOptions struct {
	envFile    string
	controller string
	token      string
}

func (options *globalOptions) loadClientSettings() error {
	options.token = os.Getenv(envPrefix + "TOKEN")
	options.controller = os.Getenv(envPrefix + "CONTROLLER")

	if port := os.Getenv(envPrefix + "PORT"); options.controller == "" && port != "" {
		options.controller = "http://127.0.0.1:" + port
	}

	options.controller = strings.TrimRight(options.controller, "/")

	var missing []error

	if options.token == "" {
		missing = append(missing, errors.New(envPrefix+"TOKEN is not set"))
	}

	if options.controller == "" {
		missing = append(missing, errors.New(envPrefix+"CONTROLLER (or "+envPrefix+"PORT) is not set"))
	}

	if len(missing) > 0 {
		return fmt.Errorf("%w (create /etc/orchestrator/controller.env or agent.env, or pass --env-file)", errors.Join(missing...))
	}

	return nil
}

func (options *globalOptions) logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func Execute() int {
	if err := newRootCommand().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)

		return 1
	}

	return 0
}

func newRootCommand() *cobra.Command {
	options := &globalOptions{}

	rootCommand := &cobra.Command{
		Use:           "orchestrator",
		Version:       Version,
		SilenceUsage:  true,
		SilenceErrors: true,
		Annotations:   map[string]string{annotationEnvFiles: controllerEnvFile + "," + agentEnvFile},
		PersistentPreRunE: func(command *cobra.Command, _ []string) error {
			if err := loadEnvFile(command, options.envFile); err != nil {
				return err
			}

			if isDaemonCommand(command) {
				return nil
			}

			return options.loadClientSettings()
		},
	}
	rootCommand.CompletionOptions.HiddenDefaultCmd = true

	persistentFlags := rootCommand.PersistentFlags()
	persistentFlags.StringVar(&options.envFile, "env-file", "", "env file with ORCHESTRATOR_* settings (default: /etc/orchestrator/controller.env or /etc/orchestrator/agent.env)")
	rootCommand.SetUsageTemplate(rootCommand.UsageTemplate())

	rootCommand.AddCommand(
		newStartCommand(options),
		newAppsCommand(options),
		newInstancesCommand(options),
		newNodesCommand(options),
		newEventsCommand(options),
	)

	return rootCommand
}

func isDaemonCommand(command *cobra.Command) bool {
	for current := command; current != nil; current = current.Parent() {
		if current.Name() == "start" && current.Parent() != nil && !current.Parent().HasParent() {
			return true
		}
	}

	return false
}

func newStartCommand(options *globalOptions) *cobra.Command {
	startCommand := &cobra.Command{
		Use: "start",
	}

	startCommand.AddCommand(
		newControllerCommand(options),
		newAgentCommand(options),
	)

	return startCommand
}
