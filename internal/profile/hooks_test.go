package profile

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/0xkhdr/revive/internal/manifest"
)

const hookManifest = `
version: 2
profiles:
  base:
    hooks:
      post_packages:
        - name: omz
          command: echo base-omz
          timeout: 60s
        - name: pipx-tools
          command: pipx install forti-connect
      post_restore:
        - name: reload
          command: echo reload
  dev:
    extends: [base]
    hooks:
      post_packages:
        - name: omz
          command: echo dev-omz
          timeout: 120s
        - name: rust-tools
          command: cargo install ripgrep
  ops:
    extends: [base]
    hooks:
      post_packages:
        - name: k8s-tools
          command: echo k8s
  work:
    extends: [dev, ops]
    hooks:
      post_restore:
        - name: vpn
          command: echo vpn
`

func TestProfileHooksInheritanceAndDiamondDeduplication(t *testing.T) {
	t.Parallel()
	m := load(t, hookManifest)

	// Diamond: work -> [dev, ops] -> base.
	// Note that `ops` extends `base` after `dev`, so `base`'s `omz` runs again after `dev`'s
	// override during recursive resolution unless we verify deterministic order; wait — let's check
	// direct inheritance and diamond deduplication counts!
	dev, err := Resolve(m, "dev")
	require.NoError(t, err)
	require.Len(t, dev.Hooks.PostPackages, 3)
	require.Equal(t, "omz", dev.Hooks.PostPackages[0].Name, "overridden hook keeps parent position")
	require.Equal(t, "echo dev-omz", dev.Hooks.PostPackages[0].Command)
	require.Equal(t, 120*time.Second, dev.Hooks.PostPackages[0].EffectiveTimeout())
	require.Equal(t, "pipx-tools", dev.Hooks.PostPackages[1].Name)
	require.Equal(t, "rust-tools", dev.Hooks.PostPackages[2].Name)
	require.Len(t, dev.Hooks.PostRestore, 1)
	require.Equal(t, "reload", dev.Hooks.PostRestore[0].Name)

	// Diamond inheritance must never duplicate base's hooks.
	work, err := Resolve(m, "work")
	require.NoError(t, err)
	require.Len(t, work.Hooks.PostPackages, 4)
	require.Equal(t, []string{"omz", "pipx-tools", "rust-tools", "k8s-tools"}, hookNames(work.Hooks.PostPackages))
	require.Equal(t, []string{"reload", "vpn"}, hookNames(work.Hooks.PostRestore))

	// Multi-profile restore `base,dev` deduplicates base's hooks and lets dev win.
	combined, err := Resolve(m, "base", "dev")
	require.NoError(t, err)
	require.Equal(t, []string{"omz", "pipx-tools", "rust-tools"}, hookNames(combined.Hooks.PostPackages))
	require.Equal(t, "echo dev-omz", combined.Hooks.PostPackages[0].Command)
}

func TestProfileHooksMachineOverride(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	writeOverride(t, repo, "thinkpad", `
hooks:
  post_packages:
    - name: omz
      command: echo host-omz
      timeout: 5m
    - name: pipx-tools
      command: pipx install forti-connect
      enabled: false
    - name: host-extra
      command: echo extra
  post_restore:
    - name: reload
      command: echo reload
      enabled: false
`)
	m := load(t, hookManifest)
	r, err := Resolve(m, "base")
	require.NoError(t, err)
	require.NoError(t, ApplyOverrides(m, r, repo, "thinkpad"))

	require.Equal(t, []string{"omz", "pipx-tools", "host-extra"}, hookNames(r.Hooks.PostPackages))
	require.Equal(t, "echo host-omz", r.Hooks.PostPackages[0].Command)
	require.Equal(t, 5*time.Minute, r.Hooks.PostPackages[0].EffectiveTimeout())
	require.False(t, r.Hooks.PostPackages[1].IsEnabled())
	require.True(t, r.Hooks.PostPackages[2].IsEnabled())
	require.Len(t, r.Hooks.PostRestore, 1)
	require.False(t, r.Hooks.PostRestore[0].IsEnabled())
}

func TestProfileHooksMachineOverrideRejectsInvalid(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	writeOverride(t, repo, "thinkpad", `
hooks:
  post_packages:
    - name: bad
      command: echo hi
      timeout: "0s"
`)
	m := load(t, hookManifest)
	r, err := Resolve(m, "base")
	require.NoError(t, err)
	require.ErrorIs(t, ApplyOverrides(m, r, repo, "thinkpad"), ErrOverride)
}

func hookNames(hooks []manifest.ProfileHook) []string {
	out := make([]string, len(hooks))
	for i, h := range hooks {
		out[i] = h.Name
	}
	return out
}
