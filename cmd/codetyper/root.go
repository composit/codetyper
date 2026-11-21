package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"git.sr.ht/~mr_mattr/codetyper/internal/config"
	"git.sr.ht/~mr_mattr/codetyper/internal/logging"
	"git.sr.ht/~mr_mattr/codetyper/internal/store"
)

// configFileEnv names an explicit config file, as an alternative to --config.
const configFileEnv = "CODETYPER_CONFIG_FILE"

// app holds the state shared by all subcommands: flags parsed on the root
// command and the configuration loaded in its PersistentPreRunE.
type app struct {
	cfg        *config.Config
	configFile string
	logLevel   string
	logJSON    bool
}

func newRootCmd() *cobra.Command {
	a := &app{}

	root := &cobra.Command{
		Use:   "codetyper",
		Short: "A personal software factory",
		Long: `codetyper hands structured tasks to Typers: each runs a config-defined
workflow of agent and command steps in its own container against a repo,
asks for help when it needs it, and records cost and outcome metrics.`,
		SilenceUsage:      true,
		SilenceErrors:     true,
		PersistentPreRunE: a.setup,
	}

	root.PersistentFlags().StringVar(&a.configFile, "config", "",
		"config file (default $XDG_CONFIG_HOME/codetyper/config.yaml; falls back to $"+configFileEnv+")")
	root.PersistentFlags().StringVar(&a.logLevel, "log-level", "info", "log level: debug, info, warn or error")
	root.PersistentFlags().BoolVar(&a.logJSON, "log-json", false, "write logs as JSON lines instead of text")

	root.AddCommand(a.newServeCmd(), a.newRunCmd(), a.newRunsCmd(), a.newLogsCmd(), a.newInboxCmd(), a.newAnswerCmd(), a.newResumeCmd(), a.newStepCmd(), newVersionCmd())

	return root
}

// setup configures logging and loads the config before any subcommand runs.
func (a *app) setup(cmd *cobra.Command, _ []string) error {
	ctx := cmd.Context()

	level, err := logging.ParseLevel(ctx, a.logLevel)
	if err != nil {
		return fmt.Errorf("parsing --log-level: %w", err)
	}

	opts := &slog.HandlerOptions{Level: level}

	var inner slog.Handler
	if a.logJSON {
		inner = slog.NewJSONHandler(cmd.ErrOrStderr(), opts)
	} else {
		inner = slog.NewTextHandler(cmd.ErrOrStderr(), opts)
	}

	slog.SetDefault(slog.New(logging.NewContextHandler(inner)))

	file := a.configFile
	if file == "" {
		file = os.Getenv(configFileEnv)
	}

	a.cfg, err = config.Load(ctx, file)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}

	// The daemon and the CLI share a generated token when none is configured.
	if err := a.cfg.EnsureAPIToken(ctx); err != nil {
		return fmt.Errorf("api token: %w", err)
	}

	return nil
}

// openStore opens the configured database; the caller closes it.
func (a *app) openStore(ctx context.Context) (*store.Store, error) {
	s, err := store.Open(ctx, a.cfg.DBPath)
	if err != nil {
		return nil, fmt.Errorf("opening store at %s: %w", a.cfg.DBPath, err)
	}

	return s, nil
}

func closeStore(ctx context.Context, s *store.Store) {
	if err := s.Close(); err != nil {
		slog.WarnContext(ctx, "closing store", "error", err)
	}
}
