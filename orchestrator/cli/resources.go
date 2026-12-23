package cli

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"orchestrator/model"
)

func newAppsCommand(options *globalOptions) *cobra.Command {
	appsCommand := &cobra.Command{
		Use: "apps",
	}

	appsCommand.AddCommand(
		&cobra.Command{
			Use:  "list",
			Args: cobra.NoArgs,
			RunE: func(command *cobra.Command, _ []string) error {
				var applications []model.ApplicationStatus
				if err := newClient(options).get(command.Context(), "/applications", &applications); err != nil {
					return err
				}

				table := newTable(command.OutOrStdout(), "NAME", "VERSION", "DESIRED", "READY", "UP-TO-DATE", "AGE")

				for _, application := range applications {
					row(table, application.Name, application.Version, application.Status.Desired,
						application.Status.Ready, application.Status.UpToDate, age(application.CreatedAt))
				}

				return table.Flush()
			},
		},
		&cobra.Command{
			Use:  "show <name>",
			Args: cobra.ExactArgs(1),
			RunE: func(command *cobra.Command, arguments []string) error {
				var application model.ApplicationStatus
				if err := newClient(options).get(command.Context(), "/applications/"+escape(arguments[0]), &application); err != nil {
					return err
				}

				printApplication(command, application)

				return nil
			},
		},
		&cobra.Command{
			Use:  "apply <name> <file>",
			Args: cobra.ExactArgs(2),
			RunE: func(command *cobra.Command, arguments []string) error {
				data, err := os.ReadFile(arguments[1])
				if err != nil {
					return err
				}

				var response model.ApplyResponse

				err = newClient(options).do(command.Context(), http.MethodPost, "/applications/"+escape(arguments[0]),
					bytes.NewReader(data), "application/yaml", &response)
				if err != nil {
					return err
				}

				fmt.Fprintf(command.OutOrStdout(), "application %s %s (version %s, %d replica(s))\n",
					response.Application.Name, response.Result, response.Application.Version, response.Application.Replicas)

				return nil
			},
		},
		&cobra.Command{
			Use:  "delete <name>",
			Args: cobra.ExactArgs(1),
			RunE: func(command *cobra.Command, arguments []string) error {
				err := newClient(options).do(command.Context(), http.MethodDelete, "/applications/"+escape(arguments[0]), nil, "", nil)
				if err != nil {
					return err
				}

				fmt.Fprintf(command.OutOrStdout(), "application %s deleted\n", arguments[0])

				return nil
			},
		},
	)

	return appsCommand
}

func printApplication(command *cobra.Command, application model.ApplicationStatus) {
	writer := command.OutOrStdout()
	table := newTable(writer, "FIELD", "VALUE")

	row(table, "Name", application.Name)
	row(table, "ID", application.ID)
	row(table, "Version", application.Version)
	row(table, "Command", strings.TrimSpace(application.Command+" "+strings.Join(application.Args, " ")))
	row(table, "Working dir", orDash(application.WorkingDir))

	names := make([]string, 0, len(application.Env))
	for name := range application.Env {
		names = append(names, name)
	}

	slices.Sort(names)

	pairs := make([]string, len(names))
	for index, name := range names {
		pairs[index] = name + "=" + application.Env[name]
	}

	row(table, "Env", orDash(strings.Join(pairs, " ")))
	row(table, "Resources", fmt.Sprintf("cpu=%s memory=%dMB", orDash(string(application.Resources.CPU)), application.Resources.MemoryMB))

	if healthCheck := application.HealthCheck; healthCheck.Path != "" {
		port := "auto"
		if healthCheck.Port > 0 {
			port = fmt.Sprint(healthCheck.Port)
		}

		row(table, "Health check", fmt.Sprintf("GET %s port=%s every %ds, threshold %d",
			healthCheck.Path, port, healthCheck.IntervalSeconds, healthCheck.Threshold))
	} else {
		row(table, "Health check", "-")
	}

	summary := application.Status

	row(table, "Replicas", fmt.Sprintf("%d desired, %d ready, %d up-to-date, %d stopping, %d failed",
		summary.Desired, summary.Ready, summary.UpToDate, summary.Stopping, summary.Failed))
	row(table, "Converged", summary.Converged)
	row(table, "Created", application.CreatedAt.Local().Format("2006-01-02 15:04:05"))
	row(table, "Updated", application.UpdatedAt.Local().Format("2006-01-02 15:04:05"))

	_ = table.Flush()

	if len(application.Instances) > 0 {
		fmt.Fprintln(writer)
		printInstances(writer, application.Instances)
	}
}

func newInstancesCommand(options *globalOptions) *cobra.Command {
	instancesCommand := &cobra.Command{
		Use: "instances",
	}

	instancesCommand.AddCommand(
		&cobra.Command{
			Use:  "list",
			Args: cobra.NoArgs,
			RunE: func(command *cobra.Command, _ []string) error {
				var instances []model.Instance
				if err := newClient(options).get(command.Context(), "/instances", &instances); err != nil {
					return err
				}

				printInstances(command.OutOrStdout(), instances)

				return nil
			},
		},
		&cobra.Command{
			Use:  "show <id>",
			Args: cobra.ExactArgs(1),
			RunE: func(command *cobra.Command, arguments []string) error {
				var instance model.Instance
				if err := newClient(options).get(command.Context(), "/instances/"+escape(arguments[0]), &instance); err != nil {
					return err
				}

				table := newTable(command.OutOrStdout(), "FIELD", "VALUE")

				row(table, "ID", instance.ID)
				row(table, "Application", instance.ApplicationName)
				row(table, "Version", instance.Version)
				row(table, "Node", instance.NodeID)
				row(table, "Status", instance.Status)
				row(table, "PID", dash(instance.PID))
				row(table, "Port", dash(instance.Port))
				row(table, "Restarts", instance.RestartCount)
				row(table, "Message", orDash(instance.Message))
				row(table, "Replaced by", orDash(instance.ReplacedBy))
				row(table, "Created", instance.CreatedAt.Local().Format("2006-01-02 15:04:05.000"))

				if !instance.StartedAt.IsZero() {
					row(table, "Started", instance.StartedAt.Local().Format("2006-01-02 15:04:05.000"))
				}

				row(table, "Updated", instance.UpdatedAt.Local().Format("2006-01-02 15:04:05.000"))

				return table.Flush()
			},
		},
	)

	return instancesCommand
}

func printInstances(writer io.Writer, instances []model.Instance) {
	table := newTable(writer, "ID", "APP", "NODE", "VERSION", "STATUS", "PID", "PORT", "RESTARTS", "AGE")

	for _, instance := range instances {
		row(table, instance.ID, instance.ApplicationName, instance.NodeID, instance.Version, instance.Status,
			dash(instance.PID), dash(instance.Port), instance.RestartCount, age(instance.CreatedAt))
	}

	_ = table.Flush()
}

func newNodesCommand(options *globalOptions) *cobra.Command {
	nodesCommand := &cobra.Command{
		Use: "nodes",
	}

	nodesCommand.AddCommand(&cobra.Command{
		Use:  "list",
		Args: cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			var nodes []model.Node
			if err := newClient(options).get(command.Context(), "/nodes", &nodes); err != nil {
				return err
			}

			table := newTable(command.OutOrStdout(), "ID", "ADDRESS", "STATUS", "CPU (FREE/TOTAL)", "MEMORY MB (FREE/TOTAL)", "LAST HEARTBEAT")

			for _, node := range nodes {
				row(table, node.ID, node.Address, node.Status,
					fmt.Sprintf("%.2f/%.0f", node.AvailableCapacity.CPUCores, node.Capacity.CPUCores),
					fmt.Sprintf("%d/%d", node.AvailableCapacity.MemoryMB, node.Capacity.MemoryMB),
					age(node.LastHeartbeat)+" ago")
			}

			return table.Flush()
		},
	})

	return nodesCommand
}

func newEventsCommand(options *globalOptions) *cobra.Command {
	var limit int

	eventsCommand := &cobra.Command{
		Use:  "events",
		Args: cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			var events []model.Event
			if err := newClient(options).get(command.Context(), "/events?limit="+strconv.Itoa(limit), &events); err != nil {
				return err
			}

			table := newTable(command.OutOrStdout(), "TIME", "TYPE", "REFERENCE", "MESSAGE")

			for _, event := range events {
				row(table, event.Timestamp.Local().Format("15:04:05.000"), event.Type, event.Reference, event.Message)
			}

			return table.Flush()
		},
	}

	eventsCommand.Flags().IntVar(&limit, "limit", 30, "number of events to show")

	return eventsCommand
}
