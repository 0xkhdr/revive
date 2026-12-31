package cli

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
)

//go:embed templates/manifest.yaml
var starterManifest string

//go:embed templates/SKILL.md
var skillTemplate string

// manifestNames are the files whose presence means "this is already a workspace".
var manifestNames = []string{"manifest.yaml", "manifest-build.yaml", "manifest-restore.yaml"}

func newInitCommand(env *Env) *cobra.Command {
	return &cobra.Command{
		Use:   "init",
		Short: "Scaffold a new workspace in the current directory",
		RunE: func(*cobra.Command, []string) error {
			return env.runInit()
		},
	}
}

func (e *Env) runInit() error {
	// Refusing over an existing workspace is the whole safety property here: scaffolding on top
	// of a real manifest would overwrite the user's declaration.
	for _, name := range manifestNames {
		if _, err := os.Stat(filepath.Join(e.WorkDir, name)); err == nil {
			return fmt.Errorf("%w: %s already exists, so this is already a workspace", ErrUsage, name)
		}
	}

	skillsDir := filepath.Join(e.WorkDir, ".agents", "skills", "rv")
	for _, dir := range []string{"assets", "secrets", "machine"} {
		if err := os.MkdirAll(filepath.Join(e.WorkDir, dir), 0o755); err != nil {
			return fmt.Errorf("creating %s: %w", dir, err)
		}
	}
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		return fmt.Errorf("creating the agent skills directory: %w", err)
	}

	manifestPath := filepath.Join(e.WorkDir, "manifest.yaml")
	if err := os.WriteFile(manifestPath, []byte(starterManifest), 0o644); err != nil {
		return fmt.Errorf("writing manifest.yaml: %w", err)
	}
	if err := os.WriteFile(filepath.Join(skillsDir, "SKILL.md"), []byte(skillTemplate), 0o644); err != nil {
		return fmt.Errorf("writing the agent skill: %w", err)
	}

	e.heading("Workspace created")
	e.item("manifest.yaml          your declaration")
	e.item("assets/                plaintext files to manage")
	e.item("secrets/               age-encrypted files")
	e.item("machine/               per-host overrides")
	e.item(".agents/skills/rv/     agent skill documentation")
	e.line("")
	e.heading("Next steps")
	e.item("add a file under assets/ and declare it in manifest.yaml")
	e.item("rv secret keygen --output %s", e.Paths.IdentityFile)
	e.item("rv doctor")
	e.item("rv restore base --dry-run")
	return nil
}
