package typer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ClaudeHomeVolume is the named volume that holds the agent's ~/.claude
// (session transcripts, caches). It is shared by every step container.
const ClaudeHomeVolume = "codetyper_claude-home"

// MountSet names a group of mounts a workflow step may ask for.
type MountSet string

// Mount sets. Agent steps may use repo and docs; only command steps may use
// sshkey, which is what keeps repo content from steering an agent into a push.
const (
	// MountRepo is the project directory at its host path (so worktree gitdir
	// pointers resolve), the containerized git identity, the per-project
	// Claude settings and the shared ~/.claude volume.
	MountRepo MountSet = "repo"
	// MountDocs is the shared agent documentation and CLAUDE.md files, read-only.
	MountDocs MountSet = "docs"
	// MountSSHKey is the factory's push key and known_hosts, read-only, with
	// GIT_SSH_COMMAND pinned to them.
	MountSSHKey MountSet = "sshkey"
)

// Errors.
var (
	ErrUnknownMountSet = errors.New("typer: unknown mount set")
	ErrNoSSHKey        = errors.New("typer: no factory ssh key configured")
)

// ParseMountSet validates a mount set name from a workflow file.
func ParseMountSet(_ context.Context, s string) (MountSet, error) {
	switch m := MountSet(s); m {
	case MountRepo, MountDocs, MountSSHKey:
		return m, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrUnknownMountSet, s)
	}
}

// Mounter resolves mount sets against the host layout. Home is both the host
// home and the container HOME (the dev image sets HOME=/home/user).
type Mounter struct {
	Home       string
	ReposDir   string
	SSHKey     string
	KnownHosts string
}

// Resolved is what a step's mount sets amount to.
type Resolved struct {
	Mounts []Mount
	Env    []string
}

// Resolve turns sets into concrete mounts and environment for repoName.
// Optional host files that do not exist are skipped; the SSH key is not
// optional once sshkey is requested.
func (m *Mounter) Resolve(_ context.Context, sets []MountSet, repoName string) (*Resolved, error) {
	var res Resolved

	for _, set := range sets {
		switch set {
		case MountRepo:
			res.Mounts = append(res.Mounts, m.repo(repoName)...)
		case MountDocs:
			res.Mounts = append(res.Mounts, m.docs()...)
		case MountSSHKey:
			mounts, env, err := m.sshKey()
			if err != nil {
				return nil, err
			}

			res.Mounts = append(res.Mounts, mounts...)
			res.Env = append(res.Env, env...)
		default:
			return nil, fmt.Errorf("%w: %q", ErrUnknownMountSet, set)
		}
	}

	return &res, nil
}

// Plain is the mount set for a directory that is not one of the factory's
// repositories (the `codetyper step --dir` probe): the directory itself plus
// the agent's identity and settings.
func (m *Mounter) Plain(dir string) []Mount {
	return append([]Mount{{Source: dir, Target: dir}}, m.agentHome()...)
}

func (m *Mounter) repo(repoName string) []Mount {
	dir := filepath.Join(m.ReposDir, repoName)

	return append([]Mount{{Source: dir, Target: dir}}, m.agentHome()...)
}

// agentHome is the shared ~/.claude volume, the containerized git identity
// and the per-project Claude settings.
func (m *Mounter) agentHome() []Mount {
	mounts := make([]Mount, 0, 3) //nolint:mnd // the volume plus the two optional files below

	mounts = append(mounts, Mount{Source: ClaudeHomeVolume, Target: filepath.Join(m.Home, ".claude")})

	return append(mounts, existing(
		Mount{Source: filepath.Join(m.Home, ".config", "git", "config.containerized"), Target: filepath.Join(m.Home, ".config", "git", "config"), ReadOnly: true},
		Mount{Source: filepath.Join(m.Home, ".claude", "settings.codetyper.json"), Target: filepath.Join(m.Home, ".claude", "settings.json"), ReadOnly: true},
	)...)
}

func (m *Mounter) docs() []Mount {
	return existing(
		Mount{Source: filepath.Join(m.Home, ".config", "agents", "docs"), Target: filepath.Join(m.Home, ".config", "agents", "docs"), ReadOnly: true},
		Mount{Source: filepath.Join(m.Home, ".claude", "CLAUDE.md"), Target: filepath.Join(m.Home, "CLAUDE.md"), ReadOnly: true},
		Mount{Source: filepath.Join(m.ReposDir, "CLAUDE.md"), Target: filepath.Join(m.ReposDir, "CLAUDE.md"), ReadOnly: true},
		Mount{Source: filepath.Join(m.Home, ".config", "golangci-lint", "golangci-lint.yml"), Target: filepath.Join(m.Home, ".config", "golangci-lint", "golangci-lint.yml"), ReadOnly: true},
	)
}

func (m *Mounter) sshKey() ([]Mount, []string, error) {
	if m.SSHKey == "" {
		return nil, nil, ErrNoSSHKey
	}

	if _, err := os.Stat(m.SSHKey); err != nil {
		return nil, nil, fmt.Errorf("%w: %s: %w", ErrNoSSHKey, m.SSHKey, err)
	}

	target := filepath.Join(m.Home, ".ssh", filepath.Base(m.SSHKey))
	mounts := []Mount{{Source: m.SSHKey, Target: target, ReadOnly: true}}

	if m.KnownHosts != "" {
		mounts = append(mounts, existing(Mount{Source: m.KnownHosts, Target: filepath.Join(m.Home, ".ssh", "known_hosts"), ReadOnly: true})...)
	}

	// StrictHostKeyChecking with the pinned known_hosts: a tampered remote URL
	// cannot make the key authenticate to an unknown host.
	env := []string{"GIT_SSH_COMMAND=ssh -i " + target + " -o IdentitiesOnly=yes -o IdentityAgent=none -o BatchMode=yes -o StrictHostKeyChecking=yes"}

	return mounts, env, nil
}

// existing keeps the mounts whose source exists on the host.
func existing(candidates ...Mount) []Mount {
	var out []Mount

	for _, c := range candidates {
		if _, err := os.Stat(c.Source); err == nil {
			out = append(out, c)
		}
	}

	return out
}
