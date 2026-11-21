package config_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.sr.ht/~mr_mattr/codetyper/internal/config"
)

// These tests set HOME and XDG_* via t.Setenv, so they cannot run in parallel.

func isolate(t *testing.T) string {
	t.Helper()

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")

	return home
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

//nolint:paralleltest // uses t.Setenv
func TestLoadDefaults(t *testing.T) {
	home := isolate(t)

	cfg, err := config.Load(t.Context(), "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if want := filepath.Join(home, "repos"); cfg.ReposDir != want {
		t.Errorf("repos_dir = %q, want %q", cfg.ReposDir, want)
	}

	if want := filepath.Join(home, ".local", "state", "codetyper", "codetyper.db"); cfg.DBPath != want {
		t.Errorf("db_path = %q, want %q", cfg.DBPath, want)
	}

	if want := filepath.Join(home, ".config", "codetyper", "workflows"); cfg.WorkflowsDir != want {
		t.Errorf("workflows_dir = %q, want %q", cfg.WorkflowsDir, want)
	}

	if cfg.Questions.Wait != 15*time.Minute || cfg.Questions.Timeout != 24*time.Hour {
		t.Errorf("questions = %+v", cfg.Questions)
	}

	if cfg.Caps.BudgetUSD < cfg.Defaults.BudgetUSD {
		t.Errorf("caps below defaults: %+v < %+v", cfg.Caps, cfg.Defaults)
	}
}

func loadWithToken(t *testing.T) *config.Config {
	t.Helper()

	cfg, err := config.Load(t.Context(), "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if err := cfg.EnsureAPIToken(t.Context()); err != nil {
		t.Fatalf("EnsureAPIToken: %v", err)
	}

	return cfg
}

//nolint:paralleltest // uses t.Setenv
func TestEnsureAPITokenGeneratesAndReuses(t *testing.T) {
	home := isolate(t)

	cfg, err := config.Load(t.Context(), "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.API.Token != "" {
		t.Fatalf("Load must not generate a token by itself: %q", cfg.API.Token)
	}

	first := loadWithToken(t)
	if len(first.API.Token) != 64 {
		t.Fatalf("generated token = %q", first.API.Token)
	}

	path := filepath.Join(home, ".local", "state", "codetyper", config.TokenFile)

	info, errStat := os.Stat(path)
	if errStat != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("token file = %v, %v", info, errStat)
	}

	if second := loadWithToken(t); second.API.Token != first.API.Token {
		t.Errorf("second token = %q, want %q", second.API.Token, first.API.Token)
	}
}

func TestEnsureAPITokenKeepsExplicit(t *testing.T) {
	isolate(t)
	t.Setenv("CODETYPER_API_TOKEN", "explicit")

	if cfg := loadWithToken(t); cfg.API.Token != "explicit" {
		t.Errorf("explicit token = %q", cfg.API.Token)
	}
}

//nolint:paralleltest // uses t.Setenv
func TestLoadServiceDefaults(t *testing.T) {
	isolate(t)

	cfg, err := config.Load(t.Context(), "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.API.Bind != "127.0.0.1:7777" || cfg.Relay.Bind != "127.0.0.1:7778" || cfg.Serve.MaxRuns != 2 || cfg.APIURL() != "http://127.0.0.1:7777" {
		t.Errorf("api/relay/serve = %+v %+v %+v", cfg.API, cfg.Relay, cfg.Serve)
	}
}

//nolint:paralleltest // uses t.Setenv
func TestLoadGitDefaults(t *testing.T) {
	home := isolate(t)

	cfg, err := config.Load(t.Context(), "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.Git.Remote != "git@git.sr.ht:~mr_mattr/{repo}" || cfg.Git.SSHKey != "" || cfg.Git.KnownHosts != filepath.Join(home, ".ssh", "known_hosts") {
		t.Errorf("git = %+v", cfg.Git)
	}
}

//nolint:paralleltest // uses t.Setenv
func TestLoadXDGFile(t *testing.T) {
	home := isolate(t)
	writeFile(t, filepath.Join(home, ".config", "codetyper", "config.yaml"), `
repos_dir: /srv/repos
api:
  bind: "[::1]:9000"
questions:
  wait: 2m
defaults:
  model: opus
`)

	cfg, err := config.Load(t.Context(), "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.ReposDir != "/srv/repos" || cfg.API.Bind != "[::1]:9000" {
		t.Errorf("file values not applied: %+v", cfg)
	}

	if cfg.Questions.Wait != 2*time.Minute {
		t.Errorf("questions.wait = %v", cfg.Questions.Wait)
	}

	if cfg.Defaults.Model != "opus" {
		t.Errorf("defaults.model = %q", cfg.Defaults.Model)
	}
}

func TestLoadEnvOverridesFile(t *testing.T) {
	home := isolate(t)
	writeFile(t, filepath.Join(home, ".config", "codetyper", "config.yaml"), "api:\n  token: from-file\n")
	t.Setenv("CODETYPER_API_TOKEN", "from-env")
	t.Setenv("CODETYPER_CLAUDE_TOKEN", "sk-ant-test")
	t.Setenv("CODETYPER_CAPS_DAILY_USD", "3.5")
	t.Setenv("CODETYPER_GIT_SSH_KEY", "/keys/factory")

	cfg, err := config.Load(t.Context(), "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.API.Token != "from-env" {
		t.Errorf("api.token = %q, want from-env", cfg.API.Token)
	}

	if cfg.Claude.Token != "sk-ant-test" {
		t.Errorf("claude.token = %q", cfg.Claude.Token)
	}

	if cfg.Caps.DailyUSD != 3.5 {
		t.Errorf("caps.daily_usd = %v", cfg.Caps.DailyUSD)
	}

	if cfg.Git.SSHKey != "/keys/factory" {
		t.Errorf("git.ssh_key = %q", cfg.Git.SSHKey)
	}
}

//nolint:paralleltest // uses t.Setenv
func TestLoadExplicitFile(t *testing.T) {
	isolate(t)

	path := filepath.Join(t.TempDir(), "factory.yaml")
	writeFile(t, path, "state_dir: /var/lib/ct\n")

	cfg, err := config.Load(t.Context(), path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.StateDir != "/var/lib/ct" || cfg.DBPath != "/var/lib/ct/codetyper.db" {
		t.Errorf("state_dir/db_path = %q/%q", cfg.StateDir, cfg.DBPath)
	}

	if _, err := config.Load(t.Context(), filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Error("Load with missing explicit file: want error")
	}
}

func TestLoadRespectsXDGEnv(t *testing.T) {
	isolate(t)

	configHome := t.TempDir()
	stateHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("XDG_STATE_HOME", stateHome)
	writeFile(t, filepath.Join(configHome, "codetyper", "config.yaml"), "repos_dir: /x\n")

	cfg, err := config.Load(t.Context(), "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.ReposDir != "/x" {
		t.Errorf("repos_dir = %q", cfg.ReposDir)
	}

	if want := filepath.Join(stateHome, "codetyper", "codetyper.db"); cfg.DBPath != want {
		t.Errorf("db_path = %q, want %q", cfg.DBPath, want)
	}
}

//nolint:paralleltest // uses t.Setenv
func TestLoadValidation(t *testing.T) {
	isolate(t)

	path := filepath.Join(t.TempDir(), "bad.yaml")
	writeFile(t, path, "caps:\n  budget_usd: 1\ndefaults:\n  budget_usd: 2\n")

	_, err := config.Load(t.Context(), path)
	if !errors.Is(err, config.ErrCapBelowDefault) {
		t.Errorf("Load = %v, want ErrCapBelowDefault", err)
	}

	writeFile(t, path, "questions:\n  wait: 0s\n")

	_, err = config.Load(t.Context(), path)
	if !errors.Is(err, config.ErrBadDuration) {
		t.Errorf("Load = %v, want ErrBadDuration", err)
	}
}
