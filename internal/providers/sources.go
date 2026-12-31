package providers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/0xkhdr/revive/internal/manifest"
)

const (
	httpFetchTimeout   = 30 * time.Second
	maxRemoteFileBytes = 1 << 20 // 1 MiB ceiling for GPG keys and .repo files
	pgpArmorHeader     = "-----BEGIN PGP PUBLIC KEY BLOCK-----"
)

func defaultHTTPSClient() *http.Client {
	return &http.Client{
		Timeout: httpFetchTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "https" {
				return fmt.Errorf("refusing redirect to non-HTTPS URL %q", req.URL.String())
			}
			return nil
		},
	}
}

// fetchHTTPS downloads a small remote file (GPG key or .repo definition) strictly over HTTPS,
// refusing non-HTTPS schemes/redirects and enforcing a size cap and optional SHA-256 digest.
func fetchHTTPS(ctx context.Context, client *http.Client, rawURL, expectedSHA256 string) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("%w: remote URL %q must be a valid https:// URL", ErrProvider, rawURL)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: building request for %s: %w", ErrProvider, rawURL, err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: fetching %s: %w", ErrProvider, rawURL, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.Request != nil && resp.Request.URL != nil && resp.Request.URL.Scheme != "https" {
		return nil, fmt.Errorf("%w: refusing non-HTTPS redirect target %q", ErrProvider, resp.Request.URL.String())
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: fetching %s: unexpected HTTP status %d", ErrProvider, rawURL, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRemoteFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: reading %s: %w", ErrProvider, rawURL, err)
	}
	if len(body) > maxRemoteFileBytes {
		return nil, fmt.Errorf("%w: response from %s exceeds %d byte limit", ErrProvider, rawURL, maxRemoteFileBytes)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, fmt.Errorf("%w: response from %s was empty", ErrProvider, rawURL)
	}

	if expectedSHA256 != "" {
		sum := sha256.Sum256(body)
		got := hex.EncodeToString(sum[:])
		if !strings.EqualFold(got, expectedSHA256) {
			return nil, fmt.Errorf("%w: SHA-256 mismatch for %s: expected %s, got %s",
				ErrProvider, rawURL, strings.ToLower(expectedSHA256), got)
		}
	}
	return body, nil
}

// elevationPrefix returns the command prefix needed for a root-privileged operation.
// Running as root needs no prefix. Non-root uses `sudo`, or `sudo -n` in --headless mode after
// probing non-interactive elevation so failures are immediate and clear.
func elevationPrefix(ctx context.Context, d Deps, headless bool) ([]string, error) {
	if d.euid() == 0 {
		return nil, nil
	}
	if _, ok := d.Runner.LookPath("sudo"); !ok {
		return nil, fmt.Errorf("%w: sudo is not on PATH; run as root or install sudo", ErrElevationRequired)
	}
	if headless {
		if _, err := d.Runner.Run(ctx, []string{"sudo", "-n", "true"}); err != nil {
			return nil, fmt.Errorf("%w: non-interactive sudo is unavailable in --headless mode; "+
				"configure passwordless sudo or run as root: %w", ErrElevationRequired, err)
		}
		return []string{"sudo", "-n"}, nil
	}
	return []string{"sudo"}, nil
}

// writeSystemFile writes a system-level repository or keyring file without using a shell.
// When running as root (or EUID == 0 in tests), it writes atomically; otherwise it stages to a
// private temp file and installs via `sudo install -m <mode> <tmp> <dest>`.
func writeSystemFile(ctx context.Context, d Deps, destAbs string, data []byte, mode fs.FileMode, headless bool) error {
	target := d.hostPath(destAbs)
	dir := filepath.Dir(target)

	if d.euid() == 0 {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("%w: creating %s: %w", ErrProvider, dir, err)
		}
		tmp, err := os.CreateTemp(dir, ".rv-source-*")
		if err != nil {
			return fmt.Errorf("%w: creating temp file in %s: %w", ErrProvider, dir, err)
		}
		tmpName := tmp.Name()
		defer func() { _ = os.Remove(tmpName) }()

		if _, err := tmp.Write(data); err != nil {
			_ = tmp.Close()
			return fmt.Errorf("%w: writing %s: %w", ErrProvider, target, err)
		}
		if err := tmp.Chmod(mode); err != nil {
			_ = tmp.Close()
			return fmt.Errorf("%w: chmod %s: %w", ErrProvider, target, err)
		}
		if err := tmp.Close(); err != nil {
			return fmt.Errorf("%w: closing %s: %w", ErrProvider, target, err)
		}
		if err := os.Rename(tmpName, target); err != nil {
			return fmt.Errorf("%w: installing %s: %w", ErrProvider, target, err)
		}
		return nil
	}

	prefix, err := elevationPrefix(ctx, d, headless)
	if err != nil {
		return err
	}

	tmp, err := os.CreateTemp("", "rv-source-*")
	if err != nil {
		return fmt.Errorf("%w: creating staging file: %w", ErrProvider, err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("%w: staging %s: %w", ErrProvider, destAbs, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("%w: closing staging file: %w", ErrProvider, err)
	}

	mkdirCmd := append(slices.Clone(prefix), "install", "-d", "-m", "0755", dir)
	if _, err := d.Runner.Run(ctx, mkdirCmd); err != nil {
		return fmt.Errorf("%w: creating directory %s: %w", ErrProvider, dir, err)
	}
	installCmd := append(slices.Clone(prefix), "install", "-m", fmt.Sprintf("%04o", mode), tmpName, target)
	if _, err := d.Runner.Run(ctx, installCmd); err != nil {
		return fmt.Errorf("%w: installing %s: %w", ErrProvider, target, err)
	}
	return nil
}

func repoTemplateVars(ctx context.Context, d Deps, group string) map[string]string {
	p := d.platform()
	arch := p.Arch()
	switch group {
	case "apt":
		arch = p.AptArch()
		if _, ok := d.Runner.LookPath("dpkg"); ok {
			if out, err := d.Runner.Run(ctx, []string{"dpkg", "--print-architecture"}); err == nil {
				if trimmed := strings.TrimSpace(string(out)); trimmed != "" && !strings.ContainsAny(trimmed, " \t\r\n") {
					arch = trimmed
				}
			}
		}
	case "dnf":
		arch = p.RPMArch()
	}
	return map[string]string{
		"codename":   p.Codename(),
		"distro":     p.Distro(),
		"version_id": p.VersionID(),
		"arch":       arch,
	}
}

// ---------- APT source provider ----------

type aptProvider struct {
	*base
}

type renderedAptRepo struct {
	sourcesPath string
	sourcesBody string
	uri         string
	keyURL      string
	keyring     string
}

func renderAptRepo(ctx context.Context, d Deps, repo manifest.AptRepository) (renderedAptRepo, error) {
	vars := repoTemplateVars(ctx, d, "apt")

	uri, err := manifest.ExpandRepoTemplate(repo.URI, vars)
	if err != nil {
		return renderedAptRepo{}, fmt.Errorf("%w: apt repository %q uri: %w", ErrProvider, repo.Name, err)
	}

	suites := make([]string, 0, len(repo.Suites))
	for _, s := range repo.Suites {
		exp, err := manifest.ExpandRepoTemplate(s, vars)
		if err != nil {
			return renderedAptRepo{}, fmt.Errorf("%w: apt repository %q suite: %w", ErrProvider, repo.Name, err)
		}
		suites = append(suites, exp)
	}

	archs := make([]string, 0, len(repo.Architectures))
	for _, a := range repo.Architectures {
		exp, err := manifest.ExpandRepoTemplate(a, vars)
		if err != nil {
			return renderedAptRepo{}, fmt.Errorf("%w: apt repository %q architecture: %w", ErrProvider, repo.Name, err)
		}
		archs = append(archs, exp)
	}

	keyURL := ""
	if repo.KeyURL != "" {
		keyURL, err = manifest.ExpandRepoTemplate(repo.KeyURL, vars)
		if err != nil {
			return renderedAptRepo{}, fmt.Errorf("%w: apt repository %q key_url: %w", ErrProvider, repo.Name, err)
		}
	}

	types := repo.Types
	if len(types) == 0 {
		types = []string{"deb"}
	}

	var sb strings.Builder
	sb.WriteString("Types: " + strings.Join(types, " ") + "\n")
	sb.WriteString("URIs: " + uri + "\n")
	sb.WriteString("Suites: " + strings.Join(suites, " ") + "\n")
	sb.WriteString("Components: " + strings.Join(repo.Components, " ") + "\n")
	if len(archs) > 0 {
		sb.WriteString("Architectures: " + strings.Join(archs, " ") + "\n")
	}
	if repo.Keyring != "" {
		sb.WriteString("Signed-By: " + repo.Keyring + "\n")
	}
	if !repo.IsEnabled() {
		sb.WriteString("Enabled: no\n")
	}

	return renderedAptRepo{
		sourcesPath: "/etc/apt/sources.list.d/" + repo.Name + ".sources",
		sourcesBody: sb.String(),
		uri:         uri,
		keyURL:      keyURL,
		keyring:     repo.Keyring,
	}, nil
}

func (a *aptProvider) checkOne(ctx context.Context, repo manifest.AptRepository) (SourceStatus, renderedAptRepo, error) {
	rendered, err := renderAptRepo(ctx, a.deps, repo)
	if err != nil {
		return SourceStatus{
			Provider: "apt",
			Name:     repo.Name,
			Detail:   repo.URI,
			Present:  false,
			Reason:   err.Error(),
		}, renderedAptRepo{}, err
	}

	st := SourceStatus{
		Provider: "apt",
		Name:     repo.Name,
		Detail:   rendered.uri,
	}

	rawSources, err := os.ReadFile(a.deps.hostPath(rendered.sourcesPath))
	if err != nil {
		st.Present = false
		st.Reason = fmt.Sprintf("missing %s", rendered.sourcesPath)
		return st, rendered, nil
	}
	if strings.TrimSpace(string(rawSources)) != strings.TrimSpace(rendered.sourcesBody) {
		st.Present = false
		st.Reason = fmt.Sprintf("%s differs from manifest", rendered.sourcesPath)
		return st, rendered, nil
	}

	if rendered.keyring != "" {
		rawKey, err := os.ReadFile(a.deps.hostPath(rendered.keyring))
		if err != nil || len(bytes.TrimSpace(rawKey)) == 0 {
			st.Present = false
			st.Reason = fmt.Sprintf("missing keyring %s", rendered.keyring)
			return st, rendered, nil
		}
		if repo.KeySHA256 != "" && strings.HasSuffix(strings.ToLower(rendered.keyring), ".asc") {
			sum := sha256.Sum256(rawKey)
			if !strings.EqualFold(hex.EncodeToString(sum[:]), repo.KeySHA256) {
				st.Present = false
				st.Reason = fmt.Sprintf("keyring %s checksum mismatch", rendered.keyring)
				return st, rendered, nil
			}
		}
	}

	st.Present = true
	st.Reason = "already configured"
	return st, rendered, nil
}

// CheckSources inspects declared APT repositories read-only without network requests or mutation.
func (a *aptProvider) CheckSources(ctx context.Context, repos manifest.Repositories) (*SourceReport, error) {
	report := &SourceReport{Provider: "apt"}
	if len(repos.Apt) == 0 {
		return report, nil
	}
	for _, repo := range repos.Apt {
		st, _, err := a.checkOne(ctx, repo)
		if err != nil {
			report.Statuses = append(report.Statuses, st)
			return report, err
		}
		report.Statuses = append(report.Statuses, st)
	}
	return report, nil
}

// EnsureSources configures missing or drifted APT repositories and runs a single `apt-get update`
// when any repository or keyring changed.
func (a *aptProvider) EnsureSources(ctx context.Context, repos manifest.Repositories, opts SourceOptions) (*SourceReport, error) {
	report := &SourceReport{Provider: "apt"}
	if len(repos.Apt) == 0 {
		return report, nil
	}

	if !opts.DryRun && (!a.deps.platform().ManagerAppliesToOS("apt") || !a.IsAvailable()) {
		reason := "apt is not available on this platform"
		a.deps.log().Warn("skipping apt repositories", "reason", reason)
		for _, repo := range repos.Apt {
			report.Statuses = append(report.Statuses, SourceStatus{
				Provider: "apt",
				Name:     repo.Name,
				Detail:   repo.URI,
				Skipped:  true,
				Reason:   reason,
			})
		}
		return report, nil
	}

	anyChanged := false
	for _, repo := range repos.Apt {
		if !repo.IsEnabled() {
			sourcesPath := "/etc/apt/sources.list.d/" + repo.Name + ".sources"
			if _, statErr := os.Stat(a.deps.hostPath(sourcesPath)); errors.Is(statErr, fs.ErrNotExist) {
				report.Statuses = append(report.Statuses, SourceStatus{
					Provider: "apt",
					Name:     repo.Name,
					Detail:   repo.URI,
					Skipped:  true,
					Reason:   "disabled in manifest",
				})
				continue
			}
		}
		st, rendered, err := a.checkOne(ctx, repo)
		if err != nil {
			if opts.DryRun && (!a.deps.platform().ManagerAppliesToOS("apt") || !a.IsAvailable()) {
				report.Statuses = append(report.Statuses, SourceStatus{
					Provider: "apt",
					Name:     repo.Name,
					Detail:   repo.URI,
					Skipped:  true,
					Reason:   "apt is not available on this host",
				})
				continue
			}
			return report, err
		}
		if st.Present {
			a.deps.log().Info("apt repository already configured", "name", repo.Name)
			report.Statuses = append(report.Statuses, st)
			continue
		}
		if opts.DryRun {
			st.Reason = "would configure " + rendered.sourcesPath
			a.deps.log().Info("dry run: would configure apt repository", "name", repo.Name, "path", rendered.sourcesPath)
			report.Statuses = append(report.Statuses, st)
			continue
		}

		if rendered.keyURL == "" && rendered.keyring != "" {
			if _, statErr := os.Stat(a.deps.hostPath(rendered.keyring)); statErr != nil {
				return report, fmt.Errorf("%w: apt repository %q keyring %s does not exist and no key_url was specified",
					ErrProvider, repo.Name, rendered.keyring)
			}
		}

		if rendered.keyURL != "" {
			keyBytes, err := fetchHTTPS(ctx, a.deps.httpClient(), rendered.keyURL, repo.KeySHA256)
			if err != nil {
				return report, fmt.Errorf("apt repository %q key: %w", repo.Name, err)
			}
			if repo.KeyFingerprint != "" {
				if err := verifyGPGFingerprint(ctx, a.deps.Runner, keyBytes, repo.KeyFingerprint); err != nil {
					return report, fmt.Errorf("apt repository %q key fingerprint: %w", repo.Name, err)
				}
			}
			outBytes := keyBytes
			if strings.HasSuffix(strings.ToLower(rendered.keyring), ".gpg") && bytes.Contains(keyBytes, []byte(pgpArmorHeader)) {
				outBytes, err = dearmorGPGKey(ctx, a.deps.Runner, keyBytes)
				if err != nil {
					return report, fmt.Errorf("apt repository %q dearmor key: %w", repo.Name, err)
				}
			}
			if err := writeSystemFile(ctx, a.deps, rendered.keyring, outBytes, 0o644, opts.Headless); err != nil {
				return report, fmt.Errorf("apt repository %q keyring: %w", repo.Name, err)
			}
			report.Changes = append(report.Changes, SourceChange{
				Provider: "apt",
				Target:   rendered.keyring,
				Action:   fmt.Sprintf("wrote apt keyring for %s", repo.Name),
			})
		}

		if err := writeSystemFile(ctx, a.deps, rendered.sourcesPath, []byte(rendered.sourcesBody), 0o644, opts.Headless); err != nil {
			return report, fmt.Errorf("apt repository %q: %w", repo.Name, err)
		}
		report.Changes = append(report.Changes, SourceChange{
			Provider: "apt",
			Target:   rendered.sourcesPath,
			Action:   fmt.Sprintf("wrote apt repository %s", repo.Name),
		})
		st.Changed = true
		st.Reason = "configured " + rendered.sourcesPath
		report.Statuses = append(report.Statuses, st)
		anyChanged = true
	}

	if anyChanged && !opts.DryRun {
		prefix, err := elevationPrefix(ctx, a.deps, opts.Headless)
		if err != nil {
			return report, fmt.Errorf("apt-get update: %w", err)
		}
		cmd := append(slices.Clone(prefix), "apt-get", "update")
		if _, err := a.ExecuteWithRetry(ctx, cmd); err != nil {
			return report, err
		}
		report.Changes = append(report.Changes, SourceChange{
			Provider: "apt",
			Target:   "apt-get update",
			Action:   "refreshed apt package index",
		})
	}
	return report, nil
}

func verifyGPGFingerprint(ctx context.Context, runner Runner, keyBytes []byte, expected string) error {
	if _, ok := runner.LookPath("gpg"); !ok {
		return fmt.Errorf("%w: gpg is required to verify key_fingerprint", ErrProvider)
	}
	tmp, err := os.CreateTemp("", "rv-gpg-verify-*")
	if err != nil {
		return fmt.Errorf("%w: creating temp key file: %w", ErrProvider, err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(keyBytes); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("%w: writing temp key file: %w", ErrProvider, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("%w: closing temp key file: %w", ErrProvider, err)
	}

	out, err := runner.Run(ctx, []string{"gpg", "--batch", "--show-keys", "--with-colons", tmpName})
	if err != nil {
		return fmt.Errorf("%w: inspecting GPG key: %w", ErrProvider, err)
	}
	want := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(expected), " ", ""))
	for _, line := range strings.Split(string(out), "\n") {
		if !strings.HasPrefix(line, "fpr:") {
			continue
		}
		fields := strings.Split(line, ":")
		if len(fields) > 9 && strings.EqualFold(fields[9], want) {
			return nil
		}
	}
	return fmt.Errorf("%w: GPG key does not match expected fingerprint %s", ErrProvider, want)
}

func dearmorGPGKey(ctx context.Context, runner Runner, armored []byte) ([]byte, error) {
	if _, ok := runner.LookPath("gpg"); !ok {
		return nil, fmt.Errorf("%w: gpg is required to convert armored key to .gpg keyring (use a .asc keyring path to avoid gpg)", ErrProvider)
	}
	dir, err := os.MkdirTemp("", "rv-gpg-dearmor-*")
	if err != nil {
		return nil, fmt.Errorf("%w: creating temp dir: %w", ErrProvider, err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	inPath := filepath.Join(dir, "key.asc")
	outPath := filepath.Join(dir, "key.gpg")
	if err := os.WriteFile(inPath, armored, 0o600); err != nil {
		return nil, fmt.Errorf("%w: writing temp armored key: %w", ErrProvider, err)
	}
	if _, err := runner.Run(ctx, []string{"gpg", "--batch", "--yes", "--dearmor", "-o", outPath, inPath}); err != nil {
		return nil, fmt.Errorf("%w: gpg --dearmor failed: %w", ErrProvider, err)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		return nil, fmt.Errorf("%w: reading dearmored key: %w", ErrProvider, err)
	}
	return raw, nil
}

// ---------- Flatpak source provider ----------

type flatpakProvider struct {
	*base
}

func (f *flatpakProvider) resolvePackageSpec(entry string, remotes []manifest.FlatpakRemote) (scope, remote, ref string) {
	if r, parsedRef, hasRemote := manifest.ParseFlatpakRef(entry); hasRemote {
		for _, cfg := range remotes {
			if cfg.Name == r {
				return cfg.EffectiveScope(), r, parsedRef
			}
		}
		return "", r, parsedRef
	}

	if len(remotes) == 0 {
		return "", "", entry
	}
	for _, cfg := range remotes {
		if cfg.Default {
			return cfg.EffectiveScope(), cfg.Name, entry
		}
	}
	if len(remotes) == 1 {
		return remotes[0].EffectiveScope(), remotes[0].Name, entry
	}

	// Multiple remotes with no default: share scope only if all remotes agree.
	commonScope := remotes[0].EffectiveScope()
	for _, cfg := range remotes[1:] {
		if cfg.EffectiveScope() != commonScope {
			return "", "", entry
		}
	}
	return commonScope, "", entry
}

func (f *flatpakProvider) isRefInstalled(ctx context.Context, scope, ref string) (bool, error) {
	cmd := []string{"flatpak", "info"}
	if scope != "" {
		cmd = append(cmd, "--"+scope)
	}
	cmd = append(cmd, ref)
	return f.exitZero(ctx, cmd...)
}

// PlanPackages reports installed vs. missing Flatpak packages, honoring per-package remote:ref
// selection and configured remote scopes.
func (f *flatpakProvider) PlanPackages(ctx context.Context, pkgs []string, opts InstallOptions) (installed, missing []string, err error) {
	for _, pkg := range pkgs {
		if opts.UseCache && f.deps.Cache.IsInstalled(f.name, pkg) {
			installed = append(installed, pkg)
			continue
		}
		if !f.IsAvailable() {
			missing = append(missing, pkg)
			continue
		}
		scope, _, ref := f.resolvePackageSpec(pkg, opts.Repositories.Flatpak)
		ok, checkErr := f.isRefInstalled(ctx, scope, ref)
		if checkErr != nil {
			return nil, nil, checkErr
		}
		if ok {
			installed = append(installed, pkg)
			if !opts.DryRun {
				f.deps.Cache.MarkInstalled(f.name, pkg)
			}
			continue
		}
		missing = append(missing, pkg)
	}
	return installed, missing, nil
}

// Install installs missing Flatpak apps, honoring optional remote:ref syntax and configured
// remote scopes while staying backward-compatible with bare refs.
func (f *flatpakProvider) Install(ctx context.Context, pkgs []string, opts InstallOptions) error {
	if len(pkgs) == 0 {
		return nil
	}
	if !opts.DryRun && !f.IsAvailable() {
		return fmt.Errorf("%w: %s", ErrUnavailable, f.name)
	}

	_, missing, err := f.PlanPackages(ctx, pkgs, opts)
	if err != nil {
		return err
	}
	if len(missing) == 0 {
		f.deps.log().Info("all packages already installed", "provider", f.name)
		return nil
	}
	if opts.DryRun {
		f.deps.log().Info("dry run: would install", "provider", f.name, "packages", strings.Join(missing, " "))
		return nil
	}

	for _, pkg := range missing {
		scope, remote, ref := f.resolvePackageSpec(pkg, opts.Repositories.Flatpak)
		cmd := []string{"flatpak", "install", "-y"}
		if scope != "" {
			cmd = append(cmd, "--"+scope)
		}
		if remote != "" {
			cmd = append(cmd, remote)
		}
		cmd = append(cmd, ref)
		if _, err := f.ExecuteWithRetry(ctx, cmd); err != nil {
			return err
		}
	}
	f.deps.Cache.MarkInstalled(f.name, missing...)
	return nil
}

func (f *flatpakProvider) listRemotes(ctx context.Context, scope string) map[string]string {
	out, err := f.deps.Runner.Run(ctx, []string{"flatpak", "remotes", "--" + scope, "--columns=name,url"})
	if err != nil {
		return map[string]string{}
	}
	remotes := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		name := fields[0]
		urlStr := ""
		if len(fields) > 1 {
			urlStr = fields[1]
		}
		remotes[name] = urlStr
	}
	return remotes
}

// CheckSources inspects declared Flatpak remotes read-only per scope.
func (f *flatpakProvider) CheckSources(ctx context.Context, repos manifest.Repositories) (*SourceReport, error) {
	report := &SourceReport{Provider: "flatpak"}
	if len(repos.Flatpak) == 0 {
		return report, nil
	}
	byScope := map[string]map[string]string{}
	for _, remote := range repos.Flatpak {
		scope := remote.EffectiveScope()
		existing, ok := byScope[scope]
		if !ok {
			if f.IsAvailable() {
				existing = f.listRemotes(ctx, scope)
			} else {
				existing = map[string]string{}
			}
			byScope[scope] = existing
		}
		st := SourceStatus{
			Provider: "flatpak",
			Name:     remote.Name,
			Detail:   fmt.Sprintf("%s (%s)", remote.URL, scope),
		}
		if _, found := existing[remote.Name]; found {
			st.Present = true
			st.Reason = fmt.Sprintf("already configured (--%s)", scope)
		} else {
			st.Present = false
			st.Reason = fmt.Sprintf("remote %q not configured (--%s)", remote.Name, scope)
		}
		report.Statuses = append(report.Statuses, st)
	}
	return report, nil
}

// EnsureSources adds any missing Flatpak remotes for their declared scope.
func (f *flatpakProvider) EnsureSources(ctx context.Context, repos manifest.Repositories, opts SourceOptions) (*SourceReport, error) {
	report := &SourceReport{Provider: "flatpak"}
	if len(repos.Flatpak) == 0 {
		return report, nil
	}
	if !opts.DryRun && (!f.deps.platform().ManagerAppliesToOS("flatpak") || !f.IsAvailable()) {
		reason := "flatpak is not available on this platform"
		f.deps.log().Warn("skipping flatpak remotes", "reason", reason)
		for _, remote := range repos.Flatpak {
			report.Statuses = append(report.Statuses, SourceStatus{
				Provider: "flatpak",
				Name:     remote.Name,
				Detail:   remote.URL,
				Skipped:  true,
				Reason:   reason,
			})
		}
		return report, nil
	}

	checked, err := f.CheckSources(ctx, repos)
	if err != nil {
		return checked, err
	}
	vars := repoTemplateVars(ctx, f.deps, "flatpak")

	for i, remote := range repos.Flatpak {
		st := checked.Statuses[i]
		scope := remote.EffectiveScope()
		if st.Present {
			f.deps.log().Info("flatpak remote already configured", "name", remote.Name, "scope", scope)
			report.Statuses = append(report.Statuses, st)
			continue
		}
		expandedURL, err := manifest.ExpandRepoTemplate(remote.URL, vars)
		if err != nil {
			return report, fmt.Errorf("%w: flatpak remote %q url: %w", ErrProvider, remote.Name, err)
		}
		if opts.DryRun {
			st.Reason = fmt.Sprintf("would add flatpak remote (--%s)", scope)
			f.deps.log().Info("dry run: would add flatpak remote", "name", remote.Name, "scope", scope, "url", expandedURL)
			report.Statuses = append(report.Statuses, st)
			continue
		}

		var prefix []string
		if scope == "system" {
			prefix, err = elevationPrefix(ctx, f.deps, opts.Headless)
			if err != nil {
				return report, fmt.Errorf("flatpak remote %q (--system): %w", remote.Name, err)
			}
		}
		cmd := append(slices.Clone(prefix), "flatpak", "remote-add", "--if-not-exists", "--"+scope, remote.Name, expandedURL)
		if _, err := f.ExecuteWithRetry(ctx, cmd); err != nil {
			return report, err
		}
		st.Changed = true
		st.Reason = fmt.Sprintf("added flatpak remote (--%s)", scope)
		report.Statuses = append(report.Statuses, st)
		report.Changes = append(report.Changes, SourceChange{
			Provider: "flatpak",
			Target:   remote.Name,
			Action:   fmt.Sprintf("added flatpak %s remote (%s)", scope, expandedURL),
		})
	}
	return report, nil
}

// ---------- Homebrew source provider ----------

type brewProvider struct {
	*base
}

func (b *brewProvider) listTaps(ctx context.Context) map[string]bool {
	out, err := b.deps.Runner.Run(ctx, []string{"brew", "tap"})
	if err != nil {
		return map[string]bool{}
	}
	taps := map[string]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			taps[strings.ToLower(trimmed)] = true
		}
	}
	return taps
}

// CheckSources inspects declared Homebrew taps read-only.
func (b *brewProvider) CheckSources(ctx context.Context, repos manifest.Repositories) (*SourceReport, error) {
	report := &SourceReport{Provider: "brew"}
	if len(repos.Brew) == 0 {
		return report, nil
	}
	existing := map[string]bool{}
	if b.IsAvailable() {
		existing = b.listTaps(ctx)
	}
	for _, tap := range repos.Brew {
		detail := tap.Tap
		if tap.URL != "" {
			detail = fmt.Sprintf("%s (%s)", tap.Tap, tap.URL)
		}
		st := SourceStatus{
			Provider: "brew",
			Name:     tap.Tap,
			Detail:   detail,
		}
		if existing[strings.ToLower(tap.Tap)] {
			st.Present = true
			st.Reason = "already tapped"
		} else {
			st.Present = false
			st.Reason = fmt.Sprintf("tap %q is not tapped", tap.Tap)
		}
		report.Statuses = append(report.Statuses, st)
	}
	return report, nil
}

// EnsureSources adds missing Homebrew taps idempotently (never with sudo).
func (b *brewProvider) EnsureSources(ctx context.Context, repos manifest.Repositories, opts SourceOptions) (*SourceReport, error) {
	report := &SourceReport{Provider: "brew"}
	if len(repos.Brew) == 0 {
		return report, nil
	}
	if !opts.DryRun && !b.IsAvailable() {
		reason := "brew is not available on this platform"
		b.deps.log().Warn("skipping brew taps", "reason", reason)
		for _, tap := range repos.Brew {
			report.Statuses = append(report.Statuses, SourceStatus{
				Provider: "brew",
				Name:     tap.Tap,
				Detail:   tap.Tap,
				Skipped:  true,
				Reason:   reason,
			})
		}
		return report, nil
	}

	checked, err := b.CheckSources(ctx, repos)
	if err != nil {
		return checked, err
	}
	for i, tap := range repos.Brew {
		st := checked.Statuses[i]
		if st.Present {
			b.deps.log().Info("brew tap already present", "tap", tap.Tap)
			report.Statuses = append(report.Statuses, st)
			continue
		}
		if opts.DryRun {
			st.Reason = "would tap " + tap.Tap
			b.deps.log().Info("dry run: would add brew tap", "tap", tap.Tap)
			report.Statuses = append(report.Statuses, st)
			continue
		}
		cmd := []string{"brew", "tap", tap.Tap}
		if tap.URL != "" {
			cmd = append(cmd, tap.URL)
		}
		if _, err := b.ExecuteWithRetry(ctx, cmd); err != nil {
			return report, err
		}
		st.Changed = true
		st.Reason = "tapped " + tap.Tap
		report.Statuses = append(report.Statuses, st)
		report.Changes = append(report.Changes, SourceChange{
			Provider: "brew",
			Target:   tap.Tap,
			Action:   "added brew tap",
		})
	}
	return report, nil
}

// ---------- DNF source provider ----------

type dnfProvider struct {
	*base
}

func (d *dnfProvider) listRepoIDs(ctx context.Context) map[string]bool {
	out, err := d.deps.Runner.Run(ctx, []string{"dnf", "repolist", "--all", "--quiet"})
	if err != nil {
		return map[string]bool{}
	}
	ids := map[string]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if strings.EqualFold(fields[0], "repo") {
			continue // header line: "repo id ..."
		}
		ids[strings.ToLower(fields[0])] = true
	}
	return ids
}

func coprRepoIDMatches(repoIDs map[string]bool, copr string) bool {
	owner, project, ok := strings.Cut(copr, "/")
	if !ok {
		return false
	}
	if strings.HasPrefix(owner, "@") {
		owner = "group_" + strings.TrimPrefix(owner, "@")
	}
	suffix := strings.ToLower(fmt.Sprintf("copr.fedorainfracloud.org:%s:%s", owner, project))
	for id := range repoIDs {
		if strings.HasSuffix(id, suffix) {
			return true
		}
	}
	return false
}

// CheckSources inspects declared DNF .repo files and COPR repositories read-only.
func (d *dnfProvider) CheckSources(ctx context.Context, repos manifest.Repositories) (*SourceReport, error) {
	report := &SourceReport{Provider: "dnf"}
	if len(repos.Dnf) == 0 {
		return report, nil
	}
	repoIDs := map[string]bool{}
	if d.IsAvailable() {
		repoIDs = d.listRepoIDs(ctx)
	}
	for _, repo := range repos.Dnf {
		if repo.Copr != "" {
			st := SourceStatus{
				Provider: "dnf",
				Name:     repo.Name,
				Detail:   "copr:" + repo.Copr,
			}
			if coprRepoIDMatches(repoIDs, repo.Copr) {
				st.Present = true
				st.Reason = "copr already enabled"
			} else {
				st.Present = false
				st.Reason = fmt.Sprintf("copr %q is not enabled", repo.Copr)
			}
			report.Statuses = append(report.Statuses, st)
			continue
		}

		repoPath := "/etc/yum.repos.d/" + repo.Name + ".repo"
		st := SourceStatus{
			Provider: "dnf",
			Name:     repo.Name,
			Detail:   repo.RepoURL,
		}
		raw, err := os.ReadFile(d.deps.hostPath(repoPath))
		switch {
		case err == nil && len(bytes.TrimSpace(raw)) > 0:
			if repo.RepoSHA256 != "" {
				sum := sha256.Sum256(raw)
				if !strings.EqualFold(hex.EncodeToString(sum[:]), repo.RepoSHA256) {
					st.Present = false
					st.Reason = fmt.Sprintf("%s checksum mismatch", repoPath)
					break
				}
			}
			st.Present = true
			st.Reason = "already configured"
		case repoIDs[strings.ToLower(repo.Name)]:
			st.Present = true
			st.Reason = "already configured in dnf repolist"
		default:
			st.Present = false
			st.Reason = fmt.Sprintf("missing %s", repoPath)
		}
		report.Statuses = append(report.Statuses, st)
	}
	return report, nil
}

// EnsureSources configures missing DNF .repo files and COPR repositories idempotently.
func (d *dnfProvider) EnsureSources(ctx context.Context, repos manifest.Repositories, opts SourceOptions) (*SourceReport, error) {
	report := &SourceReport{Provider: "dnf"}
	if len(repos.Dnf) == 0 {
		return report, nil
	}
	if !opts.DryRun && (!d.deps.platform().ManagerAppliesToOS("dnf") || !d.IsAvailable()) {
		reason := "dnf is not available on this platform"
		d.deps.log().Warn("skipping dnf repositories", "reason", reason)
		for _, repo := range repos.Dnf {
			detail := repo.RepoURL
			if repo.Copr != "" {
				detail = "copr:" + repo.Copr
			}
			report.Statuses = append(report.Statuses, SourceStatus{
				Provider: "dnf",
				Name:     repo.Name,
				Detail:   detail,
				Skipped:  true,
				Reason:   reason,
			})
		}
		return report, nil
	}

	checked, err := d.CheckSources(ctx, repos)
	if err != nil {
		return checked, err
	}
	vars := repoTemplateVars(ctx, d.deps, "dnf")

	for i, repo := range repos.Dnf {
		st := checked.Statuses[i]
		if !repo.IsEnabled() {
			st.Skipped = true
			st.Reason = "disabled in manifest"
			report.Statuses = append(report.Statuses, st)
			continue
		}
		if st.Present {
			d.deps.log().Info("dnf repository already configured", "name", repo.Name)
			report.Statuses = append(report.Statuses, st)
			continue
		}

		if repo.Copr != "" {
			if opts.DryRun {
				st.Reason = "would enable copr " + repo.Copr
				d.deps.log().Info("dry run: would enable dnf copr", "name", repo.Name, "copr", repo.Copr)
				report.Statuses = append(report.Statuses, st)
				continue
			}
			prefix, err := elevationPrefix(ctx, d.deps, opts.Headless)
			if err != nil {
				return report, fmt.Errorf("dnf copr %q: %w", repo.Copr, err)
			}
			cmd := append(slices.Clone(prefix), "dnf", "copr", "enable", "-y", repo.Copr)
			if _, err := d.ExecuteWithRetry(ctx, cmd); err != nil {
				return report, err
			}
			st.Changed = true
			st.Reason = "enabled copr " + repo.Copr
			report.Statuses = append(report.Statuses, st)
			report.Changes = append(report.Changes, SourceChange{
				Provider: "dnf",
				Target:   repo.Copr,
				Action:   fmt.Sprintf("enabled dnf copr %s", repo.Copr),
			})
			continue
		}

		expandedURL, err := manifest.ExpandRepoTemplate(repo.RepoURL, vars)
		if err != nil {
			if opts.DryRun && (!d.deps.platform().ManagerAppliesToOS("dnf") || !d.IsAvailable()) {
				st.Skipped = true
				st.Reason = "dnf is not available on this host"
				report.Statuses = append(report.Statuses, st)
				continue
			}
			return report, fmt.Errorf("%w: dnf repository %q repo_url: %w", ErrProvider, repo.Name, err)
		}
		repoPath := "/etc/yum.repos.d/" + repo.Name + ".repo"
		if opts.DryRun {
			st.Reason = "would write " + repoPath
			d.deps.log().Info("dry run: would write dnf repo", "name", repo.Name, "path", repoPath)
			report.Statuses = append(report.Statuses, st)
			continue
		}

		body, err := fetchHTTPS(ctx, d.deps.httpClient(), expandedURL, repo.RepoSHA256)
		if err != nil {
			return report, fmt.Errorf("dnf repository %q: %w", repo.Name, err)
		}
		if err := writeSystemFile(ctx, d.deps, repoPath, body, 0o644, opts.Headless); err != nil {
			return report, fmt.Errorf("dnf repository %q: %w", repo.Name, err)
		}
		st.Changed = true
		st.Reason = "wrote " + repoPath
		report.Statuses = append(report.Statuses, st)
		report.Changes = append(report.Changes, SourceChange{
			Provider: "dnf",
			Target:   repoPath,
			Action:   fmt.Sprintf("wrote dnf repository %s", repo.Name),
		})
	}
	return report, nil
}
