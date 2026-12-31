package providers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xkhdr/revive/internal/manifest"
	"github.com/0xkhdr/revive/internal/platform"
)

func linuxUbuntuPlatform(t *testing.T) *platform.Detector {
	t.Helper()
	osRelease := filepath.Join(t.TempDir(), "os-release")
	require.NoError(t, os.WriteFile(osRelease, []byte(
		"ID=ubuntu\nVERSION_ID=\"24.04\"\nVERSION_CODENAME=noble\n"), 0o644))
	return &platform.Detector{
		GOOS:      "linux",
		GOARCH:    "amd64",
		OSRelease: osRelease,
	}
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// ---------- APT tests ----------

func TestAptEnsureSourcesAddsReposWithSingleUpdateAndIsIdempotent(t *testing.T) {
	t.Parallel()
	keyBody := []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----\nFAKEKEYDATA\n-----END PGP PUBLIC KEY BLOCK-----\n")
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(keyBody)
	}))
	defer srv.Close()

	runner := newFakeRunner("apt-get", "dpkg")
	runner.Out["dpkg --print-architecture"] = "amd64\n"
	rootDir := t.TempDir()
	d, _ := testDeps(runner, filepath.Join(t.TempDir(), "cache.json"))
	d.Platform = linuxUbuntuPlatform(t)
	d.HTTPClient = srv.Client()
	d.EUID = func() int { return 0 }
	d.RootDir = rootDir

	repos := manifest.Repositories{
		Apt: []manifest.AptRepository{
			{
				Name:          "docker",
				URI:           srv.URL + "/linux/{distro}",
				Suites:        []string{"{codename}"},
				Components:    []string{"stable"},
				Architectures: []string{"{arch}"},
				KeyURL:        srv.URL + "/linux/{distro}/gpg",
				Keyring:       "/etc/apt/keyrings/docker.asc",
				KeySHA256:     sha256Hex(keyBody),
			},
			{
				Name:       "vscode",
				URI:        srv.URL + "/vscode",
				Suites:     []string{"stable"},
				Components: []string{"main"},
				KeyURL:     srv.URL + "/vscode/gpg",
				Keyring:    "/etc/apt/keyrings/vscode.asc",
			},
		},
	}

	sp := NewApt(d).(SourceProvider)
	rep, err := sp.EnsureSources(context.Background(), repos, SourceOptions{})
	require.NoError(t, err)
	require.Len(t, rep.Statuses, 2)
	require.True(t, rep.Statuses[0].Changed)
	require.True(t, rep.Statuses[1].Changed)
	require.Equal(t, int32(2), hits.Load(), "fetched both keys once")

	// Verify DEB822 .sources content and keyring on disk.
	gotSources, err := os.ReadFile(filepath.Join(rootDir, "etc/apt/sources.list.d/docker.sources"))
	require.NoError(t, err)
	require.Equal(t,
		"Types: deb\nURIs: "+srv.URL+"/linux/ubuntu\nSuites: noble\nComponents: stable\nArchitectures: amd64\nSigned-By: /etc/apt/keyrings/docker.asc\n",
		string(gotSources))

	gotKey, err := os.ReadFile(filepath.Join(rootDir, "etc/apt/keyrings/docker.asc"))
	require.NoError(t, err)
	require.Equal(t, keyBody, gotKey)

	// Single apt-get update across both added repos.
	updates := 0
	for _, cmd := range runner.commands() {
		if cmd == "apt-get update" {
			updates++
		}
	}
	require.Equal(t, 1, updates, "must run apt-get update exactly once when repos change: %v", runner.commands())

	// Second run is a complete no-op: zero HTTP requests, zero apt-get update.
	hits.Store(0)
	runner.Ran = nil
	rep2, err := sp.EnsureSources(context.Background(), repos, SourceOptions{})
	require.NoError(t, err)
	require.Empty(t, rep2.Changes)
	require.True(t, rep2.Statuses[0].Present)
	require.True(t, rep2.Statuses[1].Present)
	require.Equal(t, int32(0), hits.Load(), "idempotent run must not re-fetch keys")
	require.False(t, runner.ran("apt-get update"), "idempotent run must not run apt-get update")
}

func TestAptDryRunDoesNotMutateOrFetch(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	runner := newFakeRunner("apt-get", "dpkg")
	runner.Out["dpkg --print-architecture"] = "amd64\n"
	rootDir := t.TempDir()
	d, _ := testDeps(runner, filepath.Join(t.TempDir(), "cache.json"))
	d.Platform = linuxUbuntuPlatform(t)
	d.HTTPClient = srv.Client()
	d.EUID = func() int { return 0 }
	d.RootDir = rootDir

	repos := manifest.Repositories{
		Apt: []manifest.AptRepository{{
			Name:       "docker",
			URI:        srv.URL + "/docker",
			Suites:     []string{"{codename}"},
			Components: []string{"stable"},
			KeyURL:     srv.URL + "/gpg",
			Keyring:    "/etc/apt/keyrings/docker.asc",
		}},
	}

	sp := NewApt(d).(SourceProvider)
	rep, err := sp.EnsureSources(context.Background(), repos, SourceOptions{DryRun: true})
	require.NoError(t, err)
	require.Len(t, rep.Statuses, 1)
	require.False(t, rep.Statuses[0].Present)
	require.False(t, rep.Statuses[0].Changed)
	require.Empty(t, rep.Changes)
	require.Equal(t, int32(0), hits.Load(), "dry-run must not fetch over HTTP")
	require.NoFileExists(t, filepath.Join(rootDir, "etc/apt/sources.list.d/docker.sources"))
	require.False(t, runner.ran("apt-get update"))
}

func TestAptChecksumAndFingerprintAndHTTPSGuards(t *testing.T) {
	t.Parallel()
	keyBody := []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----\nTESTKEY\n-----END PGP PUBLIC KEY BLOCK-----\n")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect-http":
			http.Redirect(w, r, "http://127.0.0.1/downgrade", http.StatusFound)
		default:
			_, _ = w.Write(keyBody)
		}
	}))
	t.Cleanup(srv.Close)

	t.Run("checksum mismatch refuses write", func(t *testing.T) {
		t.Parallel()
		runner := newFakeRunner("apt-get", "dpkg")
		rootDir := t.TempDir()
		d, _ := testDeps(runner, filepath.Join(t.TempDir(), "cache.json"))
		d.Platform = linuxUbuntuPlatform(t)
		d.HTTPClient = srv.Client()
		d.EUID = func() int { return 0 }
		d.RootDir = rootDir

		repos := manifest.Repositories{
			Apt: []manifest.AptRepository{{
				Name:       "docker",
				URI:        srv.URL + "/apt",
				Suites:     []string{"noble"},
				Components: []string{"stable"},
				KeyURL:     srv.URL + "/gpg",
				Keyring:    "/etc/apt/keyrings/docker.asc",
				KeySHA256:  strings.Repeat("0", 64),
			}},
		}
		_, err := NewApt(d).(SourceProvider).EnsureSources(context.Background(), repos, SourceOptions{})
		require.ErrorIs(t, err, ErrProvider)
		require.Contains(t, err.Error(), "SHA-256 mismatch")
		require.NoFileExists(t, filepath.Join(rootDir, "etc/apt/keyrings/docker.asc"))
	})

	t.Run("http redirect downgrade refused", func(t *testing.T) {
		t.Parallel()
		runner := newFakeRunner("apt-get", "dpkg")
		d, _ := testDeps(runner, filepath.Join(t.TempDir(), "cache.json"))
		d.Platform = linuxUbuntuPlatform(t)
		client := *srv.Client()
		client.CheckRedirect = defaultHTTPSClient().CheckRedirect
		d.HTTPClient = &client
		d.EUID = func() int { return 0 }
		d.RootDir = t.TempDir()

		repos := manifest.Repositories{
			Apt: []manifest.AptRepository{{
				Name:       "docker",
				URI:        srv.URL + "/apt",
				Suites:     []string{"noble"},
				Components: []string{"stable"},
				KeyURL:     srv.URL + "/redirect-http",
				Keyring:    "/etc/apt/keyrings/docker.asc",
			}},
		}
		_, err := NewApt(d).(SourceProvider).EnsureSources(context.Background(), repos, SourceOptions{})
		require.ErrorIs(t, err, ErrProvider)
		require.Contains(t, err.Error(), "non-HTTPS")
	})

	t.Run("gpg fingerprint verified and dearmored .gpg supported", func(t *testing.T) {
		t.Parallel()
		const fpr = "9DC858229FC7DD38854AE2D88D81803C0EBFCD88"
		customRunner := &scriptRunner{
			available: map[string]bool{"apt-get": true, "dpkg": true, "gpg": true},
			fn: func(cmd []string) ([]byte, error) {
				if cmd[0] == "gpg" && len(cmd) >= 4 && cmd[2] == "--show-keys" {
					return []byte("pub:-:4096:1:8D81803C0EBFCD88:::\nfpr:::::::::" + fpr + ":\n"), nil
				}
				if cmd[0] == "gpg" && len(cmd) >= 6 && cmd[3] == "--dearmor" {
					outPath := cmd[5]
					return nil, os.WriteFile(outPath, []byte("BINARY-GPG-KEY"), 0o600)
				}
				return nil, nil
			},
		}
		rootDir := t.TempDir()
		d := Deps{
			Runner:     customRunner,
			Platform:   linuxUbuntuPlatform(t),
			HTTPClient: srv.Client(),
			EUID:       func() int { return 0 },
			RootDir:    rootDir,
		}
		repos := manifest.Repositories{
			Apt: []manifest.AptRepository{{
				Name:           "docker",
				URI:            srv.URL + "/apt",
				Suites:         []string{"noble"},
				Components:     []string{"stable"},
				KeyURL:         srv.URL + "/gpg",
				Keyring:        "/etc/apt/keyrings/docker.gpg",
				KeyFingerprint: fpr,
			}},
		}
		_, err := NewApt(d).(SourceProvider).EnsureSources(context.Background(), repos, SourceOptions{})
		require.NoError(t, err)
		raw, err := os.ReadFile(filepath.Join(rootDir, "etc/apt/keyrings/docker.gpg"))
		require.NoError(t, err)
		require.Equal(t, []byte("BINARY-GPG-KEY"), raw)
	})
}

func TestAptElevationAndHeadlessMode(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("KEY"))
	}))
	t.Cleanup(srv.Close)

	repos := manifest.Repositories{
		Apt: []manifest.AptRepository{{
			Name:       "docker",
			URI:        srv.URL + "/apt",
			Suites:     []string{"noble"},
			Components: []string{"stable"},
			KeyURL:     srv.URL + "/gpg",
			Keyring:    "/etc/apt/keyrings/docker.asc",
		}},
	}

	t.Run("headless fails fast when sudo -n unavailable", func(t *testing.T) {
		t.Parallel()
		runner := newFakeRunner("apt-get", "dpkg", "sudo")
		runner.Fail["sudo -n true"] = errors.New("sudo: a password is required")
		d, slept := testDeps(runner, filepath.Join(t.TempDir(), "cache.json"))
		d.Platform = linuxUbuntuPlatform(t)
		d.HTTPClient = srv.Client()
		d.EUID = func() int { return 1000 }
		d.RootDir = t.TempDir()

		_, err := NewApt(d).(SourceProvider).EnsureSources(context.Background(), repos, SourceOptions{Headless: true})
		require.ErrorIs(t, err, ErrElevationRequired)
		require.Contains(t, err.Error(), "--headless")
		require.Empty(t, *slept, "elevation error must fail fast without retry backoff")
	})

	t.Run("headless uses sudo -n when passwordless sudo works", func(t *testing.T) {
		t.Parallel()
		runner := newFakeRunner("apt-get", "dpkg", "sudo")
		d, _ := testDeps(runner, filepath.Join(t.TempDir(), "cache.json"))
		d.Platform = linuxUbuntuPlatform(t)
		d.HTTPClient = srv.Client()
		d.EUID = func() int { return 1000 }
		d.RootDir = t.TempDir()

		_, err := NewApt(d).(SourceProvider).EnsureSources(context.Background(), repos, SourceOptions{Headless: true})
		require.NoError(t, err)
		require.True(t, runner.ran("sudo -n true"))
		require.True(t, runner.ran("sudo -n apt-get update"))
		var sawInstall bool
		for _, cmd := range runner.commands() {
			if strings.HasPrefix(cmd, "sudo -n install -m 0644 ") {
				sawInstall = true
			}
		}
		require.True(t, sawInstall, "expected sudo -n install command in %v", runner.commands())
	})

	t.Run("missing sudo returns ErrElevationRequired", func(t *testing.T) {
		t.Parallel()
		runner := newFakeRunner("apt-get", "dpkg")
		d, _ := testDeps(runner, filepath.Join(t.TempDir(), "cache.json"))
		d.Platform = linuxUbuntuPlatform(t)
		d.HTTPClient = srv.Client()
		d.EUID = func() int { return 1000 }
		d.RootDir = t.TempDir()

		_, err := NewApt(d).(SourceProvider).EnsureSources(context.Background(), repos, SourceOptions{})
		require.ErrorIs(t, err, ErrElevationRequired)
	})
}

// ---------- Flatpak tests ----------

func TestFlatpakRemotesAndPerPackageSelection(t *testing.T) {
	t.Parallel()
	runner := newFakeRunner("flatpak")
	runner.Out["flatpak remotes --user --columns=name,url"] = "existing\thttps://existing.example/\n"
	runner.Fail["flatpak info --user org.gimp.GIMP"] = errors.New("not installed")
	runner.Fail["flatpak info --system org.example.Work"] = errors.New("not installed")
	d, _ := testDeps(runner, filepath.Join(t.TempDir(), "cache.json"))
	d.Platform = linuxUbuntuPlatform(t)
	d.EUID = func() int { return 0 }

	repos := manifest.Repositories{
		Flatpak: []manifest.FlatpakRemote{
			{Name: "existing", URL: "https://existing.example/repo.flatpakrepo", Scope: "user"},
			{Name: "flathub", URL: "https://dl.flathub.org/repo/flathub.flatpakrepo", Scope: "user", Default: true},
			{Name: "corp", URL: "https://flatpak.corp.example/corp.flatpakrepo", Scope: "system"},
		},
	}

	fp := NewFlatpak(d).(SourceProvider)
	// Dry-run sees existing as present and flathub/corp as missing, mutating nothing.
	dry, err := fp.EnsureSources(context.Background(), repos, SourceOptions{DryRun: true})
	require.NoError(t, err)
	require.True(t, dry.Statuses[0].Present)
	require.False(t, dry.Statuses[1].Present)
	require.False(t, dry.Statuses[2].Present)
	require.False(t, runner.ran("flatpak remote-add --if-not-exists --user flathub https://dl.flathub.org/repo/flathub.flatpakrepo"))

	// Real ensure adds only missing remotes.
	rep, err := fp.EnsureSources(context.Background(), repos, SourceOptions{})
	require.NoError(t, err)
	require.Len(t, rep.Changes, 2)
	require.True(t, runner.ran("flatpak remote-add --if-not-exists --user flathub https://dl.flathub.org/repo/flathub.flatpakrepo"))
	require.True(t, runner.ran("flatpak remote-add --if-not-exists --system corp https://flatpak.corp.example/corp.flatpakrepo"))

	// Per-package remote selection + default remote scope during Install.
	err = fp.Install(context.Background(),
		[]string{"org.gimp.GIMP", "corp:org.example.Work"},
		InstallOptions{UseCache: true, Repositories: repos})
	require.NoError(t, err)
	require.True(t, runner.ran("flatpak install -y --user flathub org.gimp.GIMP"), "%v", runner.commands())
	require.True(t, runner.ran("flatpak install -y --system corp org.example.Work"), "%v", runner.commands())
}

func TestFlatpakSystemRemoteHeadlessFailure(t *testing.T) {
	t.Parallel()
	runner := newFakeRunner("flatpak", "sudo")
	runner.Fail["sudo -n true"] = errors.New("password required")
	d, _ := testDeps(runner, filepath.Join(t.TempDir(), "cache.json"))
	d.Platform = linuxUbuntuPlatform(t)
	d.EUID = func() int { return 1000 }

	repos := manifest.Repositories{
		Flatpak: []manifest.FlatpakRemote{
			{Name: "flathub", URL: "https://dl.flathub.org/repo/flathub.flatpakrepo", Scope: "system"},
		},
	}
	_, err := NewFlatpak(d).(SourceProvider).EnsureSources(context.Background(), repos, SourceOptions{Headless: true})
	require.ErrorIs(t, err, ErrElevationRequired)
}

// ---------- Brew tests ----------

func TestBrewTapsEnsureIdempotentAndDryRun(t *testing.T) {
	t.Parallel()
	runner := newFakeRunner("brew")
	runner.Out["brew tap"] = "homebrew/core\nhomebrew/cask-fonts\n"
	d, _ := testDeps(runner, filepath.Join(t.TempDir(), "cache.json"))
	d.Platform = &platform.Detector{GOOS: "darwin"}
	d.EUID = func() int { return 1000 }

	repos := manifest.Repositories{
		Brew: []manifest.BrewTap{
			{Tap: "Homebrew/Cask-Fonts"}, // case-insensitive match
			{Tap: "hashicorp/tap"},
			{Tap: "custom/tools", URL: "https://github.com/custom/homebrew-tools"},
		},
	}

	bp := NewBrew(d).(SourceProvider)
	dry, err := bp.EnsureSources(context.Background(), repos, SourceOptions{DryRun: true})
	require.NoError(t, err)
	require.True(t, dry.Statuses[0].Present)
	require.False(t, dry.Statuses[1].Present)
	require.False(t, dry.Statuses[2].Present)
	require.False(t, runner.ran("brew tap hashicorp/tap"))

	rep, err := bp.EnsureSources(context.Background(), repos, SourceOptions{})
	require.NoError(t, err)
	require.Len(t, rep.Changes, 2)
	require.False(t, runner.ran("brew tap Homebrew/Cask-Fonts"))
	require.True(t, runner.ran("brew tap hashicorp/tap"))
	require.True(t, runner.ran("brew tap custom/tools https://github.com/custom/homebrew-tools"))
	for _, cmd := range runner.commands() {
		require.False(t, strings.HasPrefix(cmd, "sudo"), "brew must never invoke sudo")
	}
}

// ---------- DNF tests ----------

func TestDnfEnsureRepoURLAndCopr(t *testing.T) {
	t.Parallel()
	repoContent := []byte("[docker-ce-stable]\nname=Docker CE\nbaseurl=https://download.docker.com/linux/fedora/41/x86_64/stable\nenabled=1\n")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(repoContent)
	}))
	defer srv.Close()

	runner := newFakeRunner("dnf")
	runner.Out["dnf repolist --all --quiet"] = "repo id  repo name\ncopr:copr.fedorainfracloud.org:group_myorg:existing  Existing\n"
	rootDir := t.TempDir()
	d, _ := testDeps(runner, filepath.Join(t.TempDir(), "cache.json"))
	d.Platform = &platform.Detector{GOOS: "linux", GOARCH: "amd64"}
	d.HTTPClient = srv.Client()
	d.EUID = func() int { return 0 }
	d.RootDir = rootDir

	repos := manifest.Repositories{
		Dnf: []manifest.DnfRepository{
			{Name: "docker-ce", RepoURL: srv.URL + "/docker-ce.repo", RepoSHA256: sha256Hex(repoContent)},
			{Name: "existing-copr", Copr: "@myorg/existing"},
			{Name: "ghostty", Copr: "pgdev/ghostty"},
		},
	}

	dp := NewDnf(d).(SourceProvider)
	rep, err := dp.EnsureSources(context.Background(), repos, SourceOptions{})
	require.NoError(t, err)
	require.Len(t, rep.Changes, 2)
	require.True(t, rep.Statuses[1].Present, "group COPR must match existing repolist entry")
	require.True(t, runner.ran("dnf copr enable -y pgdev/ghostty"))
	require.False(t, runner.ran("dnf copr enable -y @myorg/existing"))

	got, err := os.ReadFile(filepath.Join(rootDir, "etc/yum.repos.d/docker-ce.repo"))
	require.NoError(t, err)
	require.Equal(t, repoContent, got)

	// Second run: docker-ce.repo is now present on disk, so it is skipped.
	runner.Out["dnf repolist --all --quiet"] += "copr:copr.fedorainfracloud.org:pgdev:ghostty  Ghostty\n"
	runner.Ran = nil
	rep2, err := dp.EnsureSources(context.Background(), repos, SourceOptions{})
	require.NoError(t, err)
	require.Empty(t, rep2.Changes)
	require.False(t, runner.ran("dnf copr enable -y pgdev/ghostty"))

	// Dry-run and disabled repo coverage.
	disabled := false
	dryRepos := manifest.Repositories{
		Dnf: []manifest.DnfRepository{
			{Name: "fresh-url", RepoURL: srv.URL + "/fresh.repo"},
			{Name: "fresh-copr", Copr: "owner/proj"},
			{Name: "off", Copr: "owner/off", Enabled: &disabled},
		},
	}
	dryRep, err := dp.EnsureSources(context.Background(), dryRepos, SourceOptions{DryRun: true})
	require.NoError(t, err)
	require.Len(t, dryRep.Statuses, 3)
	require.False(t, dryRep.Statuses[0].Present)
	require.False(t, dryRep.Statuses[1].Present)
	require.True(t, dryRep.Statuses[2].Skipped)
	require.NoFileExists(t, filepath.Join(rootDir, "etc/yum.repos.d/fresh-url.repo"))

	// Checksum mismatch on on-disk .repo triggers drift detection in CheckSources.
	badSum := manifest.Repositories{
		Dnf: []manifest.DnfRepository{
			{Name: "docker-ce", RepoURL: srv.URL + "/docker-ce.repo", RepoSHA256: strings.Repeat("f", 64)},
		},
	}
	chk, err := dp.CheckSources(context.Background(), badSum)
	require.NoError(t, err)
	require.False(t, chk.Statuses[0].Present)
	require.Contains(t, chk.Statuses[0].Reason, "checksum mismatch")
}

func TestSourceProvidersUnavailableAndEdgeBranches(t *testing.T) {
	t.Parallel()
	empty := newFakeRunner()
	d, _ := testDeps(empty, filepath.Join(t.TempDir(), "cache.json"))
	d.Platform = &platform.Detector{GOOS: "darwin", GOARCH: "arm64"}
	d.RootDir = t.TempDir()

	// Unavailable managers skip gracefully during EnsureSources.
	aptRep, err := NewApt(d).(SourceProvider).EnsureSources(context.Background(), manifest.Repositories{
		Apt: []manifest.AptRepository{{Name: "docker", URI: "https://example.com", Suites: []string{"{codename}"}, Components: []string{"stable"}}},
	}, SourceOptions{})
	require.NoError(t, err)
	require.True(t, aptRep.Statuses[0].Skipped)

	// Dry-run on unavailable host with unresolvable template var skips cleanly.
	aptDry, err := NewApt(d).(SourceProvider).EnsureSources(context.Background(), manifest.Repositories{
		Apt: []manifest.AptRepository{{Name: "docker", URI: "https://example.com", Suites: []string{"{codename}"}, Components: []string{"stable"}}},
	}, SourceOptions{DryRun: true})
	require.NoError(t, err)
	require.True(t, aptDry.Statuses[0].Skipped)

	fpRep, err := NewFlatpak(d).(SourceProvider).EnsureSources(context.Background(), manifest.Repositories{
		Flatpak: []manifest.FlatpakRemote{{Name: "flathub", URL: "https://dl.flathub.org/repo/flathub.flatpakrepo"}},
	}, SourceOptions{})
	require.NoError(t, err)
	require.True(t, fpRep.Statuses[0].Skipped)

	brewRep, err := NewBrew(d).(SourceProvider).EnsureSources(context.Background(), manifest.Repositories{
		Brew: []manifest.BrewTap{{Tap: "hashicorp/tap"}},
	}, SourceOptions{})
	require.NoError(t, err)
	require.True(t, brewRep.Statuses[0].Skipped)

	dnfRep, err := NewDnf(d).(SourceProvider).EnsureSources(context.Background(), manifest.Repositories{
		Dnf: []manifest.DnfRepository{{Name: "x", Copr: "a/b"}},
	}, SourceOptions{})
	require.NoError(t, err)
	require.True(t, dnfRep.Statuses[0].Skipped)

	// Disabled APT repo on fresh host skips cleanly; missing pre-existing keyring fails clearly.
	linuxRunner := newFakeRunner("apt-get", "dpkg")
	dLinux, _ := testDeps(linuxRunner, filepath.Join(t.TempDir(), "cache.json"))
	dLinux.Platform = linuxUbuntuPlatform(t)
	dLinux.EUID = func() int { return 0 }
	dLinux.RootDir = t.TempDir()

	disabled := false
	disRep, err := NewApt(dLinux).(SourceProvider).EnsureSources(context.Background(), manifest.Repositories{
		Apt: []manifest.AptRepository{{Name: "off", URI: "https://example.com", Suites: []string{"noble"}, Components: []string{"main"}, Enabled: &disabled}},
	}, SourceOptions{})
	require.NoError(t, err)
	require.True(t, disRep.Statuses[0].Skipped)

	_, err = NewApt(dLinux).(SourceProvider).EnsureSources(context.Background(), manifest.Repositories{
		Apt: []manifest.AptRepository{{Name: "localkey", URI: "https://example.com", Suites: []string{"noble"}, Components: []string{"main"}, Keyring: "/etc/apt/keyrings/missing.asc"}},
	}, SourceOptions{})
	require.ErrorIs(t, err, ErrProvider)
	require.Contains(t, err.Error(), "does not exist")

	// Flatpak resolvePackageSpec across single, multi-same-scope, multi-mixed-scope, and unknown remote.
	fp := NewFlatpak(dLinux).(*flatpakProvider)
	sc, rem, ref := fp.resolvePackageSpec("org.app.One", []manifest.FlatpakRemote{{Name: "flathub", Scope: "user"}})
	require.Equal(t, []string{"user", "flathub", "org.app.One"}, []string{sc, rem, ref})
	sc, rem, ref = fp.resolvePackageSpec("org.app.One", []manifest.FlatpakRemote{
		{Name: "a", Scope: "user"}, {Name: "b", Scope: "user"},
	})
	require.Equal(t, []string{"user", "", "org.app.One"}, []string{sc, rem, ref})
	sc, rem, ref = fp.resolvePackageSpec("org.app.One", []manifest.FlatpakRemote{
		{Name: "a", Scope: "user"}, {Name: "b", Scope: "system"},
	})
	require.Equal(t, []string{"", "", "org.app.One"}, []string{sc, rem, ref})
	sc, rem, ref = fp.resolvePackageSpec("other:org.app.One", []manifest.FlatpakRemote{{Name: "flathub", Scope: "user"}})
	require.Equal(t, []string{"", "other", "org.app.One"}, []string{sc, rem, ref})

	// GPG fingerprint mismatch and missing gpg error branches.
	require.ErrorIs(t, verifyGPGFingerprint(context.Background(), newFakeRunner(), []byte("k"), "9DC858229FC7DD38854AE2D88D81803C0EBFCD88"), ErrProvider)
	_, err = dearmorGPGKey(context.Background(), newFakeRunner(), []byte("k"))
	require.ErrorIs(t, err, ErrProvider)

	mismatchRunner := &scriptRunner{
		available: map[string]bool{"gpg": true},
		fn: func([]string) ([]byte, error) {
			return []byte("fpr:::::::::0000000000000000000000000000000000000000:\n"), nil
		},
	}
	err = verifyGPGFingerprint(context.Background(), mismatchRunner, []byte("k"), "9DC858229FC7DD38854AE2D88D81803C0EBFCD88")
	require.ErrorIs(t, err, ErrProvider)
	require.Contains(t, err.Error(), "does not match expected fingerprint")

	// fetchHTTPS rejects non-HTTPS, non-200, and empty responses.
	badSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/404" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(badSrv.Close)
	_, err = fetchHTTPS(context.Background(), badSrv.Client(), "http://example.com/key", "")
	require.ErrorIs(t, err, ErrProvider)
	_, err = fetchHTTPS(context.Background(), badSrv.Client(), badSrv.URL+"/404", "")
	require.ErrorIs(t, err, ErrProvider)
	_, err = fetchHTTPS(context.Background(), badSrv.Client(), badSrv.URL+"/empty", "")
	require.ErrorIs(t, err, ErrProvider)
}

// scriptRunner lets a test inspect dynamic arguments (such as temp paths passed to gpg).
type scriptRunner struct {
	available map[string]bool
	fn        func(cmd []string) ([]byte, error)
}

func (s *scriptRunner) Run(_ context.Context, cmd []string) ([]byte, error) {
	return s.fn(cmd)
}

func (s *scriptRunner) LookPath(name string) (string, bool) {
	if s.available[name] {
		return "/usr/bin/" + name, true
	}
	return "", false
}
