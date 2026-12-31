package doctor

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xkhdr/revive/internal/platform"
)

func TestDoctorChecksProfileAndSecretHooks(t *testing.T) {
	t.Parallel()

	t.Run("post_packages missing tool is info when packages are declared and warning when none are", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.d.Platform = &platform.Detector{
			GOOS:   "linux",
			GOARCH: "amd64",
			LookPath: func(name string) (string, error) {
				if name == "apt-get" || name == "dpkg" || name == "sh" {
					return "/usr/bin/" + name, nil
				}
				return "", exec.ErrNotFound
			},
		}
		f.write("manifest.lock", `{"entries":{},"rendered_checksums":{}}`)
		f.write("secrets/vpn.age", "ciphertext")
		f.write("manifest.yaml", `
version: 2
secrets:
  - id: vpn
    source: secrets/vpn.age
    target: ${HOME}/.local/share/vpn/vpn-compliance
    hooks:
      post:
        - command: missing-secret-bin ${HOME}/.local/share/vpn/vpn-compliance
packages:
  apt: [pipx]
profiles:
  with_pkgs:
    secrets: [vpn]
    packages: [apt]
    hooks:
      post_packages:
        - name: install-forti
          command: pipx install forti-connect
          creates: ${UNSET_CREATES_VAR}/.local/bin/forti-connect
          unless: "echo 'unterminated"
        - name: disabled-bad
          command: "echo 'unterminated"
          enabled: false
`)
		f.d.Profiles = []string{"with_pkgs"}
		report := f.d.Run()
		require.True(t, report.Healthy)

		hookIssues := issues(report, CategoryHookCommand)
		joined := strings.Join(hookIssues, "\n")
		require.Contains(t, joined, "missing-secret-bin")
		require.Contains(t, joined, `profile post_packages hook "install-forti" command "pipx" is not currently on PATH (may be installed during package setup)`)
		require.Contains(t, joined, "UNSET_CREATES_VAR")
		require.Contains(t, joined, "unless guard could not be parsed")
		require.NotContains(t, joined, "disabled-bad", "disabled hooks are skipped")

		// Specifically check Info severity for pipx when packages exist.
		var pipxSeverity Severity
		for _, issue := range report.Issues {
			if strings.Contains(issue.Message, `command "pipx"`) {
				pipxSeverity = issue.Severity
			}
		}
		require.Equal(t, Info, pipxSeverity)
	})

	t.Run("missing profile hook tool without packages is a warning", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.d.Platform = &platform.Detector{
			GOOS:     "linux",
			GOARCH:   "amd64",
			LookPath: func(string) (string, error) { return "", exec.ErrNotFound },
		}
		f.write("manifest.lock", `{"entries":{},"rendered_checksums":{}}`)
		f.write("manifest.yaml", `
version: 2
profiles:
  bare:
    hooks:
      post_restore:
        - name: run-missing
          command: no-such-binary-xyz
`)
		f.d.Profiles = []string{"bare"}
		report := f.d.Run()
		require.Equal(t, Warning, severityOf(report, CategoryHookCommand))
		require.Contains(t, strings.Join(issues(report, CategoryHookCommand), "\n"), "no-such-binary-xyz")
	})
}
