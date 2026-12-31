---
name: rv
description: Manage files, encrypted secrets, packages, profiles, and machine drift in a Revive workspace containing manifest.yaml.
---

# Revive workspace

Treat `manifest.yaml` and its repository-relative sources as desired state. Run `rv` from the
workspace root. Read the manifest to select the relevant profile; do not assume `base` exists.
Use `-m <manifest>` when the workspace uses a non-default manifest.

## Direction matters

- `rv restore <profile>` copies repository state to the machine.
- `rv backup <profile>` copies current machine state into the repository. Templates are skipped.

For a requested configuration change, edit the source declared in `manifest.yaml`, not its target.
Use `backup` only when the user wants to import an existing target-side change. Inspect its dry run
first and review the resulting repository diff.

## Inspect and validate

Prefer non-interactive diagnostics that cannot prompt:

```sh
rv --headless doctor -p <profile> --json
rv --headless status -p <profile> --json
rv --headless diff -p <profile> --unified
```

After editing the manifest, an asset, template, or encrypted secret, run `doctor` and then:

```sh
rv --headless restore <profile> --dry-run --non-interactive
```

A dry run does not change targets, create snapshots, fetch remote keys/repos, run hooks or `unless`
guards, or write the lockfile or package cache; it previews declared package sources, packages, and
`creates`-guarded lifecycle hooks read-only. A real restore changes the machine and can configure
system package repositories and run package managers, hooks, and plugins; run it only when the user
explicitly asks to apply the change. Under `--headless`, configuring system-level repositories (APT,
DNF, or `--system` Flatpak remotes) requires root or passwordless `sudo` (`sudo -n true`) and fails
fast otherwise; hooks run in a detached session with `RV_HEADLESS=1` and inject `-n` into direct
`sudo` commands. Do not use `--no-plugins` or `--force-packages` unless diagnosing the corresponding
subsystem. Treat a non-interactive prompt conflict as a finding; do not weaken its conflict strategy
merely to make validation pass.

If Revive reports an incomplete transaction, stop normal operations and ask before running
`rv recover`; do not delete journals or backups manually. Recovery changes machine state, and
rollback cannot reverse hook, plugin, package-repository, package-manager, service, or network side
effects.

## Manifest, repositories, and secrets

- Keep asset sources inside the repository and targets in `manifest.yaml`; use machine overrides
  only for genuine host differences.
- Declare third-party package sources (APT repositories and GPG keys, Flatpak remotes and optional
  `remote:ref` entries, Homebrew taps, DNF `.repo` URLs or COPR projects) under `repositories:`
  (root, per-profile, or `machine/{hostname}.yaml`) instead of per-asset shell hooks. Remote URLs
  must use `https://`, APT keyrings must live under `/etc/apt/keyrings/` or `/usr/share/keyrings/`,
  and dynamic values may use `{codename}`, `{distro}`, `{version_id}`, and `{arch}`.
- Use profile-level `hooks:` (`post_packages` and `post_restore`, overridable by `name` or disabled
  via `enabled: false` in child profiles and `machine/{hostname}.yaml`) for post-package tooling
  setup (e.g., Oh My Zsh, `pipx` tools) with configurable `timeout` (`1s`–`30m`, default `30s`) and
  idempotency guards (`creates:` preferred, `unless:` direct-argv). Per-asset and per-secret
  `hooks.pre` / `hooks.post` also support `timeout` and receive only metadata env vars (`RV_ASSET_*`),
  never secret contents.
- Preserve strict schema types, quoted permission modes such as `"0644"`, profile inheritance, and
  `${VAR}` / `${VAR:-default}` target syntax.
- Never print, commit, or stage plaintext secrets or age identities. Commit only encrypted `.age`
  files and declare them under `secrets:` with restrictive permissions.
- Prefer normal restore/backup flows for secrets. If explicit encryption is required, use
  `rv secret encrypt <plaintext> -o <destination>.age -r <recipient>` and remove the plaintext
  safely after verifying the ciphertext; never decrypt to stdout or into the repository.

Before handoff, review `git diff` and `git status` for unexpected generated state, identities,
plaintext secrets, `.env` files, or `manifest*.lock` files.
