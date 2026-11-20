package typer_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"git.sr.ht/~mr_mattr/codetyper/internal/typer"
)

func fakeHome(t *testing.T) *typer.Mounter {
	t.Helper()

	home := t.TempDir()
	files := []string{
		".config/git/config.containerized",
		".claude/settings.codetyper.json",
		".config/agents/docs/common/GO.md",
		".claude/CLAUDE.md",
		"repos/CLAUDE.md",
		".ssh/factory",
		".ssh/known_hosts",
	}

	for _, f := range files {
		p := filepath.Join(home, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	return &typer.Mounter{
		Home:       home,
		ReposDir:   filepath.Join(home, "repos"),
		SSHKey:     filepath.Join(home, ".ssh", "factory"),
		KnownHosts: filepath.Join(home, ".ssh", "known_hosts"),
	}
}

func targets(mounts []typer.Mount) []string {
	out := make([]string, 0, len(mounts))
	for _, m := range mounts {
		s := m.Source + "->" + m.Target
		if m.ReadOnly {
			s += ":ro"
		}

		out = append(out, s)
	}

	return out
}

func TestResolveRepoAndDocs(t *testing.T) {
	t.Parallel()

	m := fakeHome(t)

	res, err := m.Resolve(t.Context(), []typer.MountSet{typer.MountRepo, typer.MountDocs}, "example")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	joined := strings.Join(targets(res.Mounts), "\n")

	for _, want := range []string{
		m.ReposDir + "/example->" + m.ReposDir + "/example\n",
		typer.ClaudeHomeVolume + "->" + m.Home + "/.claude\n",
		m.Home + "/.config/git/config.containerized->" + m.Home + "/.config/git/config:ro",
		m.Home + "/.claude/settings.codetyper.json->" + m.Home + "/.claude/settings.json:ro",
		m.Home + "/.config/agents/docs->" + m.Home + "/.config/agents/docs:ro",
		m.Home + "/.claude/CLAUDE.md->" + m.Home + "/CLAUDE.md:ro",
		m.ReposDir + "/CLAUDE.md->" + m.ReposDir + "/CLAUDE.md:ro",
	} {
		if !strings.Contains(joined+"\n", want) {
			t.Errorf("missing mount %q in:\n%s", want, joined)
		}
	}

	if strings.Contains(joined, ".ssh") {
		t.Errorf("repo+docs must not mount anything under .ssh:\n%s", joined)
	}

	if strings.Contains(joined, "golangci") {
		t.Errorf("absent optional file should be skipped:\n%s", joined)
	}

	if len(res.Env) != 0 {
		t.Errorf("env = %v, want none", res.Env)
	}
}

func TestResolveSSHKey(t *testing.T) {
	t.Parallel()

	m := fakeHome(t)

	res, err := m.Resolve(t.Context(), []typer.MountSet{typer.MountSSHKey}, "example")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	joined := strings.Join(targets(res.Mounts), "\n")
	if !strings.Contains(joined, m.SSHKey+"->"+m.Home+"/.ssh/factory:ro") || !strings.Contains(joined, "known_hosts:ro") {
		t.Errorf("ssh mounts = %s", joined)
	}

	if len(res.Env) != 1 || !strings.HasPrefix(res.Env[0], "GIT_SSH_COMMAND=ssh -i "+m.Home+"/.ssh/factory ") {
		t.Errorf("env = %v", res.Env)
	}

	m.SSHKey = ""
	if _, err := m.Resolve(t.Context(), []typer.MountSet{typer.MountSSHKey}, "example"); !errors.Is(err, typer.ErrNoSSHKey) {
		t.Errorf("Resolve without key = %v, want ErrNoSSHKey", err)
	}

	m.SSHKey = filepath.Join(m.Home, ".ssh", "missing")
	if _, err := m.Resolve(t.Context(), []typer.MountSet{typer.MountSSHKey}, "example"); !errors.Is(err, typer.ErrNoSSHKey) {
		t.Errorf("Resolve with missing key = %v, want ErrNoSSHKey", err)
	}
}

func TestParseMountSet(t *testing.T) {
	t.Parallel()

	for _, ok := range []string{"repo", "docs", "sshkey"} {
		if _, err := typer.ParseMountSet(t.Context(), ok); err != nil {
			t.Errorf("ParseMountSet(%q) = %v", ok, err)
		}
	}

	if _, err := typer.ParseMountSet(t.Context(), "home"); !errors.Is(err, typer.ErrUnknownMountSet) {
		t.Errorf("ParseMountSet(home) = %v, want ErrUnknownMountSet", err)
	}
}
