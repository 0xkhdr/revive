// Package providers adapts each package manager to one uniform interface. Step 10 of the
// restore engine walks the providers with non-empty lists, in a fixed order.
package providers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/0xkhdr/revive/internal/manifest"
	"github.com/0xkhdr/revive/internal/platform"
)

// ErrProvider wraps every provider failure, so callers branch on it rather than on text.
var ErrProvider = errors.New("package provider failed")

// ErrUnavailable is returned when a provider's binary is not on this machine.
var ErrUnavailable = errors.New("package manager is not available on this platform")

// ErrElevationRequired is returned when configuring a system package source requires root
// privileges and elevation is unavailable (for example, missing sudo or non-interactive
// --headless mode without passwordless sudo).
var ErrElevationRequired = errors.New("elevated privileges required")

// Provider adapts one package manager.
type Provider interface {
	// Name is the binary probed on PATH, and the cache key.
	Name() string
	// IsAvailable reports whether this manager is usable on this machine.
	IsAvailable() bool
	// IsInstalled is mandatory for every provider: it is what makes restore idempotent. A
	// provider that cannot answer it has no business installing anything.
	IsInstalled(ctx context.Context, pkg string) (bool, error)
	// Install installs the packages that are missing.
	Install(ctx context.Context, pkgs []string, opts InstallOptions) error
}

// PackagePlanner reports which packages are already installed versus missing without mutating
// the machine or writing the package cache.
type PackagePlanner interface {
	PlanPackages(ctx context.Context, pkgs []string, opts InstallOptions) (installed, missing []string, err error)
}

// SourceStatus describes the state of one declared package repository, remote, or tap.
type SourceStatus struct {
	Provider string `json:"provider"`
	Name     string `json:"name"`
	Detail   string `json:"detail,omitempty"`
	Present  bool   `json:"present"`
	Changed  bool   `json:"changed"`
	Skipped  bool   `json:"skipped"`
	Reason   string `json:"reason,omitempty"`
}

// SourceChange records one non-reversible external repository/source mutation performed during
// EnsureSources.
type SourceChange struct {
	Provider string
	Target   string
	Action   string
}

// SourceOptions controls EnsureSources behavior.
type SourceOptions struct {
	DryRun   bool
	Headless bool
}

// SourceReport summarizes CheckSources or EnsureSources for a single provider.
type SourceReport struct {
	Provider string
	Statuses []SourceStatus
	Changes  []SourceChange
}

// SourceProvider is an optional capability implemented by package providers that manage
// declarative third-party repositories, remotes, or taps.
type SourceProvider interface {
	Provider
	// CheckSources inspects host state read-only and reports which declared sources are
	// already present versus missing or drifted. Never mutates the host or fetches over HTTP.
	CheckSources(ctx context.Context, repos manifest.Repositories) (*SourceReport, error)
	// EnsureSources idempotently configures declared sources before packages are installed.
	// Under DryRun, it performs zero mutations and returns the planned changes.
	EnsureSources(ctx context.Context, repos manifest.Repositories, opts SourceOptions) (*SourceReport, error)
}

// InstallOptions controls one install call.
type InstallOptions struct {
	DryRun bool
	// UseCache is false under --force-packages.
	UseCache bool
	// Headless indicates non-interactive CI/automation mode.
	Headless bool
	// Repositories supplies declared source metadata (such as Flatpak remote scopes) to
	// providers that consult it during package installation.
	Repositories manifest.Repositories
}

// Runner executes commands and resolves binaries. Providers depend on this rather than on
// os/exec, so every one of them is testable without touching the system.
type Runner interface {
	Run(ctx context.Context, cmd []string) ([]byte, error)
	LookPath(name string) (string, bool)
}

// Deps are the seams every provider shares.
type Deps struct {
	Runner Runner
	Cache  *Cache
	Log    *slog.Logger
	// Sleep is the retry backoff, injectable so tests do not wait six real seconds.
	Sleep func(time.Duration)
	// Now backs the cache TTL.
	Now func() time.Time
	// Platform detects OS, distro, codename, and architecture. Nil defaults to platform.Default.
	Platform *platform.Detector
	// HTTPClient fetches remote keys and .repo files over HTTPS. Nil builds a hardened client.
	HTTPClient *http.Client
	// EUID reports the effective UID for privilege checks. Nil defaults to os.Geteuid.
	EUID func() int
	// RootDir optionally prefixes system paths (/etc/apt/..., /etc/yum.repos.d/...) so tests
	// stay inside t.TempDir() without root.
	RootDir string
}

func (d Deps) sleep(dur time.Duration) {
	if d.Sleep != nil {
		d.Sleep(dur)
		return
	}
	time.Sleep(dur)
}

func (d Deps) log() *slog.Logger {
	if d.Log != nil {
		return d.Log
	}
	return slog.New(slog.DiscardHandler)
}

func (d Deps) platform() *platform.Detector {
	if d.Platform != nil {
		return d.Platform
	}
	return platform.Default
}

func (d Deps) euid() int {
	if d.EUID != nil {
		return d.EUID()
	}
	return os.Geteuid()
}

func (d Deps) hostPath(abs string) string {
	if d.RootDir == "" {
		return abs
	}
	return filepath.Join(d.RootDir, strings.TrimPrefix(filepath.Clean(abs), "/"))
}

func (d Deps) httpClient() *http.Client {
	if d.HTTPClient != nil {
		return d.HTTPClient
	}
	return defaultHTTPSClient()
}

// ExecRunner is the real Runner: os/exec with a context, never a shell.
type ExecRunner struct{}

// Run executes cmd and returns its combined output.
func (ExecRunner) Run(ctx context.Context, cmd []string) ([]byte, error) {
	if len(cmd) == 0 {
		return nil, fmt.Errorf("%w: empty command", ErrProvider)
	}
	out, err := exec.CommandContext(ctx, cmd[0], cmd[1:]...).CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("%s: %w: %s", cmd[0], err, out)
	}
	return out, nil
}

// LookPath resolves a binary on PATH.
func (ExecRunner) LookPath(name string) (string, bool) {
	path, err := exec.LookPath(name)
	return path, err == nil
}
