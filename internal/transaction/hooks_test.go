package transaction

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/0xkhdr/revive/internal/paths"
	"github.com/0xkhdr/revive/internal/scrub"
)

func TestExecHookLifecycleEnvAndWorkDir(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	out := filepath.Join(t.TempDir(), "env.txt")

	hook := HookOp{
		Name:     "install-omz",
		Stage:    "post_packages",
		RepoDir:  repo,
		Profiles: []string{"base", "work"},
		Headless: true,
		Command: []string{
			"sh", "-c",
			"printf '%s|%s|%s|%s|%s|%s|%s' \"$RV_HOOK_NAME\" \"$RV_HOOK_STAGE\" \"$RV_TX_ID\" \"$RV_REPO_DIR\" \"$RV_PROFILES\" \"$RV_HEADLESS\" \"$(pwd)\" > " + out,
		},
	}
	require.NoError(t, ExecHook(context.Background(), hook, "", "tx-42"))

	got, err := os.ReadFile(out)
	require.NoError(t, err)
	require.Equal(t, "install-omz|post_packages|tx-42|"+repo+"|base,work|1|"+repo, string(got))
}

func TestPrepareHookArgvHeadlessSudo(t *testing.T) {
	t.Parallel()

	require.Equal(t, []string{"sudo", "-n", "install", "-m", "755", "a", "b"},
		prepareHookArgv([]string{"sudo", "install", "-m", "755", "a", "b"}, true))
	require.Equal(t, []string{"/usr/bin/sudo", "-n", "true"},
		prepareHookArgv([]string{"/usr/bin/sudo", "true"}, true))
	require.Equal(t, []string{"sudo", "-n", "true"},
		prepareHookArgv([]string{"sudo", "-n", "true"}, true), "must not duplicate -n")
	require.Equal(t, []string{"sudo", "--non-interactive", "true"},
		prepareHookArgv([]string{"sudo", "--non-interactive", "true"}, true))
	require.Equal(t, []string{"sudo", "install", "a", "b"},
		prepareHookArgv([]string{"sudo", "install", "a", "b"}, false), "interactive mode stays unchanged")
	require.Equal(t, []string{"git", "clone", "x"},
		prepareHookArgv([]string{"git", "clone", "x"}, true))
}

func TestExecHookScrubsSecretsFromErrorOutput(t *testing.T) {
	// Not parallel: touches process-wide scrub.Default.
	secret := "SUPER-SECRET-TOKEN-987654"
	scrub.RegisterSecret(secret)
	t.Cleanup(scrub.Default.Clear)

	err := ExecHook(context.Background(), HookOp{
		AssetID: "vpn",
		Stage:   "post",
		Command: []string{"sh", "-c", "echo leaked=" + secret + " >&2; exit 1"},
	}, "/tmp/vpn", "tx-1")
	require.Error(t, err)
	require.NotContains(t, err.Error(), secret)
	require.Contains(t, err.Error(), scrub.Redacted)
}

func TestExecHookKillsProcessGroupOnTimeout(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()

	start := time.Now()
	err := ExecHook(ctx, HookOp{
		Name:    "slow-subshell",
		Stage:   "post_packages",
		Command: []string{"sh", "-c", "sleep 30"},
	}, "", "tx-timeout")
	elapsed := time.Since(start)

	require.Error(t, err)
	require.Less(t, elapsed, 3*time.Second, "process-group kill must not wait for orphan sleep 30")
}

func TestRunLifecycleHookEnforcesCustomTimeoutAndFlushesJournal(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	tx := New(Options{
		TxID:  "tx-life",
		Paths: paths.New(filepath.Join(base, "rv-home")),
	})
	require.NoError(t, tx.Snapshot())
	tx.Status = StatusExecuting

	var seenInFlight string
	tx.runner = func(ctx context.Context, hook HookOp, _, _ string) error {
		// While the hook is running, the journal on disk must already record it as running.
		j, err := LoadJournal(tx.JournalPath())
		if err == nil && len(j.ExecutedHooks) == 1 {
			seenInFlight = j.ExecutedHooks[0].Result
		}
		if hook.Name == "timed-out" {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}

	err := tx.RunLifecycleHook(context.Background(), HookOp{
		Name:    "fast",
		Stage:   "post_packages",
		Command: []string{"echo", "ok"},
		Timeout: 2 * time.Minute,
	})
	require.NoError(t, err)
	require.Equal(t, HookRunning, seenInFlight)

	err = tx.RunLifecycleHook(context.Background(), HookOp{
		Name:    "timed-out",
		Stage:   "post_restore",
		Command: []string{"sleep", "5"},
		Timeout: 30 * time.Millisecond,
	})
	require.ErrorIs(t, err, ErrHookFailed)
	require.Contains(t, err.Error(), "timed out")

	j, err := LoadJournal(tx.JournalPath())
	require.NoError(t, err)
	require.Len(t, j.ExecutedHooks, 2)
	require.Equal(t, "fast", j.ExecutedHooks[0].Name)
	require.Equal(t, "2m0s", j.ExecutedHooks[0].Timeout)
	require.Equal(t, HookOK, j.ExecutedHooks[0].Result)
	require.Equal(t, "timed-out", j.ExecutedHooks[1].Name)
	require.Equal(t, "30ms", j.ExecutedHooks[1].Timeout)
	require.Equal(t, HookTimedOut, j.ExecutedHooks[1].Result)
}

func TestRunLifecycleHookRecordsFailure(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	tx := New(Options{
		TxID:  "tx-fail",
		Paths: paths.New(filepath.Join(base, "rv-home")),
		Runner: func(context.Context, HookOp, string, string) error {
			return errors.New("exit status 2")
		},
	})
	require.NoError(t, tx.Snapshot())
	tx.Status = StatusExecuting

	err := tx.RunLifecycleHook(context.Background(), HookOp{
		Name:    "broken",
		Stage:   "post_packages",
		Command: []string{"false"},
		Timeout: 45 * time.Second,
	})
	require.ErrorIs(t, err, ErrHookFailed)
	require.Len(t, tx.ExecutedHooks, 1)
	require.Equal(t, HookFailed, tx.ExecutedHooks[0].Result)
	require.Equal(t, "broken", tx.ExecutedHooks[0].Label())
	require.Equal(t, "45s", tx.ExecutedHooks[0].Timeout)
}
