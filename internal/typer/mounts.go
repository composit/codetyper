package typer

import (
	"os"
	"path/filepath"
)

// ClaudeHomeVolume is the named volume that holds the agent's ~/.claude
// (session transcripts, caches). It is shared by every step container.
const ClaudeHomeVolume = "codetyper_claude-home"

// AgentMounts is the mount set for an agent step: the repository at the same
// absolute path as on the host (so worktree gitdir pointers resolve), the
// containerized git identity, the per-project Claude settings, and a shared
// ~/.claude volume. No SSH key: agent steps must not be able to push.
// home is the host home directory, which the dev image uses as HOME too.
func AgentMounts(home, repoDir string) []Mount {
	mounts := []Mount{
		{Source: repoDir, Target: repoDir},
		{Source: ClaudeHomeVolume, Target: filepath.Join(home, ".claude")},
	}

	optional := []Mount{
		{Source: filepath.Join(home, ".config", "git", "config.containerized"), Target: filepath.Join(home, ".config", "git", "config"), ReadOnly: true},
		{Source: filepath.Join(home, ".claude", "settings.codetyper.json"), Target: filepath.Join(home, ".claude", "settings.json"), ReadOnly: true},
	}

	for _, m := range optional {
		if _, err := os.Stat(m.Source); err == nil {
			mounts = append(mounts, m)
		}
	}

	return mounts
}
