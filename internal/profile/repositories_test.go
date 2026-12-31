package profile

import (
	"testing"

	"github.com/stretchr/testify/require"
)

const repoManifest = `
version: 2
repositories:
  apt:
    - name: docker
      uri: https://download.docker.com/linux/ubuntu
      suites: ["{codename}"]
      components: [stable]
      key_url: https://download.docker.com/linux/ubuntu/gpg
  flatpak:
    - name: flathub
      url: https://dl.flathub.org/repo/flathub.flatpakrepo
      scope: user
  brew:
    - tap: homebrew/cask-fonts
  dnf:
    - name: ghostty
      copr: pgdev/ghostty
packages:
  apt: [docker-ce]
  flatpak: [flathub:org.gimp.GIMP]
  brew: [fzf]
  dnf: [ghostty]
profiles:
  macos:
    packages: [brew]
  base:
    packages: [apt, flatpak]
  work:
    extends: [base]
    repositories:
      apt:
        - name: docker
          uri: https://mirror.internal/docker/ubuntu
          suites: ["{codename}"]
          components: [stable]
          key_url: https://mirror.internal/docker/gpg
        - name: corp
          uri: https://apt.corp.example/ubuntu
          suites: ["{codename}"]
          components: [main]
      flatpak:
        - name: internal
          url: https://flatpak.corp.example/internal.flatpakrepo
          scope: system
          default: true
    packages: [apt]
  work_child:
    extends: [work]
    packages: [apt]
`

func TestRepositoriesScopedToActivePackageGroups(t *testing.T) {
	t.Parallel()
	m := load(t, repoManifest)

	mac, err := Resolve(m, "macos")
	require.NoError(t, err)
	require.Len(t, mac.Repositories.Brew, 1)
	require.Empty(t, mac.Repositories.Apt, "apt repos must not leak into a brew-only profile")
	require.Empty(t, mac.Repositories.Flatpak)
	require.Empty(t, mac.Repositories.Dnf)
}

func TestRepositoriesInheritanceAndOverridePreservation(t *testing.T) {
	t.Parallel()
	m := load(t, repoManifest)

	work, err := Resolve(m, "work")
	require.NoError(t, err)
	require.Len(t, work.Repositories.Apt, 2)
	require.Equal(t, "docker", work.Repositories.Apt[0].Name, "overridden repo keeps first-seen position")
	require.Equal(t, "https://mirror.internal/docker/ubuntu", work.Repositories.Apt[0].URI)
	require.Equal(t, "corp", work.Repositories.Apt[1].Name)

	require.Len(t, work.Repositories.Flatpak, 2)
	require.False(t, work.Repositories.Flatpak[0].Default, "new default clears earlier default")
	require.True(t, work.Repositories.Flatpak[1].Default)

	// A grandchild referencing `packages: [apt]` must NOT clobber `work`'s override of `docker`
	// with the global definition.
	child, err := Resolve(m, "work_child")
	require.NoError(t, err)
	require.Equal(t, "https://mirror.internal/docker/ubuntu", child.Repositories.Apt[0].URI)
}

func TestRepositoriesMachineOverrideMerge(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	writeOverride(t, repo, "workstation", `
repositories:
  apt:
    - name: docker
      uri: https://local-cache.lan/docker
      suites: ["{codename}"]
      components: [stable]
      enabled: false
  brew:
    - tap: custom/tools
packages:
  dnf: [htop]
`)
	m := load(t, repoManifest)
	r, err := Resolve(m, "base")
	require.NoError(t, err)
	require.NoError(t, ApplyOverrides(m, r, repo, "workstation"))

	require.Len(t, r.Repositories.Apt, 1)
	require.Equal(t, "https://local-cache.lan/docker", r.Repositories.Apt[0].URI)
	require.False(t, r.Repositories.Apt[0].IsEnabled())
	require.Len(t, r.Repositories.Brew, 1)
	require.Equal(t, "custom/tools", r.Repositories.Brew[0].Tap)
	// Adding dnf packages via machine override also seeds global dnf repositories.
	require.Len(t, r.Repositories.Dnf, 1)
	require.Equal(t, "ghostty", r.Repositories.Dnf[0].Name)
}

func TestMalformedRepositoryOverrideErrors(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	writeOverride(t, repo, "badhost", `
repositories:
  apt:
    - name: bad
      uri: http://insecure.example.com
      suites: [noble]
      components: [main]
`)
	m := load(t, repoManifest)
	r, err := Resolve(m, "base")
	require.NoError(t, err)
	require.ErrorIs(t, ApplyOverrides(m, r, repo, "badhost"), ErrOverride)
}
