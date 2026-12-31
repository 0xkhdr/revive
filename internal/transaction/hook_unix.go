//go:build unix

package transaction

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/0xkhdr/revive/internal/scrub"
)

const (
	// hookKillGraceDelay bounds how long Wait blocks after killing a hook's process group so an
	// orphaned descendant holding pipes open cannot defeat the hook timeout.
	hookKillGraceDelay = time.Second
	// maxHookErrorOutput caps combined output attached to an error message.
	maxHookErrorOutput = 8 * 1024
)

// ExecHook runs a hook's argv directly — never through a shell. Word splitting happened at plan
// time; handing the string to `sh -c` here would reintroduce every injection the splitting
// avoided.
func ExecHook(ctx context.Context, hook HookOp, target, txID string) error {
	if len(hook.Command) == 0 {
		return fmt.Errorf("%w: hook %q has an empty command", ErrHookFailed, hook.Label())
	}

	argv := prepareHookArgv(hook.Command, hook.Headless)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	if hook.RepoDir != "" {
		cmd.Dir = hook.RepoDir
	}

	env := append(os.Environ(),
		"RV_TX_ID="+txID,
		"RV_HOOK_STAGE="+hook.Stage,
	)
	if hook.AssetID != "" {
		env = append(env,
			"RV_ASSET_ID="+hook.AssetID,
			"RV_ASSET_TARGET="+target,
		)
	}
	if hook.Name != "" {
		env = append(env, "RV_HOOK_NAME="+hook.Name)
	}
	if hook.RepoDir != "" {
		env = append(env, "RV_REPO_DIR="+hook.RepoDir)
	}
	if len(hook.Profiles) > 0 {
		env = append(env, "RV_PROFILES="+strings.Join(hook.Profiles, ","))
	}
	if hook.Headless {
		env = append(env, "RV_HEADLESS=1")
	}
	cmd.Env = env

	isolateHookProcess(cmd, argv[0], hook.Headless)

	out, err := cmd.CombinedOutput()
	if err != nil {
		cleaned := scrubHookOutput(out)
		if cleaned == "" {
			return fmt.Errorf("%s: %w", argv[0], err)
		}
		return fmt.Errorf("%s: %w: %s", argv[0], err, cleaned)
	}
	return nil
}

// prepareHookArgv ensures explicit `sudo` commands cannot hang waiting for a password in
// --headless mode by injecting `-n` when not already specified.
func prepareHookArgv(command []string, headless bool) []string {
	if !headless || len(command) == 0 || filepath.Base(command[0]) != "sudo" {
		return command
	}
	for _, arg := range command[1:] {
		if arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "-") {
			break
		}
		if arg == "-n" || arg == "--non-interactive" {
			return command
		}
	}
	out := make([]string, 0, len(command)+1)
	out = append(out, command[0], "-n")
	out = append(out, command[1:]...)
	return out
}

// isolateHookProcess configures process-group cleanup on timeout/cancellation.
//
// In --headless mode, Setsid detaches the child from any controlling terminal (so sudo fails fast
// instead of blocking) and creates a new process group for whole-tree termination.
// In interactive mode, Setpgid isolates normal commands; direct `sudo` invocations keep the
// caller's process group so interactive /dev/tty password prompts do not stop on SIGTTIN.
func isolateHookProcess(cmd *exec.Cmd, bin string, headless bool) {
	switch {
	case headless:
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	case filepath.Base(bin) != "sudo":
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	default:
		return
	}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = hookKillGraceDelay
}

func scrubHookOutput(raw []byte) string {
	text := scrub.Scrub(string(raw))
	if len(text) > maxHookErrorOutput {
		text = "...(truncated)...\n" + text[len(text)-maxHookErrorOutput:]
	}
	return strings.TrimSpace(text)
}

// ExecGuard runs an idempotency guard command (`unless`) directly without a shell, using the same
// process-group isolation and headless protections as ExecHook.
func ExecGuard(ctx context.Context, argv []string, repoDir string, headless bool) error {
	if len(argv) == 0 {
		return fmt.Errorf("%w: empty guard command", ErrHookFailed)
	}
	cmdArgv := prepareHookArgv(slices.Clone(argv), headless)
	cmd := exec.CommandContext(ctx, cmdArgv[0], cmdArgv[1:]...)
	if repoDir != "" {
		cmd.Dir = repoDir
	}
	isolateHookProcess(cmd, cmdArgv[0], headless)
	_, err := cmd.CombinedOutput()
	return err
}

// lookPath resolves a hook's argv[0] so a typo fails during validation rather than halfway
// through the mutations.
func lookPath(name string) (string, error) { return exec.LookPath(name) }

// unixAccessWritable reports whether the current process can write to path. os.Access is the
// honest check: a mode alone does not account for ownership or ACLs.
func unixAccessWritable(path string) bool {
	return unix.Access(path, unix.W_OK) == nil
}
