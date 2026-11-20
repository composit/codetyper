package typer_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"git.sr.ht/~mr_mattr/codetyper/internal/typer"
)

// gitT runs git for test setup and fails the test on error.
func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()

	env := append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")

	cmd := exec.CommandContext(t.Context(), "git", args...) //nolint:gosec // test helper running git
	cmd.Dir = dir
	cmd.Env = env

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}

	return strings.TrimSpace(string(out))
}

// remote is a bare "server" repository and a Repos that clones from it.
type remote struct {
	repos *typer.Repos
	path  string
}

// newRemote creates a bare "server" repo named name with one commit on main.
func newRemote(t *testing.T, name string) remote {
	t.Helper()

	root := t.TempDir()
	remotes := filepath.Join(root, "remotes")
	bare := filepath.Join(remotes, name+".git")

	seed := filepath.Join(root, "seed")
	gitT(t, root, "init", "-q", "-b", "main", seed)

	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	gitT(t, seed, "add", "README.md")
	gitT(t, seed, "commit", "-q", "-m", "initial")
	gitT(t, root, "clone", "-q", "--bare", seed, bare)

	repos := &typer.Repos{
		Dir:            filepath.Join(root, "repos"),
		RemoteTemplate: "file://" + remotes + "/{repo}.git",
	}

	return remote{repos: repos, path: bare}
}

func TestEnsureClonesThenFetches(t *testing.T) {
	t.Parallel()

	rm := newRemote(t, "proj")
	repos := rm.repos

	if err := repos.Ensure(t.Context(), "proj"); err != nil {
		t.Fatalf("Ensure (clone): %v", err)
	}

	gitDir := repos.GitDir("proj")
	if _, err := os.Stat(filepath.Join(gitDir, "HEAD")); err != nil {
		t.Fatalf("bare repo missing: %v", err)
	}

	if got := gitT(t, gitDir, "rev-parse", "--verify", "refs/remotes/origin/main"); got == "" {
		t.Error("origin/main missing after clone")
	}

	// A new commit on the server shows up after the second Ensure.
	work := t.TempDir()
	gitT(t, work, "clone", "-q", rm.path, "w")
	w := filepath.Join(work, "w")

	if err := os.WriteFile(filepath.Join(w, "two.txt"), []byte("2\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	gitT(t, w, "add", "two.txt")
	gitT(t, w, "commit", "-q", "-m", "two")
	gitT(t, w, "push", "-q", "origin", "main")

	if errFetch := repos.Ensure(t.Context(), "proj"); errFetch != nil {
		t.Fatalf("Ensure (fetch): %v", errFetch)
	}

	if msg := gitT(t, gitDir, "log", "-1", "--format=%s", "refs/remotes/origin/main"); msg != "two" {
		t.Errorf("origin/main after fetch = %q, want two", msg)
	}
}

func TestEnsureNeedsTemplate(t *testing.T) {
	t.Parallel()

	repos := &typer.Repos{Dir: t.TempDir()}
	if err := repos.Ensure(t.Context(), "x"); !errors.Is(err, typer.ErrNoRemoteTemplate) {
		t.Errorf("Ensure without template = %v", err)
	}
}

func ensured(t *testing.T) *typer.Repos {
	t.Helper()

	repos := newRemote(t, "proj").repos
	if err := repos.Ensure(t.Context(), "proj"); err != nil {
		t.Fatalf("Ensure: %v", err)
	}

	return repos
}

func TestAddWorktreeCreatesAndReuses(t *testing.T) {
	t.Parallel()

	repos := ensured(t)

	path, err := repos.AddWorktree(t.Context(), "proj", "main", "factory/thing-0193a1b2")
	if err != nil {
		t.Fatalf("AddWorktree: %v", err)
	}

	if want := repos.WorktreeDir("proj", "factory/thing-0193a1b2"); path != want {
		t.Errorf("path = %q, want %q", path, want)
	}

	if _, errStat := os.Stat(filepath.Join(path, "README.md")); errStat != nil {
		t.Errorf("worktree not checked out: %v", errStat)
	}

	if branch := gitT(t, path, "rev-parse", "--abbrev-ref", "HEAD"); branch != "factory/thing-0193a1b2" {
		t.Errorf("branch = %q", branch)
	}

	again, errAgain := repos.AddWorktree(t.Context(), "proj", "main", "factory/thing-0193a1b2")
	if errAgain != nil || again != path {
		t.Errorf("second AddWorktree = %q, %v", again, errAgain)
	}
}

func TestRemoveWorktreeKeepsOrDeletesBranch(t *testing.T) {
	t.Parallel()

	repos := ensured(t)
	branch := "factory/thing-0193a1b2"

	path, err := repos.AddWorktree(t.Context(), "proj", "main", branch)
	if err != nil {
		t.Fatalf("AddWorktree: %v", err)
	}

	if errRm := repos.RemoveWorktree(t.Context(), "proj", branch, false); errRm != nil {
		t.Fatalf("RemoveWorktree: %v", errRm)
	}

	if _, errStat := os.Stat(path); !os.IsNotExist(errStat) {
		t.Errorf("worktree dir still present after removal: %v", errStat)
	}

	if _, errStat := os.Stat(filepath.Dir(path)); !os.IsNotExist(errStat) {
		t.Errorf("empty trees/factory parent should be pruned: %v", errStat)
	}

	if _, errStat := os.Stat(filepath.Join(repos.RepoDir("proj"), typer.TreesDirName)); errStat != nil {
		t.Errorf("trees/ itself must survive: %v", errStat)
	}

	// The branch survived, so re-adding checks it out again.
	back, errBack := repos.AddWorktree(t.Context(), "proj", "main", branch)
	if errBack != nil || back != path {
		t.Fatalf("re-add of existing branch = %q, %v", back, errBack)
	}
}

func TestRemoveWorktreeDeletesBranch(t *testing.T) {
	t.Parallel()

	repos := ensured(t)
	branch := "factory/gone"

	if _, err := repos.AddWorktree(t.Context(), "proj", "main", branch); err != nil {
		t.Fatalf("AddWorktree: %v", err)
	}

	if err := repos.RemoveWorktree(t.Context(), "proj", branch, true); err != nil {
		t.Fatalf("RemoveWorktree(delete): %v", err)
	}

	if out := gitT(t, repos.GitDir("proj"), "branch", "--list", "factory/*"); out != "" {
		t.Errorf("branch still exists: %q", out)
	}

	if err := repos.RemoveWorktree(t.Context(), "proj", branch, false); !errors.Is(err, typer.ErrNotWorktree) {
		t.Errorf("RemoveWorktree(missing) = %v, want ErrNotWorktree", err)
	}
}

func TestAddWorktreeUnknownBase(t *testing.T) {
	t.Parallel()

	repos := ensured(t)

	if _, err := repos.AddWorktree(t.Context(), "proj", "nope", "factory/x"); !errors.Is(err, typer.ErrBaseNotFound) {
		t.Errorf("AddWorktree(unknown base) = %v, want ErrBaseNotFound", err)
	}
}
