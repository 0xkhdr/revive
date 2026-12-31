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
| `hooks.pre`, `hooks.post` | no | Lists of `{command: "..."}` entries. |

Conflict behavior applies when a target already exists. With `prompt`, an unchanged target that
the current lockfile proves rv created is safely reapplied without prompting. In headless or
non-interactive use, an unresolved `prompt` conflict is an error. Set an explicit strategy in CI.

A directory source with multiple targets selects a child whose basename matches each target. For
encrypted directory sources, `<target-basename>.age` is tried first. If no child matches, the
directory itself is used.

Per-asset hooks execute around each target inside the transaction and receive `RV_ASSET_ID`,
`RV_ASSET_TARGET`, `RV_TX_ID`, and `RV_HOOK_STAGE`. They time out after 30 seconds. Hooks do not run
for skipped assets or dry runs. Plugin references are not supported at asset level.

## Secrets

Secrets accept `id`, `source`, `target`, `permissions`, and `owner`. Type and encryption are
forced. Permissions default to `"0600"` and must not grant group or world access. Commit only the
age ciphertext; keep identities outside the repository.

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

## Machine overrides

Overrides default to `machine/{hostname}.yaml`; a missing file is normal. The file may contain only
`assets`, `secrets`, `repositories`, and `packages`. Assets, secrets, and repositories replace
resolved items by ID/name (and `enabled: false` can disable an inherited APT/DNF repo on a single
host). Package lists append, while Node settings overwrite.

Use overrides for genuine host differences. Keep portable values in `.env` and profiles; this
keeps the shared manifest reviewable.

## Retention

`backup_retention.max_count` and `max_age_days` default to `10` and `30`; both must be at least `1`.
They control old snapshot pruning, never active recovery journals.
