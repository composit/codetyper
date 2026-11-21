# Deploying the factory

The daemon runs as a lingering systemd user service declared in a nix module
(`codetyper serve --exec podman`). What the module cannot do is
mint secrets, so the first deploy is a short checklist.

1. **Binary.** Until the module is tagged and packaged with `buildGoModule`:

   ```
   go install git.sr.ht/~mr_mattr/codetyper/cmd/codetyper@latest
   ```

   The service runs `~/go/bin/codetyper serve --exec podman` (override
   `local.codetyper.binary`).

2. **Claude token.** As the service user, `claude setup-token` (needs the
   subscription; opens a browser flow) and put the result in
   `~/.config/codetyper/env` (mode 0600):

   ```
   CODETYPER_CLAUDE_TOKEN=...
   CODETYPER_NTFY_TOPIC=<unguessable topic>
   CODETYPER_NTFY_TOKEN=<optional>
   ```

   The API token is generated into `~/.local/state/codetyper/api.token` on
   first start; set `CODETYPER_API_TOKEN` only to pin one.

3. **Factory key.** A second, passphrase-less key with push rights on
   sourcehut, because a lingering service cannot unlock the existing
   `codetyper` key:

   ```
   ssh-keygen -t ed25519 -N "" -C codetyper-factory -f ~/.ssh/codetyper-factory
   ```

   Add the public key at https://meta.sr.ht/keys. Host git clones and fetches
   with it; only `push` steps mount it (read-only, with `known_hosts` and
   strict host key checking). Commits stay unsigned.

4. **Images.** Per project, `cd ~/repos/<repo> && just rebuild` (the plain
   `build` reuses the cached npm layer and keeps an old Claude Code; the
   factory needs 2.1.302 or later for `--permission-prompts`). Check with
   `podman run --rm localhost/<repo>-dev:latest claude --version`.

5. **Switch and start.** `nixos-rebuild switch` on the host, then
   `systemctl --user status codetyper` and `journalctl --user -u codetyper -f`.

6. **First run.**

   ```
   codetyper run task.yaml        # submits through the daemon
   codetyper runs                 # status and cost
   codetyper logs <run> -f        # events
   codetyper inbox                # questions waiting; answer with `codetyper answer`
   codetyper runs --by workflow   # the first metrics readout
   ```

   The inbox page is `http://127.0.0.1:7777/inbox?token=$(cat ~/.local/state/codetyper/api.token)`
   from the host; to reach it from the tailnet, bind `api.bind` to the tailnet
   address and set `api.public_url` so notification links and the Host
   allowlist agree, or use an SSH port forward.

## Risks still open after the workstation runs

- A real Claude Code turn inside a project container has not run yet: it
  needs the token from step 2. Everything else about containers (mounts,
  worktrees, image check) has.
- Headless push over SSH with the factory key has not run yet (the e2e
  pushed to a local remote). The step is `git -c core.hooksPath=/dev/null
  push -u origin "$RUN_BRANCH"` with `GIT_SSH_COMMAND` pinned to the key.
- Rootless podman from a lingering user service: `systemd-run --user podman
  run --rm hello-world` on the host is the one-line check.
