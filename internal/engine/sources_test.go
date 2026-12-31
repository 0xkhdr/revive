package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xkhdr/revive/internal/lockfile"
	"github.com/0xkhdr/revive/internal/platform"
)

func ubuntuDetector(t *testing.T) *platform.Detector {
	t.Helper()
	p := filepath.Join(t.TempDir(), "os-release")
	require.NoError(t, os.WriteFile(p, []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\nVERSION_CODENAME=noble\n"), 0o644))
	return &platform.Detector{GOOS: "linux", GOARCH: "amd64", OSRelease: p}
}

func TestRestoreConfiguresSourcesBeforeInstallingPackages(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("-----BEGIN PGP PUBLIC KEY BLOCK-----\nKEY\n-----END PGP PUBLIC KEY BLOCK-----\n"))
	}))
	defer srv.Close()

	w := newWorkspace(t)
	w.manifest(fmt.Sprintf(`
version: 2
repositories:
  apt:
    - name: docker
      uri: %s/linux/{distro}
      suites: ["{codename}"]
      components: [stable]
      key_url: %s/gpg
      keyring: /etc/apt/keyrings/docker.asc
  flatpak:
    - name: flathub
      url: https://dl.flathub.org/repo/flathub.flatpakrepo
      scope: user
  brew:
    - tap: hashicorp/tap
packages:
  apt: [docker-ce]
  flatpak: [flathub:org.gimp.GIMP]
  brew: [terraform]
profiles:
  base:
    packages: [brew, apt, flatpak]
`, srv.URL, srv.URL))

	w.runner.Path["apt-get"] = true
	w.runner.Path["dpkg"] = true
	w.runner.Path["flatpak"] = true
	w.runner.Path["brew"] = true
	w.runner.Fail["dpkg -s docker-ce"] = errors.New("not installed")
	w.runner.Fail["flatpak info --user org.gimp.GIMP"] = errors.New("not installed")
	w.runner.Fail["brew list --versions terraform"] = errors.New("not installed")

	rootDir := t.TempDir()
	r := w.restorer()
	r.Platform = ubuntuDetector(t)
	r.HTTPClient = srv.Client()
	r.EUID = func() int { return 0 }
	r.RootDir = rootDir

	res, err := r.Restore(context.Background(), w.opts("base"))
	require.NoError(t, err)
	require.Equal(t, 3, res.Packages)
	require.Len(t, res.Sources, 3)

	// Sources MUST run before packages for every manager.
	idxTap := slices.Index(w.runner.Ran, "brew tap hashicorp/tap")
	idxBrewInstall := slices.Index(w.runner.Ran, "brew install terraform")
	require.Greater(t, idxBrewInstall, idxTap, "brew tap must precede brew install: %v", w.runner.Ran)

	idxAptUpdate := slices.Index(w.runner.Ran, "apt-get update")
	idxAptInstall := slices.Index(w.runner.Ran, "apt-get install -y docker-ce")
	require.Greater(t, idxAptInstall, idxAptUpdate, "apt-get update must precede apt-get install: %v", w.runner.Ran)

	idxRemoteAdd := slices.Index(w.runner.Ran, "flatpak remote-add --if-not-exists --user flathub https://dl.flathub.org/repo/flathub.flatpakrepo")
	idxFlatpakInstall := slices.Index(w.runner.Ran, "flatpak install -y --user flathub org.gimp.GIMP")
	require.Greater(t, idxFlatpakInstall, idxRemoteAdd, "flatpak remote-add must precede flatpak install: %v", w.runner.Ran)

	require.FileExists(t, filepath.Join(rootDir, "etc/apt/sources.list.d/docker.sources"))
	require.FileExists(t, filepath.Join(rootDir, "etc/apt/keyrings/docker.asc"))
}

func TestRestoreSkipsUnsupportedOSManagersGracefully(t *testing.T) {
	t.Parallel()
	w := newWorkspace(t)
	w.manifest(`
version: 2
repositories:
  apt:
    - name: docker
      uri: https://download.docker.com/linux/ubuntu
      suites: ["{codename}"]
      components: [stable]
  brew:
    - tap: hashicorp/tap
packages:
  apt: [docker-ce]
  brew: [terraform]
profiles:
  shared:
    packages: [apt, brew]
`)
	// macOS host: only brew is installed.
	w.runner.Path["brew"] = true
	w.runner.Fail["brew list --versions terraform"] = errors.New("not installed")

	r := w.restorer()
	r.Platform = &platform.Detector{GOOS: "darwin", GOARCH: "arm64"}
	r.EUID = func() int { return 1000 }
	r.RootDir = t.TempDir()

	res, err := r.Restore(context.Background(), w.opts("shared"))
	require.NoError(t, err)
	require.Equal(t, 1, res.Packages, "only brew package should be installed on macOS")
	require.True(t, w.runner.ran("brew tap hashicorp/tap"))
	require.True(t, w.runner.ran("brew install terraform"))
	require.False(t, w.runner.ran("apt-get update"))
}

func TestDryRunReportsSourcesAndPackagesWithZeroMutations(t *testing.T) {
	t.Parallel()
	w := newWorkspace(t)
	w.writeRepo("assets/zshrc", "export EDITOR=vim\n")
	w.manifest(fmt.Sprintf(`
version: 2
assets:
  - id: zshrc
    type: copy
    source: assets/zshrc
    target: %s
repositories:
  apt:
    - name: docker
      uri: https://download.docker.com/linux/{distro}
      suites: ["{codename}"]
      components: [stable]
      key_url: https://download.docker.com/linux/{distro}/gpg
  brew:
    - tap: hashicorp/tap
packages:
  apt: [git, docker-ce]
  brew: [terraform]
profiles:
  base:
    assets: [zshrc]
    packages: [apt, brew]
`, w.target(".zshrc")))

	w.runner.Path["apt-get"] = true
	w.runner.Path["dpkg"] = true
	w.runner.Path["brew"] = true
	// git is installed (dpkg -s returns status line); docker-ce and terraform are missing.
	w.runner.Fail["dpkg -s git"] = errors.New("not installed")
	w.runner.Fail["dpkg -s docker-ce"] = errors.New("not installed")
	w.runner.Fail["brew list --versions terraform"] = errors.New("not installed")

	rootDir := t.TempDir()
	r := w.restorer()
	r.Platform = ubuntuDetector(t)
	r.EUID = func() int { return 0 }
	r.RootDir = rootDir

	opts := w.opts("base")
	opts.DryRun = true
	res, err := r.Restore(context.Background(), opts)
	require.NoError(t, err)
	require.True(t, res.DryRun)
	require.Len(t, res.Sources, 2)
	require.False(t, res.Sources[0].Present)
	require.False(t, res.Sources[1].Present)
	require.Len(t, res.PackagePlans, 2)
	require.Equal(t, 3, res.Packages, "dry-run reports 3 packages would be installed")

	// Zero mutations anywhere.
	require.NoFileExists(t, w.target(".zshrc"))
	require.NoFileExists(t, lockfile.PathFor(opts.ManifestPath))
	require.NoFileExists(t, w.cfg.JournalPath(res.TxID))
	require.NoFileExists(t, w.cfg.PackageCache)
	require.NoFileExists(t, filepath.Join(rootDir, "etc/apt/sources.list.d/docker.sources"))
	require.False(t, w.runner.ran("apt-get update"))
	require.False(t, w.runner.ran("brew tap hashicorp/tap"))
}

func TestRollbackPreservesFilesAndReportsExternalSourceChanges(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("KEY"))
	}))
	defer srv.Close()

	w := newWorkspace(t)
	w.writeRepo("assets/conf", "new config\n")
	require.NoError(t, os.WriteFile(w.target("conf"), []byte("original config\n"), 0o644))
	w.manifest(fmt.Sprintf(`
version: 2
assets:
  - id: conf
    type: copy
    source: assets/conf
    target: %s
    conflict_strategy: overwrite
repositories:
  apt:
    - name: docker
      uri: %s/linux/{distro}
      suites: ["{codename}"]
      components: [stable]
      key_url: %s/gpg
packages:
  apt: [docker-ce]
profiles:
  base:
    assets: [conf]
    packages: [apt]
`, w.target("conf"), srv.URL, srv.URL))

	w.runner.Path["apt-get"] = true
	w.runner.Path["dpkg"] = true
	w.runner.Fail["dpkg -s docker-ce"] = errors.New("not installed")
	w.runner.Fail["apt-get install -y docker-ce"] = errors.New("package broken")

	r := w.restorer()
	r.Platform = ubuntuDetector(t)
	r.HTTPClient = srv.Client()
	r.EUID = func() int { return 0 }
	r.RootDir = t.TempDir()

	_, err := r.Restore(context.Background(), w.opts("base"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "rolled back")
	require.Contains(t, err.Error(), "external package repository changes were already applied and were NOT reversed")
	require.Contains(t, err.Error(), "/etc/apt/sources.list.d/docker.sources")

	// Managed file MUST be rolled back to its original content.
	got, readErr := os.ReadFile(w.target("conf"))
	require.NoError(t, readErr)
	require.Equal(t, "original config\n", string(got))
}

func TestDryRunPreviewCoversSkippedOSDockerAndNode(t *testing.T) {
	t.Parallel()
	w := newWorkspace(t)
	w.manifest(`
version: 2
repositories:
  apt:
    - name: docker
      uri: https://download.docker.com/linux/ubuntu
      suites: ["{codename}"]
      components: [stable]
packages:
  apt: [docker-ce]
  docker:
    images: ["redis:7"]
  node:
    version: "20"
profiles:
  shared:
    packages: [apt, docker, node]
`)
	w.runner.Path["docker"] = true
	w.runner.Fail["docker image inspect redis:7"] = errors.New("missing")

	r := w.restorer()
	r.Platform = &platform.Detector{GOOS: "darwin", GOARCH: "arm64"}
	r.RootDir = t.TempDir()

	opts := w.opts("shared")
	opts.DryRun = true
	res, err := r.Restore(context.Background(), opts)
	require.NoError(t, err)
	require.Len(t, res.Sources, 1)
	require.True(t, res.Sources[0].Skipped)
	require.Len(t, res.PackagePlans, 2)
	require.True(t, res.PackagePlans[0].Skipped)
	require.Equal(t, "docker", res.PackagePlans[1].Group)
	require.Equal(t, []string{"redis:7"}, res.PackagePlans[1].ToInstall)
}
