# Manifest reference

Revive strictly decodes YAML: unknown fields and wrong types fail before any mutation. Schema
versions `1` and `2` are supported; omitted `version` defaults to `2`. Prefer version `2` for new
workspaces.

```yaml
version: 2

assets:
  - id: zshrc
    type: symlink
    source: assets/zshrc
    target: ${HOME}/.zshrc
    permissions: "0644"
    conflict_strategy: prompt

  - id: gitconfig
    type: template
    source: assets/gitconfig.tmpl
    target: ${HOME}/.gitconfig
    permissions: "0644"
    template_vars:
      email: dev@example.com
    hooks:
      post:
        - command: git config --global core.autocrlf input

secrets:
  - id: app_env
    source: secrets/app.env.age
    target: ${APP_DIR}/.env
    permissions: "0600"

packages:
  apt: [git, zsh, ripgrep]
  docker:
    images: [postgres:16]
  node:
    version_file: .nvmrc

profiles:
  base:
    assets: [zshrc, gitconfig]
    packages: [apt]
  work:
    extends: [base]
    secrets: [app_env]
    packages: [docker, node]

machine_overrides:
  enabled: true
  path: machine/{hostname}.yaml

backup_retention:
  max_count: 10
  max_age_days: 30
```

## Assets

| Field | Required | Values/default |
|---|---|---|
| `id` | yes | Unique across assets and secrets. |
| `type` | no | `symlink` (default), `copy`, `template`, or `secret`. |
| `source` | yes | Repository-relative path; absolute paths and `..` escapes are rejected. |
| `target` | yes | String or string list. `${VAR}` and `${VAR:-default}` are supported. |
| `permissions` | no | Quoted four-digit octal, such as `"0644"`. |
| `owner` | no | Unix user name. Applying it may require elevated privileges. |
| `conflict_strategy` | no | `prompt` (default), `overwrite`, `skip`, or `abort`. |
| `encrypted` | no | Boolean; forced to `true` for type `secret`. Prefer the `secrets` section. |
| `template_vars` | no | Template context values; override environment and built-ins. |
| `hooks.pre`, `hooks.post` | no | Lists of `{command: "...", timeout: "30s"}` entries. |

Conflict behavior applies when a target already exists. With `prompt`, an unchanged target that
the current lockfile proves rv created is safely reapplied without prompting. In headless or
non-interactive use, an unresolved `prompt` conflict is an error. Set an explicit strategy in CI.

A directory source with multiple targets selects a child whose basename matches each target. For
encrypted directory sources, `<target-basename>.age` is tried first. If no child matches, the
directory itself is used.

Per-asset hooks execute around each target inside the transaction and receive `RV_ASSET_ID`,
`RV_ASSET_TARGET`, `RV_TX_ID`, and `RV_HOOK_STAGE`. Commands are word-split and executed directly
without a shell; `${VAR}` and `${VAR:-default}` expand inside unquoted and double-quoted segments
without re-splitting, while single-quoted segments stay literal. Optional `timeout` accepts a Go
duration string between `1s` and `30m` (default `30s`). Hooks do not run for skipped assets or dry
runs. Plugin references are not supported at asset level.

## Secrets

Secrets accept `id`, `source`, `target`, `permissions`, `owner`, and `hooks` (`pre` / `post`). Type
and encryption are forced. Permissions default to `"0600"` and must not grant group or world
access. Secret hooks follow the same execution and `timeout` contract as asset hooks and receive
only metadata environment variables (`RV_ASSET_ID`, `RV_ASSET_TARGET`, `RV_TX_ID`, `RV_HOOK_STAGE`)
— never secret contents — with error output scrubbed. Commit only the age ciphertext; keep
identities outside the repository.

Use a source file for one target. For several targets, use a source directory containing one
`<target-basename>.age` file per target:

```yaml
secrets:
  - id: app_files
    source: secrets/app
    target:
      - ${APP_DIR}/.env
      - ${APP_DIR}/credentials.json
```

## Templates

Templates use Go `text/template` with `missingkey=error`. Context precedence, last value winning:
process environment, built-ins, then `template_vars`.

Built-ins: `._hostname`, `._user`, `._platform`, `._arch`, `._home`, `._repo_dir`.

Helpers: `upper`, `lower`, `trim`, `replace`, `join`, `default`, and `env`, plus standard
`text/template` built-ins.

```gotemplate
[user]
name = {{ ._user }}
email = {{ .email }}
editor = {{ default "vim" .EDITOR }}

{{ if eq ._platform "darwin" }}
[credential]
helper = osxkeychain
{{ end }}
```

Run `rv doctor` after editing templates; it reports syntax that Go `text/template` cannot execute.

## Packages, repositories, and profiles

Flat package groups: `brew`, `apt`, `flatpak`, `snap`, `pacman`, `dnf`, `nix`, `cargo`, and `pip`.
Structured groups are `docker.images` and `node.version`/`node.version_file`; explicit Node
`version` wins. Profiles reference group names, not individual package names.

### Package repositories (`repositories`)

Third-party package repositories, remotes, and taps are declared in the optional `repositories`
section at the manifest root, inside a profile, or in `machine/{hostname}.yaml`. During restore,
each manager ensures its declared sources **before** installing packages for that manager.

```yaml
repositories:
  apt:
    - name: docker
      uri: https://download.docker.com/linux/{distro}
      suites: ["{codename}"]
      components: [stable]
      architectures: ["{arch}"]
      key_url: https://download.docker.com/linux/{distro}/gpg
      keyring: /etc/apt/keyrings/docker.asc
      # Optional integrity checks:
      # key_sha256: "<64-hex-sha256>"
      # key_fingerprint: "9DC8 5822 9FC7 DD38 854A E2D8 8D81 803C 0EBF CD88"

  flatpak:
    - name: flathub
      url: https://dl.flathub.org/repo/flathub.flatpakrepo
      scope: user
      default: true
    - name: corp-hub
      url: https://flatpak.example.com/corp.flatpakrepo
      scope: system

  brew:
    - tap: homebrew/cask-fonts
    - tap: hashicorp/tap
      url: https://github.com/hashicorp/homebrew-tap

  dnf:
    - name: docker-ce
      repo_url: https://download.docker.com/linux/fedora/docker-ce.repo
    - name: ghostty
      copr: pgdev/ghostty

packages:
  apt: [docker-ce, docker-ce-cli, containerd.io]
  flatpak:
    - org.gimp.GIMP                  # uses the default remote (flathub)
    - corp-hub:com.example.Internal  # explicit remote:ref selection
  brew: [terraform]
  dnf: [docker-ce, ghostty]
```

Supported providers and rules:

- **APT (`repositories.apt`)**: writes DEB822 entries to `/etc/apt/sources.list.d/<name>.sources`
  with `Signed-By`. Fields: `name`, `uri`, `suites`, `components` (required); `types` (defaults
  to `[deb]`, values `deb` or `deb-src`), `architectures`, `key_url`, `keyring` (defaults to
  `/etc/apt/keyrings/<name>.asc` when `key_url` is set; must be clean, absolute, end in `.asc` or
  `.gpg`, and stay under `/etc/apt/keyrings/` or `/usr/share/keyrings/`), `key_sha256`,
  `key_fingerprint`, `enabled` (defaults to `true`). Armored keys written to `.gpg` are dearmored
  with `gpg --batch --yes --dearmor`; `.asc` keyrings need no `gpg` binary. When any APT source
  changes, `rv` runs a single `apt-get update` before installing APT packages.
- **Flatpak (`repositories.flatpak`)**: `name` and `url` (required), `scope` (`user` default, or
  `system`), and `default` (`bool`, at most one per block). Entries in `packages.flatpak` may be
  bare refs (`org.gimp.GIMP`) or `remote:ref` (`corp-hub:com.example.Internal`).
- **Homebrew (`repositories.brew`)**: `tap` (`owner/repo`, required) and optional `url`
  (`https://...`). Never uses `sudo`.
- **DNF (`repositories.dnf`)**: `name` (required), plus exactly one of `repo_url` (`https://...`,
  written to `/etc/yum.repos.d/<name>.repo`, with optional `repo_sha256`) or `copr`
  (`owner/project` or `@group/project`), and optional `enabled` (defaults to `true`).

All remote URLs must use `https://`. Supported template variables inside repository URLs, APT
suites, and APT architectures are `{codename}`, `{distro}`, `{version_id}`, and `{arch}`
(resolved from `/etc/os-release` and the host architecture). Unknown variables fail validation at
load time.

### Profiles

Profiles may reference global asset/secret IDs or contain inline definitions. Parents resolve
before children; a child replaces an inherited item with the same ID. Top-level
`repositories.<group>` entries are automatically included whenever a profile selects `<group>` in
`packages`; profile-level `repositories` override inherited or global entries by name (or
case-insensitive tap for `brew`). Multiple requested profiles merge in command-line order.
Package entries are deduplicated while preserving order. Cycles and unknown references are errors.

### Profile lifecycle hooks (`hooks`)

Profiles (and `machine/{hostname}.yaml`) may declare lifecycle hooks under `hooks:` that run
outside individual asset targets:

- `post_packages`: runs immediately after package sources (`repositories`) and missing packages
  are installed, so hooks can rely on tools installed by package managers (such as `git`, `zsh`, or
  `pipx`).
- `post_restore`: runs after `post_packages` and before `post-restore` plugins and target
  verification.

```yaml
profiles:
  base:
    packages: [apt]
    hooks:
      post_packages:
        - name: install oh-my-zsh
          command: sh -c "git clone --depth=1 https://github.com/ohmyzsh/ohmyzsh.git \"$HOME/.oh-my-zsh\""
          timeout: 120s
          creates: ${HOME}/.oh-my-zsh
        - name: install forti-connect
          command: pipx install forti-connect
          timeout: 120s
          unless: sh -c "command -v forti-connect >/dev/null 2>&1"
      post_restore:
        - name: install vpn-compliance binary
          command: sudo install -m 755 ${HOME}/.local/share/vpn/vpn-compliance /usr/local/bin/vpn-compliance
          timeout: 30s
```

Fields on each lifecycle hook entry:

| Field | Required | Values/default |
|---|---|---|
| `name` | yes | Unique within the same stage of a profile/override; used for merging, logs, and journals. |
| `command` | yes | Word-split and executed directly (no implicit shell). `${VAR}` / `${VAR:-default}` expand outside single quotes. |
| `timeout` | no | Go duration string between `1s` and `30m`; defaults to `30s`. |
| `creates` | no | Path (`${VAR}` / `${VAR:-default}` supported); skips the hook if the path already exists (`Lstat`). |
| `unless` | no | Direct-argv guard command (no implicit shell); skips the hook if it exits `0`. Never runs in `--dry-run`. |
| `enabled` | no | Boolean (defaults to `true`); set `false` in a child profile or machine override to disable an inherited hook. |

Profile hooks inherit parent-before-child and deduplicate/override last-write-wins by `(stage,
name)`, preserving first-seen order. Executed hooks receive `RV_HOOK_NAME`, `RV_HOOK_STAGE`,
`RV_TX_ID`, `RV_REPO_DIR`, `RV_PROFILES`, and (under `--headless`) `RV_HEADLESS=1`, with working
directory set to the workspace root. Failure or timeout rolls back managed filesystem targets and
records every executed hook and its timeout in the transaction journal.

## Machine overrides

Overrides default to `machine/{hostname}.yaml`; a missing file is normal. The file may contain only
`assets`, `secrets`, `repositories`, `packages`, and `hooks`. Assets, secrets, repositories, and
lifecycle hooks replace resolved items by ID/name (and `enabled: false` can disable an inherited
APT/DNF repo or lifecycle hook on a single host). Package lists append, while Node settings
overwrite.

Use overrides for genuine host differences. Keep portable values in `.env` and profiles; this
keeps the shared manifest reviewable.

## Retention

`backup_retention.max_count` and `max_age_days` default to `10` and `30`; both must be at least `1`.
They control old snapshot pruning, never active recovery journals.
