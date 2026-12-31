package transaction

import "time"

// Operation types.
const (
	OpTypeCopy    = "copy"
	OpTypeSymlink = "symlink"
	OpTypeChmod   = "chmod"
	OpTypeDelete  = "delete"
	OpTypeHook    = "hook"
)

// Source is what a copy operation copies: a path on disk, or literal bytes. It is a sum type,
// not `any`, so an unhandled case is a compile error rather than a runtime surprise.
type Source interface{ isSource() }

// SourcePath copies from a file or directory in the repo.
type SourcePath struct{ Path string }

// SourceBytes copies literal content: decrypted secrets and rendered templates. Zero the slice
// once the transaction is done with it.
type SourceBytes struct{ Data []byte }

func (SourcePath) isSource()  {}
func (SourceBytes) isSource() {}

// HookOp is a planned hook (per-asset/secret or profile lifecycle), already word-split at plan
// time so a quoting error fails before anything is snapshotted.
type HookOp struct {
	AssetID  string
	Name     string // set for profile lifecycle hooks
	Stage    string // pre | post | post_packages | post_restore
	Command  []string
	Timeout  time.Duration // <= 0 falls back to HookTimeout
	RepoDir  string        // optional working directory / RV_REPO_DIR for lifecycle hooks
	Profiles []string      // optional RV_PROFILES for lifecycle hooks
	Headless bool
}

// EffectiveTimeout returns the hook's configured timeout, or HookTimeout when unset.
func (h HookOp) EffectiveTimeout() time.Duration {
	if h.Timeout > 0 {
		return h.Timeout
	}
	return HookTimeout
}

// Label returns a human-readable identifier for logs, journals, and error messages.
func (h HookOp) Label() string {
	switch {
	case h.AssetID != "" && h.Name != "":
		return h.AssetID + "/" + h.Name
	case h.AssetID != "":
		return h.AssetID
	case h.Name != "":
		return h.Name
	default:
		return "hook"
	}
}

// Operation is one planned filesystem mutation, or one planned hook.
type Operation struct {
	Type        string
	Target      string // absolute; for a hook, the asset target it brackets
	Source      Source // nil for chmod, delete and hook
	Permissions string
	Owner       *string
	Hook        *HookOp // non-nil iff Type == OpTypeHook
}
