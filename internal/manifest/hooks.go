package manifest

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Hook timeout defaults and bounds.
const (
	DefaultHookTimeout = 30 * time.Second
	MinHookTimeout     = 1 * time.Second
	MaxHookTimeout     = 30 * time.Minute
)

// Hook lifecycle stages.
const (
	HookStagePre          = "pre"
	HookStagePost         = "post"
	HookStagePostPackages = "post_packages"
	HookStagePostRestore  = "post_restore"
)

// ParseHookTimeout parses a Go duration string (such as "30s", "120s", or "2m") for a hook's
// timeout. An empty string returns DefaultHookTimeout. Values outside [MinHookTimeout, MaxHookTimeout]
// are rejected.
func ParseHookTimeout(s string) (time.Duration, error) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return DefaultHookTimeout, nil
	}
	d, err := time.ParseDuration(trimmed)
	if err != nil {
		return 0, fmt.Errorf("invalid timeout %q: %w (expected a Go duration such as \"30s\" or \"2m\")", s, err)
	}
	if d < MinHookTimeout || d > MaxHookTimeout {
		return 0, fmt.Errorf("timeout %q must be between %s and %s", s, MinHookTimeout, MaxHookTimeout)
	}
	return d, nil
}

// EffectiveTimeout returns the hook's parsed timeout, or DefaultHookTimeout when omitted.
func (h Hook) EffectiveTimeout() time.Duration {
	d, err := ParseHookTimeout(h.Timeout)
	if err != nil {
		return DefaultHookTimeout
	}
	return d
}

// ProfileHook is one lifecycle hook declared on a profile or machine override.
type ProfileHook struct {
	Name    string `json:"name"`
	Command string `json:"command"`
	Timeout string `json:"timeout,omitempty"`
	Creates string `json:"creates,omitempty"`
	Unless  string `json:"unless,omitempty"`
	Enabled *bool  `json:"enabled,omitempty"`
}

// IsEnabled reports whether this hook is enabled. Omitted defaults to true.
func (h ProfileHook) IsEnabled() bool {
	return h.Enabled == nil || *h.Enabled
}

// EffectiveTimeout returns the hook's parsed timeout, or DefaultHookTimeout when omitted.
func (h ProfileHook) EffectiveTimeout() time.Duration {
	d, err := ParseHookTimeout(h.Timeout)
	if err != nil {
		return DefaultHookTimeout
	}
	return d
}

// Validate checks a single profile hook declaration.
func (h ProfileHook) Validate(stage string) error {
	var errs []error
	name := strings.TrimSpace(h.Name)
	fail := func(format string, args ...any) {
		if name == "" {
			errs = append(errs, fmt.Errorf("%w: hooks.%s: "+format, append([]any{ErrValidation, stage}, args...)...))
			return
		}
		errs = append(errs, fmt.Errorf("%w: hooks.%s %q: "+format, append([]any{ErrValidation, stage, name}, args...)...))
	}

	if name == "" {
		fail("name is required")
	}
	if strings.TrimSpace(h.Command) == "" {
		fail("must set `command`")
	}
	if h.Timeout != "" {
		if _, err := ParseHookTimeout(h.Timeout); err != nil {
			fail("%s", err)
		}
	}
	if h.Creates != "" && strings.TrimSpace(h.Creates) == "" {
		fail("creates must not be blank")
	}
	if h.Unless != "" && strings.TrimSpace(h.Unless) == "" {
		fail("unless must not be blank")
	}
	return errors.Join(errs...)
}

// ProfileHooks declares profile-level lifecycle hooks grouped by stage.
type ProfileHooks struct {
	PostPackages []ProfileHook `json:"post_packages,omitempty"`
	PostRestore  []ProfileHook `json:"post_restore,omitempty"`
}

// HasAny reports whether any lifecycle hook is declared across all stages.
func (h ProfileHooks) HasAny() bool {
	return len(h.PostPackages) > 0 || len(h.PostRestore) > 0
}

// Validate checks every declared lifecycle hook and rejects duplicate names within a stage.
func (h *ProfileHooks) Validate() error {
	var errs []error
	stages := []struct {
		name  string
		hooks []ProfileHook
	}{
		{HookStagePostPackages, h.PostPackages},
		{HookStagePostRestore, h.PostRestore},
	}
	for _, st := range stages {
		seen := make(map[string]bool, len(st.hooks))
		for _, hook := range st.hooks {
			if err := hook.Validate(st.name); err != nil {
				errs = append(errs, err)
			}
			key := strings.TrimSpace(hook.Name)
			if key != "" {
				if seen[key] {
					errs = append(errs, fmt.Errorf("%w: hooks.%s: duplicate hook name %q",
						ErrValidation, st.name, key))
				}
				seen[key] = true
			}
		}
	}
	return errors.Join(errs...)
}

func validateAssetHooks(kind, id string, hooks Hooks) error {
	var errs []error
	fail := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf("%w: %s %q: "+format, append([]any{ErrValidation, kind, id}, args...)...))
	}

	stages := []struct {
		name string
		list []Hook
	}{
		{HookStagePre, hooks.Pre},
		{HookStagePost, hooks.Post},
	}
	for _, st := range stages {
		for _, h := range st.list {
			switch {
			case h.Plugin != "":
				fail("%s hook references plugin %q: plugin hooks are not supported at the %s "+
					"level, use a profile-level pre-restore/post-restore hook", st.name, h.Plugin, kind)
			case strings.TrimSpace(h.Command) == "":
				fail("%s hook must set `command`", st.name)
			}
			if h.Timeout != "" {
				if _, err := ParseHookTimeout(h.Timeout); err != nil {
					fail("%s hook: %s", st.name, err)
				}
			}
		}
	}
	return errors.Join(errs...)
}
