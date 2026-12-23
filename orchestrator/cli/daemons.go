package cli

import (
	"context"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"orchestrator/agent"
	"orchestrator/api"
	"orchestrator/controller"
	"orchestrator/store"
)

func newControllerCommand(options *globalOptions) *cobra.Command {
	controllerCommand := &cobra.Command{
		Use:         "controller",
		Args:        cobra.NoArgs,
		Annotations: map[string]string{annotationEnvFiles: controllerEnvFile},
		RunE: func(command *cobra.Command, _ []string) error {
			logger := options.logger()

			var settings envReader

			config := controller.DefaultConfig()
			token := settings.string("TOKEN")
			listenAddress := settings.optionalString("LISTEN")
			port := settings.int("PORT")
			databasePath := settings.string("DB")
			config.HeartbeatTimeout = settings.duration("HEARTBEAT_TIMEOUT")
			config.PollTimeout = settings.duration("POLL_TIMEOUT")
			config.BackoffMax = settings.duration("BACKOFF_MAX")
			config.BackoffReset = settings.duration("BACKOFF_RESET")

			if err := settings.err(); err != nil {
				return err
			}

			storage, err := store.Open(databasePath)
			if err != nil {
				return err
			}
			defer storage.Close()

			config.Logger = logger

			clusterController, err := controller.New(storage, config)
			if err != nil {
				return err
			}

			signalContext, stop := signal.NotifyContext(command.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			server := &http.Server{
				Addr:              net.JoinHostPort(listenAddress, strconv.Itoa(port)),
				Handler:           api.New(clusterController, token, logger),
				ReadHeaderTimeout: 10 * time.Second,
				ReadTimeout:       30 * time.Second,
				WriteTimeout:      config.PollTimeout + 15*time.Second,
				IdleTimeout:       120 * time.Second,
				BaseContext:       func(net.Listener) context.Context { return signalContext },
			}

			listener, err := net.Listen("tcp", server.Addr)
			if err != nil {
				return err
			}

			var waitGroup sync.WaitGroup

			waitGroup.Go(func() { clusterController.Run(signalContext) })

			serverErrors := make(chan error, 1)
			go func() { serverErrors <- server.Serve(listener) }()

			logger.Info("listening", "address", listener.Addr().String(), "database", databasePath, "version", Version)

			select {
			case <-signalContext.Done():
			case err := <-serverErrors:
				stop()
				waitGroup.Wait()

				return err
			}

			logger.Info("shutting down")

			shutdownContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			_ = server.Shutdown(shutdownContext)
			waitGroup.Wait()

			return nil
		},
	}

	return controllerCommand
}

func newAgentCommand(options *globalOptions) *cobra.Command {
	agentCommand := &cobra.Command{
		Use:         "agent",
		Args:        cobra.NoArgs,
		Annotations: map[string]string{annotationEnvFiles: agentEnvFile},
		RunE: func(command *cobra.Command, _ []string) error {
			var settings envReader

			config := agent.Config{
				ControllerURL:        settings.string("CONTROLLER"),
				Token:                settings.string("TOKEN"),
				NodeID:               settings.string("ID"),
				Address:              settings.optionalString("ADDRESS"),
				StartPort:            settings.int("START_PORT"),
				CgroupRoot:           settings.string("CGROUP_ROOT"),
				DisableCgroups:       settings.bool("NO_CGROUPS"),
				LogDir:               settings.string("LOG_DIR"),
				StopTimeout:          settings.duration("STOP_TIMEOUT"),
				HeartbeatInterval:    settings.duration("HEARTBEAT_INTERVAL"),
				StartupProbeInterval: settings.duration("STARTUP_PROBE_INTERVAL"),
				StartupTimeout:       settings.duration("STARTUP_TIMEOUT"),
			}

			if err := settings.err(); err != nil {
				return err
			}

			config.Logger = options.logger()

			nodeAgent, err := agent.New(config)
			if err != nil {
				return err
			}

			signalContext, stop := signal.NotifyContext(command.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			return nodeAgent.Run(signalContext)
		},
	}

	return agentCommand
}
