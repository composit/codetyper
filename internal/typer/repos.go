package typer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Repo layout under Repos.Dir, matching what the nixos flake materializes
// for the operator's projects: a bare repo.git with one worktree per branch.
const (
	// BareDirName is the bare repository inside a project directory.
	BareDirName = "repo.git"
	// TreesDirName holds the worktrees.
	TreesDirName = "trees"
	// RemoteName is the only remote the factory talks to.
	RemoteName = "origin"
	// RemoteTemplatePlaceholder in Repos.RemoteTemplate is replaced by the repo name.
	RemoteTemplatePlaceholder = "{repo}"

	fetchRefspec = "+refs/heads/*:refs/remotes/" + RemoteName + "/*"
	repoDirPerm  = 0o750
)

// Errors.
var (
	ErrNoRemoteTemplate = errors.New("typer: no remote template configured")
	ErrBaseNotFound     = errors.New("typer: base ref not found")
	ErrNotWorktree      = errors.New("typer: not a registered worktree")
)

// Repos manages the per-project bare repositories and their worktrees on the
// host. Every git invocation runs on the host, never in a container, so the
// SSH key for fetching is the host's (the factory key).
type Repos struct {
	// Dir is the parent of every project directory, e.g. /home/user/repos.
	Dir string
	// RemoteTemplate is the clone URL with {repo} for the name,
	// e.g. git@git.sr.ht:~mr_mattr/{repo}.
	RemoteTemplate string
	// SSHKey, when set, is the private key host git uses to reach the remote.
	SSHKey string
}

// RepoDir is the project directory for name.
func (r *Repos) RepoDir(name string) string {
	return filepath.Join(r.Dir, name)
}

// GitDir is the bare repository for name.
func (r *Repos) GitDir(name string) string {
	return filepath.Join(r.RepoDir(name), BareDirName)
}

// WorktreeDir is where branch is checked out for name. Branch names may
// contain slashes; the directory nests accordingly.
func (r *Repos) WorktreeDir(name, branch string) string {
	return filepath.Join(r.RepoDir(name), TreesDirName, filepath.FromSlash(branch))
}

// Remote is the clone URL for name.
func (r *Repos) Remote(name string) (string, error) {
	if r.RemoteTemplate == "" {
		return "", ErrNoRemoteTemplate
	}

	return strings.ReplaceAll(r.RemoteTemplate, RemoteTemplatePlaceholder, name), nil
}

// Ensure makes sure the bare repository for name exists and is as current as
// the remote allows: it clones when absent, and otherwise fetches. A failed
// fetch of an existing repository is logged, not fatal, so an offline
// workstation can still run against what it has.
func (r *Repos) Ensure(ctx context.Context, name string) error {
	gitDir := r.GitDir(name)

	if _, err := os.Stat(filepath.Join(gitDir, "HEAD")); err == nil {
		if err := r.ensureFetchRefspec(ctx, name); err != nil {
			return err
		}

		if _, err := r.git(ctx, name, "fetch", "--prune", RemoteName); err != nil {
			slog.WarnContext(ctx, "fetch failed; continuing with local refs", "repo", name, "error", err)
		}

		return nil
	}

	remote, err := r.Remote(name)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(r.RepoDir(name), repoDirPerm); err != nil {
		return fmt.Errorf("creating %s: %w", r.RepoDir(name), err)
	}

	slog.InfoContext(ctx, "cloning", "repo", name, "remote", remote, "dir", gitDir)

	if _, err := r.run(ctx, r.RepoDir(name), "clone", "--bare", "--origin", RemoteName, remote, gitDir); err != nil {
		return err
	}

	if err := r.ensureFetchRefspec(ctx, name); err != nil {
		return err
	}

	if _, err := r.git(ctx, name, "fetch", "--prune", RemoteName); err != nil {
		return err
	}

	return nil
}

// AddWorktree checks out branch under trees/, creating the branch from the
// remote's base (or the local base when the remote has none) if it does not
// exist yet. Calling it again for the same branch returns the existing
// worktree, which is how a run resumes after a restart.
func (r *Repos) AddWorktree(ctx context.Context, name, base, branch string) (string, error) {
	path := r.WorktreeDir(name, branch)

	registered, err := r.worktreeRegistered(ctx, name, path)
	if err != nil {
		return "", err
	}

	if registered {
		return path, nil
	}

	if errDir := os.MkdirAll(filepath.Dir(path), repoDirPerm); errDir != nil {
		return "", fmt.Errorf("creating %s: %w", filepath.Dir(path), errDir)
	}

	if r.refExists(ctx, name, "refs/heads/"+branch) {
		_, errAdd := r.git(ctx, name, "worktree", "add", path, branch)

		return path, errAdd
	}

	start, err := r.startPoint(ctx, name, base)
	if err != nil {
		return "", err
	}

	_, err = r.git(ctx, name, "worktree", "add", "-b", branch, path, start)

	return path, err
}

// RemoveWorktree removes branch's worktree (and the branch when deleteBranch).
func (r *Repos) RemoveWorktree(ctx context.Context, name, branch string, deleteBranch bool) error {
	path := r.WorktreeDir(name, branch)

	registered, err := r.worktreeRegistered(ctx, name, path)
	if err != nil {
		return err
	}

	if !registered {
		return fmt.Errorf("%w: %s", ErrNotWorktree, path)
	}

	if _, err := r.git(ctx, name, "worktree", "remove", "--force", path); err != nil {
		return err
	}

	// A branch like factory/x leaves trees/factory behind; tidy empty parents
	// up to (not including) trees/.
	pruneEmptyDirs(filepath.Dir(path), filepath.Join(r.RepoDir(name), TreesDirName))

	if deleteBranch {
		if _, err := r.git(ctx, name, "branch", "-D", branch); err != nil {
			return err
		}
	}

	return nil
}

// pruneEmptyDirs removes dir and its parents while they are empty, stopping
// at stop. Failures are ignored: a non-empty directory is the normal case.
func pruneEmptyDirs(dir, stop string) {
	for dir != stop && strings.HasPrefix(dir, stop+string(filepath.Separator)) {
		if err := os.Remove(dir); err != nil {
			return
		}

		dir = filepath.Dir(dir)
	}
}

// startPoint prefers the remote-tracking base so a run forks from what is
// on the server, not from whatever a local checkout last had.
func (r *Repos) startPoint(ctx context.Context, name, base string) (string, error) {
	remoteRef := "refs/remotes/" + RemoteName + "/" + base
	if r.refExists(ctx, name, remoteRef) {
		return remoteRef, nil
	}

	if r.refExists(ctx, name, "refs/heads/"+base) {
		return "refs/heads/" + base, nil
	}

	return "", fmt.Errorf("%w: %s in %s", ErrBaseNotFound, base, name)
}

func (r *Repos) refExists(ctx context.Context, name, ref string) bool {
	_, err := r.git(ctx, name, "show-ref", "--verify", "--quiet", ref)

	return err == nil
}

func (r *Repos) worktreeRegistered(ctx context.Context, name, path string) (bool, error) {
	out, err := r.git(ctx, name, "worktree", "list", "--porcelain")
	if err != nil {
		return false, err
	}

	for line := range strings.SplitSeq(out, "\n") {
		if dir, ok := strings.CutPrefix(line, "worktree "); ok && filepath.Clean(dir) == filepath.Clean(path) {
			return true, nil
		}
	}

	return false, nil
}

// ensureFetchRefspec gives a bare clone (which has none) the usual
// remote-tracking refspec so fetch updates refs/remotes/origin/*.
func (r *Repos) ensureFetchRefspec(ctx context.Context, name string) error {
	out, err := r.git(ctx, name, "config", "--get-all", "remote."+RemoteName+".fetch")
	if err == nil && strings.Contains(out, fetchRefspec) {
		return nil
	}

	if _, err := r.git(ctx, name, "config", "--add", "remote."+RemoteName+".fetch", fetchRefspec); err != nil {
		return err
	}

	return nil
}

// git runs a git command against name's bare repository.
func (r *Repos) git(ctx context.Context, name string, args ...string) (string, error) {
	return r.run(ctx, r.RepoDir(name), append([]string{"--git-dir", r.GitDir(name)}, args...)...)
}

func (r *Repos) run(ctx context.Context, dir string, args ...string) (string, error) {
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if r.SSHKey != "" {
		env = append(env, "GIT_SSH_COMMAND=ssh -i "+r.SSHKey+" -o IdentitiesOnly=yes -o IdentityAgent=none -o BatchMode=yes")
	}

	var stdout, stderr bytes.Buffer

	cmd := exec.CommandContext(ctx, "git", args...) //nolint:gosec // arguments are paths and refs the factory chose
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}

	return strings.TrimSpace(stdout.String()), nil
}
