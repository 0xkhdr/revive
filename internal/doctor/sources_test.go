package doctor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xkhdr/revive/internal/platform"
)

type doctorRunner struct {
	available map[string]bool
	out       map[string]string
}

func (r *doctorRunner) Run(_ context.Context, cmd []string) ([]byte, error) {
	return []byte(r.out[strings.Join(cmd, " ")]), nil
}

func (r *doctorRunner) LookPath(name string) (string, bool) {
	if r.available[name] {
		return "/usr/bin/" + name, true
	}
	return "", false
}

func TestDoctorPackageSourcesChecks(t *testing.T) {
	t.Parallel()

	t.Run("missing sources reported as warnings without mutating", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		osRelease := filepath.Join(t.TempDir(), "os-release")
		require.NoError(t, os.WriteFile(osRelease, []byte("ID=ubuntu\nVERSION_CODENAME=noble\n"), 0o644))
		f.d.Platform = &platform.Detector{
			GOOS:      "linux",
			GOARCH:    "amd64",
			OSRelease: osRelease,
			LookPath:  func(name string) (string, error) { return "/usr/bin/" + name, nil },
		}
		f.d.RootDir = t.TempDir()
		f.d.Runner = &doctorRunner{
			available: map[string]bool{"apt-get": true, "dpkg": true, "flatpak": true, "brew": true, "dnf": true},
			out: map[string]string{
				"dpkg --print-architecture": "amd64\n",
			},
		}

		f.write("manifest.lock", `{"entries":{},"rendered_checksums":{}}`)
		f.write("manifest.yaml", `
version: 2
repositories:
  apt:
    - name: docker
      uri: https://download.docker.com/linux/{distro}
      suites: ["{codename}"]
      components: [stable]
      key_url: https://download.docker.com/linux/{distro}/gpg
  flatpak:
    - name: flathub
      url: https://dl.flathub.org/repo/flathub.flatpakrepo
  brew:
    - tap: hashicorp/tap
  dnf:
    - name: ghostty
      copr: pgdev/ghostty
packages:
  apt: [docker-ce]
  flatpak: [undeclared:org.example.App]
  brew: [terraform]
  dnf: [ghostty]
profiles:
  base:
    packages: [apt, flatpak, brew, dnf]
`)

		report := f.d.Run()
		require.True(t, report.Healthy, "missing host sources are warnings, not critical blockers")
		srcIssues := issues(report, CategoryPackageSource)
		require.Len(t, srcIssues, 5, "expected 4 missing sources + 1 undeclared flatpak remote: %v", srcIssues)
		joined := strings.Join(srcIssues, "\n")
		require.Contains(t, joined, `apt source "docker"`)
		require.Contains(t, joined, `flatpak source "flathub"`)
		require.Contains(t, joined, `brew source "hashicorp/tap"`)
		require.Contains(t, joined, `dnf source "ghostty"`)
		require.Contains(t, joined, `references remote "undeclared"`)
	})

	t.Run("configured sources produce no package_source issues", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		osRelease := filepath.Join(t.TempDir(), "os-release")
		require.NoError(t, os.WriteFile(osRelease, []byte("ID=ubuntu\nVERSION_CODENAME=noble\n"), 0o644))
		rootDir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(rootDir, "etc/apt/sources.list.d"), 0o755))
		require.NoError(t, os.MkdirAll(filepath.Join(rootDir, "etc/apt/keyrings"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(rootDir, "etc/apt/keyrings/docker.asc"), []byte("KEY"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(rootDir, "etc/apt/sources.list.d/docker.sources"), []byte(
			"Types: deb\nURIs: https://download.docker.com/linux/ubuntu\nSuites: noble\nComponents: stable\nSigned-By: /etc/apt/keyrings/docker.asc\n"), 0o644))

		f.d.Platform = &platform.Detector{
			GOOS:      "linux",
			GOARCH:    "amd64",
			OSRelease: osRelease,
			LookPath:  func(name string) (string, error) { return "/usr/bin/" + name, nil },
		}
		f.d.RootDir = rootDir
		f.d.Runner = &doctorRunner{
			available: map[string]bool{"apt-get": true, "dpkg": true, "flatpak": true, "brew": true},
			out: map[string]string{
				"dpkg --print-architecture":                 "amd64\n",
				"flatpak remotes --user --columns=name,url": "flathub\thttps://dl.flathub.org/repo/\n",
				"brew tap": "hashicorp/tap\n",
			},
		}

		f.write("manifest.lock", `{"entries":{},"rendered_checksums":{}}`)
		f.write("manifest.yaml", `
version: 2
repositories:
  apt:
    - name: docker
      uri: https://download.docker.com/linux/{distro}
      suites: ["{codename}"]
      components: [stable]
      key_url: https://download.docker.com/linux/{distro}/gpg
  flatpak:
    - name: flathub
      url: https://dl.flathub.org/repo/flathub.flatpakrepo
  brew:
    - tap: hashicorp/tap
packages:
  apt: [docker-ce]
  flatpak: [flathub:org.gimp.GIMP]
  brew: [terraform]
profiles:
  base:
    packages: [apt, flatpak, brew]
`)

		report := f.d.Run()
		require.True(t, report.Healthy)
		require.Empty(t, issues(report, CategoryPackageSource), "%v", report.Issues)
	})

	t.Run("linux repos on macOS are informational only", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.d.Platform = &platform.Detector{
			GOOS:     "darwin",
			LookPath: func(name string) (string, error) { return "", os.ErrNotExist },
		}
		f.write("manifest.lock", `{"entries":{},"rendered_checksums":{}}`)
		f.write("manifest.yaml", `
version: 2
repositories:
  apt:
    - name: docker
      uri: https://download.docker.com/linux/ubuntu
      suites: ["{codename}"]
      components: [stable]
packages:
  apt: [docker-ce]
profiles:
  base:
    packages: [apt]
`)
		report := f.d.Run()
		require.True(t, report.Healthy)
		require.Equal(t, Info, severityOf(report, CategoryPackageSource))
	})

	t.Run("invalid repository schema fails doctor critically", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.write("manifest.yaml", `
version: 2
repositories:
  apt:
    - name: bad
      uri: http://insecure.example.com
      suites: [noble]
      components: [main]
profiles:
  base:
    packages: [apt]
`)
		report := f.d.Run()
		require.False(t, report.Healthy)
		require.Equal(t, Critical, severityOf(report, CategoryManifest))
	})
}
