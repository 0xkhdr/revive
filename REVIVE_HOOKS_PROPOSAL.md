# Feature Proposal: Profile-Level Hooks, Configurable Timeouts, and Secret Post-Hooks

> **Status:** Draft analysis for planning  
> **Target repository:** `0xkhdr/revive` (`rv`)  
> **Source workspace:** `personal-backup` (`machine/thinkpad-e15-gen-4`)

## Problem Statement

While preparing a fresh Ubuntu workstation recovery manifest in `personal-backup`, two common setup workflows could not be expressed cleanly in `rv` v2 manifests:

1. **Installing shell frameworks & plugins after packages (Oh My Zsh + plugins, `pipx` tools):**
   - `assets[].hooks.post` runs in **Step 6** (per-target mutation), *before* `repositories` and `packages` (`git`, `zsh`, `curl`, `pipx`) are installed in **Step 7**.
   - `HookTimeout` is hardcoded to `30s` (`internal/transaction/transaction.go`), which is too tight for cloning multiple Git repositories (e.g., Oh My Zsh + `fzf-tab`, `zsh-syntax-highlighting`, `zsh-autosuggestions`, `zsh-completions`) over slow networks.
   - `pipx install forti-connect` similarly requires `pipx` to be installed first via `apt`.

2. **Installing an encrypted script to a system/executable path (`vpn-compliance`):**
   - `secrets:` does not support `hooks:` at all (only `assets:` does).
   - `secrets:` enforces restrictive permissions (no group/world access, so executable `0755` is rejected).
   - As a result, `vpn-compliance` must be decrypted to a staging path (`~/.local/share/vpn/vpn-compliance` at `0600`), leaving the user with a manual `sudo install -m 755 ... /usr/local/bin/vpn-compliance` step — and causing `rv doctor` / `rv status` to report the staging target as `missing` when only `/usr/local/bin/vpn-compliance` is kept on disk.

## Current `revive` Architecture Constraints

From `docs/Architecture.md`, `docs/Manifest.md`, and `internal/transaction/transaction.go`:

```text
5. pre-restore plugins
6. Per-target: delete → pre-hook → atomic write/symlink → chmod/chown → post-hook  (HookTimeout = 30s)
7. repositories → install missing packages
8. post-restore plugins → verify targets
9. atomic lockfile write → commit journal
```

- Hook commands are word-split and executed directly (no implicit shell; `sh -c` is explicit).
- Per-asset hooks receive `RV_ASSET_ID`, `RV_ASSET_TARGET`, `RV_TX_ID`, and `RV_HOOK_STAGE`.
- Executed hooks are recorded in the transaction journal because rollback cannot undo side effects.
- Hooks do not run for skipped assets or `--dry-run`.
- System-level repository/source commands use direct execution when `euid == 0` and explicit `sudo` (or `sudo -n` after probing `sudo -n true` under `--headless`) otherwise.

## Proposed Design (Primary Scope)

### 1. Configurable `timeout` on Hooks
Allow an optional `timeout` field on hook entries (duration string or integer seconds — align with existing `revive` manifest conventions, e.g., plugin timeouts).
- Default remains `30s` (preserves existing behavior).
- Enforce a sensible validation check (must be `> 0`, optional upper bound if desired).

### 2. Profile-Level (and/or Root-Level) `hooks`
Add an optional `hooks:` block on profiles (inherited/merged like other profile sections, and overridable in `machine/{hostname}.yaml`) with clear lifecycle stages:

- `post_packages` — runs after Step 7 (`repositories` + `packages`), before Step 8 verification/lockfile commit.
- `post_restore` (optional) — runs after Step 8 or alongside `post-restore` plugins (clarify ordering vs plugins and target verification).

Illustrative YAML (final field names should match `revive` schema conventions):

```yaml
profiles:
  base:
    hooks:
      post_packages:
        - name: install oh-my-zsh
          command: sh -c "git clone --depth=1 https://github.com/ohmyzsh/ohmyzsh.git \"$HOME/.oh-my-zsh\""
          timeout: 120s
          creates: ${HOME}/.oh-my-zsh
        - name: install forti-connect
          command: pipx install forti-connect
          timeout: 120s
          unless: command -v forti-connect >/dev/null 2>&1
  vpn:
    hooks:
      post_restore:
        - name: install vpn-compliance binary
          command: sudo install -m 755 ${HOME}/.local/share/vpn/vpn-compliance /usr/local/bin/vpn-compliance
          timeout: 30s
```

### 3. Optional Idempotency Guards (`creates` / `unless`)
To keep `rv restore` idempotent and `--dry-run` accurate:
- `creates: <path>` — expand `${VAR}` / `${VAR:-default}`; skip the hook if the path already exists.
- `unless: <command>` — skip the hook if the command exits `0` (decide whether this should run in `--dry-run` as a read-only check; if it can invoke arbitrary code, document the trust boundary).

### 4. Optional: `hooks.post` on `secrets:` Entries
Allow `hooks.pre` / `hooks.post` on `secrets:` with the same execution contract as `assets:`:
- Pass only metadata env vars (`RV_ASSET_ID`, `RV_ASSET_TARGET`, `RV_TX_ID`, `RV_HOOK_STAGE`) — **never** secret contents.
- Ensure command/error output passes through `internal/scrub`.
- Useful when a single secret needs an immediate post-decrypt step (e.g., installing a decrypted script to `/usr/local/bin`).

## Alternative / Future Consideration: Declarative `git_repos:`

```yaml
git_repos:
  - url: https://github.com/ohmyzsh/ohmyzsh.git
    target: ${HOME}/.oh-my-zsh
    depth: 1
```

- **Pros:** Zero shell commands, first-class drift detection in `rv status`, clean `--dry-run` preview.
- **Cons:** Narrow scope — only solves Git clones; does not solve `pipx install` or `sudo install -m 755` for `vpn-compliance`.
- **Recommendation:** Treat `git_repos:` as a separate follow-up feature rather than a replacement for lifecycle hooks.

## Security, Reliability & UX Considerations

- **No implicit shell:** Preserve direct argv execution (`sh -c` remains explicit).
- **Strict YAML decoding:** Reject unknown fields and invalid types/durations during planning (before any mutation).
- **Environment expansion:** Support `${VAR}` / `${VAR:-default}` consistently with `assets[].target`, failing fast on missing required env vars.
- **Dry-run (`--dry-run`):** Never execute mutating hooks. Report which hooks would run vs which are skipped (e.g., due to `creates:`).
- **Headless (`--headless`):** Respect non-interactive expectations; avoid hanging on `sudo` password prompts.
- **Journaling & `rv recover`:** Record profile-level hooks in the transaction journal just like per-asset hooks, clearly flagging that rollback cannot undo their side effects.
- **Deduplication across profile inheritance:** Define deterministic ordering when a child profile extends a parent profile that also declares hooks (parent hooks first, child hooks second).
- **Backward compatibility:** Existing manifests without `timeout`, profile `hooks`, or secret `hooks` must continue to validate and behave identically.

## Open Questions for Planning

1. Should `hooks:` exist only under `profiles.<name>` (and `machine/{hostname}.yaml`), or also at the manifest root (like `repositories:`)?
2. Should `timeout` be a Go duration string (`"120s"`, `"2m"`) or integer seconds (matching `plugins`)?
3. Should `creates:` alone be supported in v1, or both `creates:` and `unless:`?
4. Should `secrets:` support `hooks:` directly, or is profile-level `hooks.post_restore` sufficient?
5. How should `rv doctor` and `rv status` surface profile-level hooks (e.g., validate `command` / syntax / `creates:` path)?
6. What happens if a `post_packages` hook fails after packages were already installed — fail and roll back filesystem targets while reporting installed packages + executed hooks in the journal (matching current behavior)?

## Acceptance Criteria

- [ ] Per-hook `timeout` is parsed, validated, and enforced (default `30s`).
- [ ] Profile-level `post_packages` hooks execute deterministically after package installation and before lockfile commit.
- [ ] Profile inheritance merges hooks deterministically (parent → child); machine overrides can add/override as appropriate.
- [ ] `creates:` (if included) skips hooks idempotently when the target path already exists.
- [ ] `--dry-run` previews hooks without executing them.
- [ ] Executed hooks and timeouts are recorded in the transaction journal and surfaced by `rv recover`.
- [ ] Existing v1/v2 manifests remain backward compatible.
- [ ] Docs (`docs/Manifest.md`, `docs/Architecture.md`, `docs/Operations.md`) and `.agents/skills/rv/SKILL.md` are updated alongside implementation.
- [ ] Unit/integration tests cover ordering (assets → packages → `post_packages`), timeout enforcement, `creates:` skip behavior, dry-run, and journal recording.
