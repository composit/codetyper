package main

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"

	"git.sr.ht/~mr_mattr/codetyper/internal/store"
	"git.sr.ht/~mr_mattr/codetyper/internal/typer"
)

// workspace is where a step runs: a plain directory, or a fresh worktree of
// one of the factory's repositories that is removed again afterwards.
type workspace struct {
	repos  *typer.Repos
	dir    string
	repo   string
	branch string
	keep   bool
}

// workspace resolves --repo/--base/--branch or --dir into a directory,
// creating the worktree when a repository was named.
func (a *app) workspace(ctx context.Context, f *stepFlags) (*workspace, error) {
	if f.repo == "" {
		dir, err := filepath.Abs(f.dir)
		if err != nil {
			return nil, fmt.Errorf("resolving --dir: %w", err)
		}

		return &workspace{dir: dir, keep: true}, nil
	}

	repos := &typer.Repos{Dir: a.cfg.ReposDir, RemoteTemplate: a.cfg.Git.Remote, SSHKey: a.cfg.Git.SSHKey}

	if err := repos.Ensure(ctx, f.repo); err != nil {
		return nil, fmt.Errorf("ensuring repository %s: %w", f.repo, err)
	}

	branch := f.branch
	if branch == "" {
		branch = "factory/step-" + shortID(store.NewID())
	}

	dir, err := repos.AddWorktree(ctx, f.repo, f.base, branch)
	if err != nil {
		return nil, fmt.Errorf("adding worktree: %w", err)
	}

	slog.InfoContext(ctx, "worktree ready", "repo", f.repo, "branch", branch, "dir", dir)

	return &workspace{repos: repos, dir: dir, repo: f.repo, branch: branch, keep: f.keep}, nil
}

// cleanup removes a worktree the step created unless --keep was given.
func (w *workspace) cleanup(ctx context.Context) {
	if w.keep || w.repos == nil {
		return
	}

	if err := w.repos.RemoveWorktree(context.WithoutCancel(ctx), w.repo, w.branch, true); err != nil {
		slog.WarnContext(ctx, "removing worktree", "dir", w.dir, "error", err)

		return
	}

	slog.InfoContext(ctx, "worktree removed", "dir", w.dir)
}
