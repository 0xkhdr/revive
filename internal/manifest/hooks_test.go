package manifest

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestParseHookTimeout(t *testing.T) {
	t.Parallel()

	for in, want := range map[string]time.Duration{
		"":        DefaultHookTimeout,
		"  ":      DefaultHookTimeout,
		"1s":      time.Second,
		"30s":     30 * time.Second,
		"120s":    120 * time.Second,
		"2m":      2 * time.Minute,
		"1m30s":   90 * time.Second,
		"30m":     30 * time.Minute,
		" 45s \t": 45 * time.Second,
	} {
		got, err := ParseHookTimeout(in)
		require.NoError(t, err, in)
		require.Equal(t, want, got, in)
	}

	for _, bad := range []string{"0s", "-5s", "500ms", "31m", "2h", "120", "soon"} {
		_, err := ParseHookTimeout(bad)
		require.Error(t, err, bad)
	}
}

func TestAssetAndSecretHooksValidation(t *testing.T) {
	t.Parallel()

	raw := []byte(`
version: 2
assets:
  - id: zshrc
    source: assets/zshrc
    target: ${HOME}/.zshrc
    hooks:
      pre:
        - command: echo pre
          timeout: 15s
      post:
        - command: echo post
          timeout: 2m
secrets:
  - id: vpn
    source: secrets/vpn.age
    target: ${HOME}/.local/share/vpn/vpn-compliance
    permissions: "0600"
    hooks:
      post:
        - command: sudo install -m 755 ${HOME}/.local/share/vpn/vpn-compliance /usr/local/bin/vpn-compliance
          timeout: 45s
profiles:
  base:
    assets: [zshrc]
    secrets: [vpn]
`)
	m, err := Parse(raw)
	require.NoError(t, err)
	require.Equal(t, 15*time.Second, m.Assets[0].Hooks.Pre[0].EffectiveTimeout())
	require.Equal(t, 2*time.Minute, m.Assets[0].Hooks.Post[0].EffectiveTimeout())
	require.Len(t, m.Secrets[0].Hooks.Post, 1)
	require.Equal(t, 45*time.Second, m.Secrets[0].Hooks.Post[0].EffectiveTimeout())

	// Secret.Asset() preserves hooks for the engine.
	asAsset := m.Secrets[0].Asset()
	require.Equal(t, m.Secrets[0].Hooks, asAsset.Hooks)
}

func TestAssetAndSecretHooksRejectInvalidCases(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"asset bad timeout": `
version: 2
assets:
  - id: a
    source: assets/a
    target: /tmp/a
    hooks:
      post: [{command: "true", timeout: "0s"}]
profiles: {base: {assets: [a]}}
`,
		"asset numeric timeout rejected by strict yaml": `
version: 2
assets:
  - id: a
    source: assets/a
    target: /tmp/a
    hooks:
      post: [{command: "true", timeout: 120}]
profiles: {base: {assets: [a]}}
`,
		"secret plugin hook rejected": `
version: 2
secrets:
  - id: s
    source: secrets/s.age
    target: /tmp/s
    hooks:
      post: [{plugin: notify}]
profiles: {base: {secrets: [s]}}
`,
		"secret empty command rejected": `
version: 2
secrets:
  - id: s
    source: secrets/s.age
    target: /tmp/s
    hooks:
      pre: [{timeout: "10s"}]
profiles: {base: {secrets: [s]}}
`,
		"secret timeout above max rejected": `
version: 2
secrets:
  - id: s
    source: secrets/s.age
    target: /tmp/s
    hooks:
      post: [{command: "true", timeout: "1h"}]
profiles: {base: {secrets: [s]}}
`,
	}

	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := Parse([]byte(body))
			require.ErrorIs(t, err, ErrValidation)
		})
	}
}

func TestProfileHooksValidation(t *testing.T) {
	t.Parallel()

	raw := []byte(`
version: 2
profiles:
  base:
    hooks:
      post_packages:
        - name: install oh-my-zsh
          command: sh -c "git clone --depth=1 https://github.com/ohmyzsh/ohmyzsh.git \"$HOME/.oh-my-zsh\""
          timeout: 120s
          creates: ${HOME}/.oh-my-zsh
        - name: install forti-connect
          command: pipx install forti-connect
          unless: which forti-connect
      post_restore:
        - name: install oh-my-zsh
          command: echo same-name-different-stage-is-ok
          enabled: false
`)
	m, err := Parse(raw)
	require.NoError(t, err)
	hooks := m.Profiles["base"].Hooks
	require.True(t, hooks.HasAny())
	require.Len(t, hooks.PostPackages, 2)
	require.Equal(t, 120*time.Second, hooks.PostPackages[0].EffectiveTimeout())
	require.True(t, hooks.PostPackages[0].IsEnabled())
	require.Equal(t, DefaultHookTimeout, hooks.PostPackages[1].EffectiveTimeout())
	require.Len(t, hooks.PostRestore, 1)
	require.False(t, hooks.PostRestore[0].IsEnabled())
}

func TestProfileHooksRejectInvalidCases(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"missing name": `
version: 2
profiles:
  base:
    hooks:
      post_packages:
        - command: echo hi
`,
		"missing command": `
version: 2
profiles:
  base:
    hooks:
      post_packages:
        - name: empty
`,
		"duplicate name in same stage": `
version: 2
profiles:
  base:
    hooks:
      post_packages:
        - name: dup
          command: echo 1
        - name: dup
          command: echo 2
`,
		"invalid timeout": `
version: 2
profiles:
  base:
    hooks:
      post_restore:
        - name: bad
          command: echo hi
          timeout: -10s
`,
		"unknown stage rejected strictly": `
version: 2
profiles:
  base:
    hooks:
      pre_packages:
        - name: nope
          command: echo hi
`,
		"blank creates rejected": `
version: 2
profiles:
  base:
    hooks:
      post_packages:
        - name: blank
          command: echo hi
          creates: "   "
`,
		"blank unless rejected": `
version: 2
profiles:
  base:
    hooks:
      post_packages:
        - name: blank
          command: echo hi
          unless: "   "
`,
	}

	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := Parse([]byte(body))
			require.ErrorIs(t, err, ErrValidation)
		})
	}
}
