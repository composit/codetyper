// Package config loads the factory configuration. Precedence, lowest first:
// built-in defaults, $XDG_CONFIG_HOME/codetyper/config.yaml (or an explicit
// file), then CODETYPER_* environment variables (nested keys joined with "_",
// e.g. CODETYPER_API_TOKEN).
package config

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/viper"
)

const (
	// EnvPrefix is the prefix of every environment variable the factory reads.
	EnvPrefix = "CODETYPER"
	// AppName names the config and state subdirectories.
	AppName = "codetyper"

	defaultAPIBind         = "127.0.0.1:7777"
	defaultRelayBind       = "127.0.0.1:7778"
	defaultServePoll       = 5 * time.Second
	defaultServeMaxRuns    = 2
	defaultGitRemote       = "git@git.sr.ht:~mr_mattr/{repo}"
	defaultModel           = "sonnet"
	defaultEffort          = "medium"
	defaultBudgetUSD       = 5.0
	defaultMaxTurns        = 100
	defaultCapBudgetUSD    = 20.0
	defaultCapMaxTurns     = 400
	defaultCapDailyUSD     = 50.0
	defaultQuestionWait    = 15 * time.Minute
	defaultQuestionTimeout = 24 * time.Hour
)

// Validation errors.
var (
	ErrCapBelowDefault = errors.New("config: caps must be at least the defaults")
	ErrBadDuration     = errors.New("config: durations must be positive")
	ErrEmptyPath       = errors.New("config: path must not be empty")
)

// Config is the fully resolved factory configuration.
type Config struct {
	ReposDir     string    `mapstructure:"repos_dir"`
	StateDir     string    `mapstructure:"state_dir"`
	DBPath       string    `mapstructure:"db_path"`
	WorkflowsDir string    `mapstructure:"workflows_dir"`
	API          API       `mapstructure:"api"`
	Relay        Relay     `mapstructure:"relay"`
	Ntfy         Ntfy      `mapstructure:"ntfy"`
	Git          Git       `mapstructure:"git"`
	Claude       Claude    `mapstructure:"claude"`
	Defaults     Defaults  `mapstructure:"defaults"`
	Serve        Serve     `mapstructure:"serve"`
	Caps         Caps      `mapstructure:"caps"`
	Questions    Questions `mapstructure:"questions"`
}

// API configures the local HTTP API that `codetyper serve` exposes.
type API struct {
	Bind  string `mapstructure:"bind"`
	Token string `mapstructure:"token"`
	// PublicURL is how the operator reaches the API from elsewhere on the
	// tailnet (used in notification links); http://<bind> when empty.
	PublicURL string `mapstructure:"public_url"`
}

// Relay configures the MCP endpoint agents reach over the host network.
type Relay struct {
	Bind string `mapstructure:"bind"`
}

// Serve tunes the daemon's scheduler.
type Serve struct {
	// Poll is how often the scheduler looks for work.
	Poll time.Duration `mapstructure:"poll"`
	// MaxRuns is how many runs may execute at once.
	MaxRuns int `mapstructure:"max_runs"`
}

// Ntfy configures push notifications. An empty Topic disables them.
type Ntfy struct {
	URL   string `mapstructure:"url"`
	Topic string `mapstructure:"topic"`
	Token string `mapstructure:"token"`
}

// Git configures how the factory reaches repositories.
type Git struct {
	// Remote is the clone URL template; {repo} is replaced by the repo name.
	Remote string `mapstructure:"remote"`
	// SSHKey is the passphrase-less factory key: host git uses it to clone
	// and fetch, and only `sshkey` steps get it mounted for pushing. Empty
	// means host git uses whatever ssh would use anyway.
	SSHKey string `mapstructure:"ssh_key"`
	// KnownHosts is mounted alongside the key so pushes do not prompt.
	KnownHosts string `mapstructure:"known_hosts"`
}

// Claude holds what the Claude Code agent driver needs from the environment.
type Claude struct {
	// Token is the long-lived subscription token from `claude setup-token`,
	// normally supplied as CODETYPER_CLAUDE_TOKEN from the service env file.
	Token string `mapstructure:"token"`
}

// Defaults are the factory-level lever values; a workflow's defaults and a
// task's levers override them, capped by Caps.
type Defaults struct {
	Model     string  `mapstructure:"model"`
	Effort    string  `mapstructure:"effort"`
	BudgetUSD float64 `mapstructure:"budget_usd"`
	MaxTurns  int     `mapstructure:"max_turns"`
}

// Caps are the maxima no task or workflow may exceed.
type Caps struct {
	BudgetUSD float64 `mapstructure:"budget_usd"`
	DailyUSD  float64 `mapstructure:"daily_usd"`
	MaxTurns  int     `mapstructure:"max_turns"`
}

// Questions bounds how long a run waits for an answer.
type Questions struct {
	// Wait is how long an ask_user call blocks before the run is parked.
	Wait time.Duration `mapstructure:"wait"`
	// Timeout is how long a parked run waits before it is failed.
	Timeout time.Duration `mapstructure:"timeout"`
}

// Load reads the configuration. With an explicit file, a read failure is
// fatal; otherwise a missing XDG config file is fine and defaults plus
// environment variables apply.
func Load(ctx context.Context, explicitFile string) (*Config, error) {
	v := viper.New()

	if err := setDefaults(ctx, v); err != nil {
		return nil, err
	}

	v.SetEnvPrefix(EnvPrefix)
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()

	if err := readFile(ctx, v, explicitFile); err != nil {
		return nil, err
	}

	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		return nil, fmt.Errorf("decoding config: %w", err)
	}

	if cfg.DBPath == "" {
		cfg.DBPath = filepath.Join(cfg.StateDir, AppName+".db")
	}

	if err := cfg.Validate(ctx); err != nil {
		return nil, err
	}

	return &cfg, nil
}

// Validate checks the invariants the rest of the factory relies on.
func (c *Config) Validate(_ context.Context) error {
	for name, p := range map[string]string{"repos_dir": c.ReposDir, "state_dir": c.StateDir, "db_path": c.DBPath, "workflows_dir": c.WorkflowsDir} {
		if p == "" {
			return fmt.Errorf("%w: %s", ErrEmptyPath, name)
		}
	}

	if c.Caps.BudgetUSD < c.Defaults.BudgetUSD || c.Caps.MaxTurns < c.Defaults.MaxTurns {
		return ErrCapBelowDefault
	}

	if c.Questions.Wait <= 0 || c.Questions.Timeout <= 0 || c.Serve.Poll <= 0 {
		return ErrBadDuration
	}

	return nil
}

// APIURL is the API's public base URL.
func (c *Config) APIURL() string {
	if c.API.PublicURL != "" {
		return strings.TrimSuffix(c.API.PublicURL, "/")
	}

	return "http://" + c.API.Bind
}

// Home returns $XDG_CONFIG_HOME, falling back to $HOME/.config.
func Home(_ context.Context) (string, error) {
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return dir, nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolving home dir: %w", err)
	}

	return filepath.Join(home, ".config"), nil
}

// StateHome returns $XDG_STATE_HOME, falling back to $HOME/.local/state.
func StateHome(_ context.Context) (string, error) {
	if dir := os.Getenv("XDG_STATE_HOME"); dir != "" {
		return dir, nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolving home dir: %w", err)
	}

	return filepath.Join(home, ".local", "state"), nil
}

func setDefaults(ctx context.Context, v *viper.Viper) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolving home dir: %w", err)
	}

	configHome, err := Home(ctx)
	if err != nil {
		return err
	}

	stateHome, err := StateHome(ctx)
	if err != nil {
		return err
	}

	v.SetDefault("repos_dir", filepath.Join(home, "repos"))
	v.SetDefault("state_dir", filepath.Join(stateHome, AppName))
	v.SetDefault("db_path", "")
	v.SetDefault("workflows_dir", filepath.Join(configHome, AppName, "workflows"))
	v.SetDefault("api.bind", defaultAPIBind)
	v.SetDefault("api.token", "")
	v.SetDefault("api.public_url", "")
	v.SetDefault("relay.bind", defaultRelayBind)
	v.SetDefault("serve.poll", defaultServePoll)
	v.SetDefault("serve.max_runs", defaultServeMaxRuns)
	v.SetDefault("ntfy.url", "https://ntfy.sh")
	v.SetDefault("ntfy.topic", "")
	v.SetDefault("ntfy.token", "")
	v.SetDefault("git.remote", defaultGitRemote)
	v.SetDefault("git.ssh_key", "")
	v.SetDefault("git.known_hosts", filepath.Join(home, ".ssh", "known_hosts"))
	v.SetDefault("claude.token", "")
	v.SetDefault("defaults.model", defaultModel)
	v.SetDefault("defaults.effort", defaultEffort)
	v.SetDefault("defaults.budget_usd", defaultBudgetUSD)
	v.SetDefault("defaults.max_turns", defaultMaxTurns)
	v.SetDefault("caps.budget_usd", defaultCapBudgetUSD)
	v.SetDefault("caps.max_turns", defaultCapMaxTurns)
	v.SetDefault("caps.daily_usd", defaultCapDailyUSD)
	v.SetDefault("questions.wait", defaultQuestionWait)
	v.SetDefault("questions.timeout", defaultQuestionTimeout)

	return nil
}

func readFile(ctx context.Context, v *viper.Viper, explicitFile string) error {
	if explicitFile != "" {
		v.SetConfigFile(explicitFile)

		if err := v.ReadInConfig(); err != nil {
			return fmt.Errorf("reading config file %q: %w", explicitFile, err)
		}

		return nil
	}

	configHome, err := Home(ctx)
	if err != nil {
		return err
	}

	v.AddConfigPath(filepath.Join(configHome, AppName))
	v.SetConfigName("config")
	v.SetConfigType("yaml")

	err = v.ReadInConfig()
	if err == nil {
		return nil
	}

	if notFound, ok := errors.AsType[viper.ConfigFileNotFoundError](err); ok {
		slog.DebugContext(ctx, "no config file; using defaults and environment", "detail", notFound.Error())

		return nil
	}

	return fmt.Errorf("reading config file: %w", err)
}
