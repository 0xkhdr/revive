package manifest

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// SupportedRepoTemplateVars lists the dynamic variables permitted inside repository URLs,
// suites, and architecture fields.
var SupportedRepoTemplateVars = []string{"codename", "distro", "version_id", "arch"}

var (
	safeRepoNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	brewTapRe      = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*/[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	dnfCoprRe      = regexp.MustCompile(`^@?[a-zA-Z0-9][a-zA-Z0-9._-]*/[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	sha256HexRe    = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	gpgFprHexRe    = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	templateVarRe  = regexp.MustCompile(`\{([^{}]+)\}`)
)

// AptRepository declares a third-party APT repository written as a DEB822 .sources entry.
type AptRepository struct {
	Name           string   `json:"name"`
	URI            string   `json:"uri"`
	Suites         []string `json:"suites"`
	Components     []string `json:"components"`
	Types          []string `json:"types,omitempty"`
	Architectures  []string `json:"architectures,omitempty"`
	KeyURL         string   `json:"key_url,omitempty"`
	Keyring        string   `json:"keyring,omitempty"`
	KeySHA256      string   `json:"key_sha256,omitempty"`
	KeyFingerprint string   `json:"key_fingerprint,omitempty"`
	Enabled        *bool    `json:"enabled,omitempty"`
}

// IsEnabled reports whether this APT repository is enabled. Omitted defaults to true.
func (r AptRepository) IsEnabled() bool {
	return r.Enabled == nil || *r.Enabled
}

// FlatpakRemote declares a named Flatpak remote (such as flathub or a custom .flatpakrepo).
type FlatpakRemote struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Scope   string `json:"scope,omitempty"`
	Default bool   `json:"default,omitempty"`
}

// EffectiveScope returns "user" when Scope is omitted, otherwise Scope.
func (r FlatpakRemote) EffectiveScope() string {
	if r.Scope == "" {
		return "user"
	}
	return r.Scope
}

// BrewTap declares a Homebrew tap (`owner/repo`, with an optional custom HTTPS URL).
type BrewTap struct {
	Tap string `json:"tap"`
	URL string `json:"url,omitempty"`
}

// DnfRepository declares a DNF/RPM repository from either a .repo URL or a Fedora COPR project.
type DnfRepository struct {
	Name       string `json:"name"`
	RepoURL    string `json:"repo_url,omitempty"`
	RepoSHA256 string `json:"repo_sha256,omitempty"`
	Copr       string `json:"copr,omitempty"`
	Enabled    *bool  `json:"enabled,omitempty"`
}

// IsEnabled reports whether this DNF repository is enabled. Omitted defaults to true.
func (r DnfRepository) IsEnabled() bool {
	return r.Enabled == nil || *r.Enabled
}

// Repositories declares third-party package sources grouped by provider name.
type Repositories struct {
	Apt     []AptRepository `json:"apt,omitempty"`
	Flatpak []FlatpakRemote `json:"flatpak,omitempty"`
	Brew    []BrewTap       `json:"brew,omitempty"`
	Dnf     []DnfRepository `json:"dnf,omitempty"`
}

// CountFor returns the number of declared repositories for a provider group.
func (r Repositories) CountFor(group string) int {
	switch group {
	case "apt":
		return len(r.Apt)
	case "flatpak":
		return len(r.Flatpak)
	case "brew":
		return len(r.Brew)
	case "dnf":
		return len(r.Dnf)
	default:
		return 0
	}
}

// HasAny reports whether any repository is declared across all providers.
func (r Repositories) HasAny() bool {
	return len(r.Apt) > 0 || len(r.Flatpak) > 0 || len(r.Brew) > 0 || len(r.Dnf) > 0
}

// ParseFlatpakRef splits an optional "remote:ref" package entry into remote and app/ref.
// Bare refs (without ":") return ("", entry, false).
func ParseFlatpakRef(entry string) (remote, ref string, hasRemote bool) {
	left, right, ok := strings.Cut(entry, ":")
	if !ok {
		return "", entry, false
	}
	return left, right, true
}

// Validate checks every declared repository across all providers and fills defaults.
func (r *Repositories) Validate() error {
	var errs []error

	seenApt := map[string]bool{}
	for i := range r.Apt {
		repo := &r.Apt[i]
		if err := repo.Validate(); err != nil {
			errs = append(errs, err)
		}
		if repo.Name != "" {
			if seenApt[repo.Name] {
				errs = append(errs, fmt.Errorf("%w: repositories.apt: duplicate repository name %q", ErrValidation, repo.Name))
			}
			seenApt[repo.Name] = true
		}
	}

	seenFlatpak := map[string]bool{}
	defaultCount := 0
	for i := range r.Flatpak {
		remote := &r.Flatpak[i]
		if err := remote.Validate(); err != nil {
			errs = append(errs, err)
		}
		if remote.Name != "" {
			if seenFlatpak[remote.Name] {
				errs = append(errs, fmt.Errorf("%w: repositories.flatpak: duplicate remote name %q", ErrValidation, remote.Name))
			}
			seenFlatpak[remote.Name] = true
		}
		if remote.Default {
			defaultCount++
		}
	}
	if defaultCount > 1 {
		errs = append(errs, fmt.Errorf("%w: repositories.flatpak: at most one remote may set default: true", ErrValidation))
	}

	seenBrew := map[string]bool{}
	for i := range r.Brew {
		tap := &r.Brew[i]
		if err := tap.Validate(); err != nil {
			errs = append(errs, err)
		}
		key := strings.ToLower(tap.Tap)
		if key != "" {
			if seenBrew[key] {
				errs = append(errs, fmt.Errorf("%w: repositories.brew: duplicate tap %q", ErrValidation, tap.Tap))
			}
			seenBrew[key] = true
		}
	}

	seenDnf := map[string]bool{}
	for i := range r.Dnf {
		repo := &r.Dnf[i]
		if err := repo.Validate(); err != nil {
			errs = append(errs, err)
		}
		if repo.Name != "" {
			if seenDnf[repo.Name] {
				errs = append(errs, fmt.Errorf("%w: repositories.dnf: duplicate repository name %q", ErrValidation, repo.Name))
			}
			seenDnf[repo.Name] = true
		}
	}

	return errors.Join(errs...)
}

// Validate validates one APT repository declaration and fills in defaults.
func (r *AptRepository) Validate() error {
	var errs []error
	fail := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf("%w: repositories.apt %q: "+format,
			append([]any{ErrValidation, r.Name}, args...)...))
	}

	if err := validateRepoName(r.Name); err != nil {
		fail("%s", err)
	}
	if err := validateHTTPSURL(r.URI, true); err != nil {
		fail("uri: %s", err)
	}
	if len(r.Suites) == 0 {
		fail("suites is required")
	}
	for _, s := range r.Suites {
		if err := validateTokenField(s, true); err != nil {
			fail("suite %q: %s", s, err)
		}
	}
	if len(r.Components) == 0 {
		fail("components is required")
	}
	for _, c := range r.Components {
		if err := validateTokenField(c, false); err != nil {
			fail("component %q: %s", c, err)
		}
	}
	if len(r.Types) == 0 {
		r.Types = []string{"deb"}
	}
	for _, t := range r.Types {
		if t != "deb" && t != "deb-src" {
			fail("type %q must be \"deb\" or \"deb-src\"", t)
		}
	}
	for _, a := range r.Architectures {
		if err := validateTokenField(a, true); err != nil {
			fail("architecture %q: %s", a, err)
		}
	}
	if r.KeyURL != "" {
		if err := validateHTTPSURL(r.KeyURL, true); err != nil {
			fail("key_url: %s", err)
		}
		if r.Keyring == "" && safeRepoNameRe.MatchString(r.Name) {
			r.Keyring = "/etc/apt/keyrings/" + r.Name + ".asc"
		}
	}
	if r.Keyring != "" {
		if err := validateKeyringPath(r.Keyring); err != nil {
			fail("keyring: %s", err)
		}
	}
	if r.KeySHA256 != "" {
		if r.KeyURL == "" && r.Keyring == "" {
			fail("key_sha256 requires key_url or keyring")
		}
		if !sha256HexRe.MatchString(r.KeySHA256) {
			fail("key_sha256 %q must be 64 hex characters", r.KeySHA256)
		} else {
			r.KeySHA256 = strings.ToLower(r.KeySHA256)
		}
	}
	if r.KeyFingerprint != "" {
		if r.KeyURL == "" && r.Keyring == "" {
			fail("key_fingerprint requires key_url or keyring")
		}
		normalized := strings.ReplaceAll(strings.TrimSpace(r.KeyFingerprint), " ", "")
		if !gpgFprHexRe.MatchString(normalized) {
			fail("key_fingerprint %q must be 40 hex characters", r.KeyFingerprint)
		} else {
			r.KeyFingerprint = strings.ToUpper(normalized)
		}
	}
	return errors.Join(errs...)
}

// Validate validates one Flatpak remote declaration and fills in defaults.
func (r *FlatpakRemote) Validate() error {
	var errs []error
	fail := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf("%w: repositories.flatpak %q: "+format,
			append([]any{ErrValidation, r.Name}, args...)...))
	}

	if err := validateRepoName(r.Name); err != nil {
		fail("%s", err)
	}
	if err := validateHTTPSURL(r.URL, true); err != nil {
		fail("url: %s", err)
	}
	if r.Scope == "" {
		r.Scope = "user"
	}
	if r.Scope != "user" && r.Scope != "system" {
		fail("scope %q must be \"user\" or \"system\"", r.Scope)
	}
	return errors.Join(errs...)
}

// Validate validates one Homebrew tap declaration.
func (r *BrewTap) Validate() error {
	var errs []error
	fail := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf("%w: repositories.brew %q: "+format,
			append([]any{ErrValidation, r.Tap}, args...)...))
	}

	if r.Tap == "" {
		fail("tap is required")
	} else if !brewTapRe.MatchString(r.Tap) || strings.Contains(r.Tap, "..") {
		fail("tap %q must be in \"owner/repo\" format without path traversal", r.Tap)
	}
	if r.URL != "" {
		if err := validateHTTPSURL(r.URL, false); err != nil {
			fail("url: %s", err)
		}
	}
	return errors.Join(errs...)
}

// Validate validates one DNF repository declaration.
func (r *DnfRepository) Validate() error {
	var errs []error
	fail := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf("%w: repositories.dnf %q: "+format,
			append([]any{ErrValidation, r.Name}, args...)...))
	}

	if err := validateRepoName(r.Name); err != nil {
		fail("%s", err)
	}
	switch {
	case r.RepoURL == "" && r.Copr == "":
		fail("must set either repo_url or copr")
	case r.RepoURL != "" && r.Copr != "":
		fail("repo_url and copr are mutually exclusive")
	}
	if r.RepoURL != "" {
		if err := validateHTTPSURL(r.RepoURL, true); err != nil {
			fail("repo_url: %s", err)
		}
	}
	if r.RepoSHA256 != "" {
		if r.RepoURL == "" {
			fail("repo_sha256 requires repo_url")
		}
		if !sha256HexRe.MatchString(r.RepoSHA256) {
			fail("repo_sha256 %q must be 64 hex characters", r.RepoSHA256)
		} else {
			r.RepoSHA256 = strings.ToLower(r.RepoSHA256)
		}
	}
	if r.Copr != "" {
		if !dnfCoprRe.MatchString(r.Copr) || strings.Contains(r.Copr, "..") {
			fail("copr %q must be in \"owner/project\" or \"@group/project\" format", r.Copr)
		}
	}
	return errors.Join(errs...)
}

// ValidateFlatpakPackages checks optional remote:ref entries in packages.flatpak.
func ValidateFlatpakPackages(pkgs []string) error {
	var errs []error
	for _, entry := range pkgs {
		if strings.TrimSpace(entry) == "" {
			errs = append(errs, fmt.Errorf("%w: packages.flatpak: package name must not be empty", ErrValidation))
			continue
		}
		if remote, ref, hasRemote := ParseFlatpakRef(entry); hasRemote {
			if err := validateRepoName(remote); err != nil {
				errs = append(errs, fmt.Errorf("%w: packages.flatpak %q: invalid remote %q: %s",
					ErrValidation, entry, remote, err))
			}
			if strings.TrimSpace(ref) == "" || strings.HasPrefix(ref, "-") {
				errs = append(errs, fmt.Errorf("%w: packages.flatpak %q: invalid package ref %q",
					ErrValidation, entry, ref))
			}
		}
	}
	return errors.Join(errs...)
}

// ValidateRepoTemplateVars checks that any `{var}` placeholders use only supported variable names
// and that braces are balanced.
func ValidateRepoTemplateVars(s string) error {
	cleaned := templateVarRe.ReplaceAllStringFunc(s, func(match string) string {
		return ""
	})
	if strings.ContainsAny(cleaned, "{}") {
		return fmt.Errorf("malformed template braces in %q", s)
	}
	for _, m := range templateVarRe.FindAllStringSubmatch(s, -1) {
		name := m[1]
		if !slices.Contains(SupportedRepoTemplateVars, name) {
			return fmt.Errorf("unsupported template variable {%s} (supported: %s)",
				name, strings.Join(SupportedRepoTemplateVars, ", "))
		}
	}
	return nil
}

// ExpandRepoTemplate substitutes supported `{var}` placeholders using vars. It returns an error
// if a referenced variable is missing or empty.
func ExpandRepoTemplate(s string, vars map[string]string) (string, error) {
	if err := ValidateRepoTemplateVars(s); err != nil {
		return "", err
	}
	var missing []string
	expanded := templateVarRe.ReplaceAllStringFunc(s, func(match string) string {
		name := match[1 : len(match)-1]
		val := strings.TrimSpace(vars[name])
		if val == "" {
			if !slices.Contains(missing, name) {
				missing = append(missing, name)
			}
			return match
		}
		return val
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("could not resolve template variable(s) %s in %q on this host",
			strings.Join(missing, ", "), s)
	}
	return expanded, nil
}

func validateRepoName(name string) error {
	if name == "" {
		return errors.New("name is required")
	}
	if !safeRepoNameRe.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("name %q must start with an alphanumeric character and contain only [a-zA-Z0-9._-] without \"..\"", name)
	}
	return nil
}

func validateHTTPSURL(raw string, allowTemplates bool) error {
	if strings.TrimSpace(raw) == "" {
		return errors.New("URL is required")
	}
	if hasControlOrSpace(raw) {
		return fmt.Errorf("URL %q must not contain whitespace or control characters", raw)
	}
	sample := raw
	if allowTemplates {
		if err := ValidateRepoTemplateVars(raw); err != nil {
			return err
		}
		sample = templateVarRe.ReplaceAllString(raw, "placeholder")
	} else if strings.ContainsAny(raw, "{}") {
		return fmt.Errorf("URL %q does not support template variables", raw)
	}

	u, err := url.Parse(sample)
	if err != nil {
		return fmt.Errorf("invalid URL %q: %w", raw, err)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("URL %q must use https://", raw)
	}
	if u.Host == "" {
		return fmt.Errorf("URL %q must include a host", raw)
	}
	return nil
}

func validateKeyringPath(path string) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("keyring path must not be empty")
	}
	if hasControlOrSpace(path) {
		return fmt.Errorf("keyring path %q must not contain whitespace or control characters", path)
	}
	if !filepath.IsAbs(path) {
		return fmt.Errorf("keyring path %q must be absolute", path)
	}
	if strings.Contains(path, "..") || filepath.Clean(path) != path {
		return fmt.Errorf("keyring path %q must be clean and must not contain path traversal", path)
	}
	allowedDir := strings.HasPrefix(path, "/etc/apt/keyrings/") || strings.HasPrefix(path, "/usr/share/keyrings/")
	if !allowedDir {
		return fmt.Errorf("keyring path %q must live under /etc/apt/keyrings/ or /usr/share/keyrings/", path)
	}
	ext := strings.ToLower(filepath.Ext(path))
	if ext != ".asc" && ext != ".gpg" {
		return fmt.Errorf("keyring path %q must end in .asc or .gpg", path)
	}
	return nil
}

func validateTokenField(v string, allowTemplates bool) error {
	if strings.TrimSpace(v) == "" {
		return errors.New("value must not be empty")
	}
	if hasControlOrSpace(v) {
		return errors.New("must not contain whitespace or control characters")
	}
	if allowTemplates {
		return ValidateRepoTemplateVars(v)
	}
	if strings.ContainsAny(v, "{}") {
		return errors.New("template variables are not supported here")
	}
	return nil
}

func hasControlOrSpace(s string) bool {
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}
