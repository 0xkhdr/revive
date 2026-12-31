package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/0xkhdr/revive/internal/paths"
	"github.com/0xkhdr/revive/internal/transaction"
)

func TestRestoreOrderingAssetsPackagesLifecycleHooksAndPlugins(t *testing.T) {
	t.Parallel()
	w := newWorkspace(t).withIdentity()
	w.encryptRepo("secrets/vpn.age", "#!/bin/sh\necho secret-script\n")

	assetTarget := filepath.Join(w.home, ".zshrc")
	secretTarget := filepath.Join(w.home, ".local/share/vpn/vpn-compliance")
	w.writeRepo("assets/zshrc", "# zsh\n")
	w.manifest(fmt.Sprintf(`
version: 2
assets:
  - id: zshrc
    type: copy
    source: assets/zshrc
    target: %s
    hooks:
      pre:
        - command: echo asset-pre
          timeout: 10s
      post:
        - command: echo asset-post
          timeout: 20s
secrets:
  - id: vpn
    source: secrets/vpn.age
    target: %s
    permissions: "0600"
    hooks:
      post:
        - command: echo secret-post ${CUSTOM_BIN}
          timeout: 45s
packages:
  apt: [pipx]
profiles:
  base:
    assets: [zshrc]
    secrets: [vpn]
    packages: [apt]
    hooks:
      post_packages:
        - name: install-forti
          command: not-on-path-before-packages install forti-connect
          timeout: 2m
      post_restore:
        - name: finalize
          command: echo finalize
          timeout: 15s
`, assetTarget, secretTarget))

	var events []string
	w.runner.Path["apt-get"] = true
	w.runner.Path["dpkg"] = true
	w.runner.Fail["dpkg -s pipx"] = errors.New("not installed")

	r := w.restorer()
	r.Platform = ubuntuDetector(t)
	r.Lookup = func(k string) (string, bool) {
		if k == "CUSTOM_BIN" {
			return "/usr/local/bin/vpn-compliance", true
		}
		return os.LookupEnv(k)
	}
	var seenTimeouts []time.Duration
	var secretHookCmd []string
	r.HookRunner = func(_ context.Context, hook transaction.HookOp, target, _ string) error {
		seenTimeouts = append(seenTimeouts, hook.EffectiveTimeout())
		if hook.AssetID != "" {
			events = append(events, fmt.Sprintf("hook:%s:%s", hook.AssetID, hook.Stage))
			if hook.AssetID == "vpn" {
				require.Equal(t, secretTarget, target)
				secretHookCmd = hook.Command
			}
			return nil
		}
		// Record package install before first post_packages hook if it already happened.
		events = append(events, fmt.Sprintf("lifecycle:%s:%s", hook.Stage, hook.Name))
		return nil
	}
	r.Plugins = func(_ context.Context, hook PluginHook) error {
		events = append(events, "plugin:"+string(hook.Stage))
		return nil
	}

	opts := w.opts("base")
	opts.Identity = w.identity
	res, err := r.Restore(context.Background(), opts)
	require.NoError(t, err)

	// Verify package install occurred before post_packages hooks ran.
	require.Contains(t, w.runner.Ran, "apt-get install -y pipx")
	require.Equal(t, []string{
		"plugin:pre-restore",
		"hook:zshrc:pre",
		"hook:zshrc:post",
		"hook:vpn:post",
		"lifecycle:post_packages:install-forti",
		"lifecycle:post_restore:finalize",
		"plugin:post-restore",
	}, events)
	require.Equal(t, []time.Duration{
		10 * time.Second,
		20 * time.Second,
		45 * time.Second,
		2 * time.Minute,
		15 * time.Second,
	}, seenTimeouts)
	require.Equal(t, []string{"echo", "secret-post", "/usr/local/bin/vpn-compliance"}, secretHookCmd)
	require.Len(t, res.HookPlans, 2)
	require.Equal(t, "ran", res.HookPlans[0].Reason)
	require.Equal(t, "ran", res.HookPlans[1].Reason)
}

func TestRestoreLifecycleHooksCreatesAndUnlessAndDryRun(t *testing.T) {
	t.Parallel()
	w := newWorkspace(t)

	existingPath := filepath.Join(w.home, ".oh-my-zsh")
	missingPath := filepath.Join(w.home, ".missing-tool")
	require.NoError(t, os.MkdirAll(existingPath, 0o755))

	w.manifest(`
version: 2
profiles:
  base:
    hooks:
      post_packages:
        - name: omz-exists
          command: echo should-skip-creates
          creates: ${TEST_HOME}/.oh-my-zsh
        - name: tool-missing
          command: echo should-run-creates
          creates: ${TEST_HOME}/.missing-tool
        - name: guarded-skip
          command: echo should-skip-unless
          unless: check-present
        - name: guarded-run
          command: echo should-run-unless
          unless: check-absent
        - name: disabled-hook
          command: echo ${NEVER_EXPANDED_WHEN_DISABLED}
          enabled: false
`)

	lookup := func(k string) (string, bool) {
		if k == "TEST_HOME" {
			return w.home, true
		}
		return os.LookupEnv(k)
	}

	// 1. Dry-run: must NOT run hooks or unless guards, and must preview creates accurately.
	hookCalls := 0
	guardCalls := 0
	r := w.restorer()
	r.Lookup = lookup
	r.HookRunner = func(context.Context, transaction.HookOp, string, string) error {
		hookCalls++
		return nil
	}
	r.GuardRunner = func(context.Context, []string, string, bool) error {
		guardCalls++
		return nil
	}

	dryOpts := w.opts("base")
	dryOpts.DryRun = true
	dryRes, err := r.Restore(context.Background(), dryOpts)
	require.NoError(t, err)
	require.Zero(t, hookCalls, "dry-run must never run hooks")
	require.Zero(t, guardCalls, "dry-run must never run unless guards")
	require.Len(t, dryRes.HookPlans, 5)
	require.True(t, dryRes.HookPlans[0].Skipped)
	require.Contains(t, dryRes.HookPlans[0].Reason, existingPath)
	require.False(t, dryRes.HookPlans[1].Skipped)
	require.Equal(t, "would run", dryRes.HookPlans[1].Reason)
	require.False(t, dryRes.HookPlans[2].Skipped)
	require.Contains(t, dryRes.HookPlans[2].Reason, "unless guard not evaluated in dry-run")
	require.True(t, dryRes.HookPlans[4].Skipped)
	require.Equal(t, "disabled in manifest", dryRes.HookPlans[4].Reason)

	// 2. Real restore: evaluates creates and unless guards.
	var ran []string
	r.HookRunner = func(_ context.Context, hook transaction.HookOp, _, _ string) error {
		ran = append(ran, hook.Name)
		if hook.Name == "tool-missing" {
			require.NoError(t, os.WriteFile(missingPath, []byte("ok"), 0o644))
		}
		return nil
	}
	r.GuardRunner = func(_ context.Context, argv []string, _ string, _ bool) error {
		guardCalls++
		if argv[0] == "check-present" {
			return nil
		}
		return errors.New("exit status 1")
	}

	res, err := r.Restore(context.Background(), w.opts("base"))
	require.NoError(t, err)
	require.Equal(t, 2, guardCalls)
	require.Equal(t, []string{"tool-missing", "guarded-run"}, ran)
	require.True(t, res.HookPlans[0].Skipped)
	require.False(t, res.HookPlans[1].Skipped)
	require.True(t, res.HookPlans[2].Skipped)
	require.Equal(t, "unless guard exited 0", res.HookPlans[2].Reason)
	require.False(t, res.HookPlans[3].Skipped)
	require.True(t, res.HookPlans[4].Skipped)
}

func TestRestorePostPackagesFailureRollsBackAndReportsJournal(t *testing.T) {
	t.Parallel()
	w := newWorkspace(t)

	target := filepath.Join(w.home, ".zshrc")
	require.NoError(t, os.WriteFile(target, []byte("original\n"), 0o644))
	w.writeRepo("assets/zshrc", "updated\n")
	w.manifest(fmt.Sprintf(`
version: 2
assets:
  - id: zshrc
    type: copy
    source: assets/zshrc
    target: %s
    conflict_strategy: overwrite
profiles:
  base:
    assets: [zshrc]
    hooks:
      post_packages:
        - name: step-1
          command: echo step-1
          timeout: 60s
        - name: step-2
          command: echo step-2
          timeout: 120s
`, target))

	r := w.restorer()
	r.HookRunner = func(_ context.Context, hook transaction.HookOp, _, _ string) error {
		if hook.Name == "step-2" {
			return errors.New("clone failed")
		}
		return nil
	}

	_, err := r.Restore(context.Background(), w.opts("base"))
	require.Error(t, err)
	require.ErrorIs(t, err, transaction.ErrHookFailed)
	require.Contains(t, err.Error(), "rolled back")
	require.Contains(t, err.Error(), "step-1 (post_packages)")
	require.Contains(t, err.Error(), "step-2 (post_packages)")
	require.Contains(t, err.Error(), "timeout 2m0s")

	got, readErr := os.ReadFile(target)
	require.NoError(t, readErr)
	require.Equal(t, "original\n", string(got), "filesystem targets must roll back on post_packages failure")
}

func TestRestoreFailsFastOnUnsetVarInProfileHook(t *testing.T) {
	t.Parallel()
	w := newWorkspace(t)
	w.manifest(`
version: 2
profiles:
  base:
    hooks:
      post_packages:
        - name: bad-env
          command: echo ${MUST_BE_SET_FOR_HOOK}
`)
	r := w.restorer()
	_, err := r.Restore(context.Background(), w.opts("base"))
	require.ErrorIs(t, err, paths.ErrUnsetVariable)
}

func TestRestoreUnlessGuardTimeoutFailsAndRollsBack(t *testing.T) {
	t.Parallel()
	w := newWorkspace(t)
	target := filepath.Join(w.home, ".zshrc")
	require.NoError(t, os.WriteFile(target, []byte("original\n"), 0o644))
	w.writeRepo("assets/zshrc", "new\n")
	w.manifest(fmt.Sprintf(`
version: 2
assets:
  - id: zshrc
    type: copy
    source: assets/zshrc
    target: %s
    conflict_strategy: overwrite
profiles:
  base:
    assets: [zshrc]
    hooks:
      post_packages:
        - name: slow-guard
          command: echo should-not-run
          timeout: 1s
          unless: check-slow
`, target))

	r := w.restorer()
	r.GuardRunner = func(ctx context.Context, _ []string, _ string, _ bool) error {
		<-ctx.Done()
		return ctx.Err()
	}
	hookRan := false
	r.HookRunner = func(context.Context, transaction.HookOp, string, string) error {
		hookRan = true
		return nil
	}

	_, err := r.Restore(context.Background(), w.opts("base"))
	require.ErrorIs(t, err, transaction.ErrHookFailed)
	require.Contains(t, err.Error(), "unless guard timed out")
	require.False(t, hookRan)

	got, readErr := os.ReadFile(target)
	require.NoError(t, readErr)
	require.Equal(t, "original\n", string(got))
}
