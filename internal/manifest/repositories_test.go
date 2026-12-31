package manifest

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRepositoriesDefaultsAndValidation(t *testing.T) {
	t.Parallel()
	m, err := Parse([]byte(`
version: 2
repositories:
  apt:
    - name: docker
      uri: https://download.docker.com/linux/{distro}
      suites: ["{codename}"]
      components: [stable]
      key_url: https://download.docker.com/linux/{distro}/gpg
      key_sha256: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
      key_fingerprint: "9DC8 5822 9FC7 DD38 854A E2D8 8D81 803C 0EBF CD88"
  flatpak:
    - name: flathub
      url: https://dl.flathub.org/repo/flathub.flatpakrepo
  brew:
    - tap: hashicorp/tap
      url: https://github.com/hashicorp/homebrew-tap
  dnf:
    - name: docker-ce
      repo_url: https://download.docker.com/linux/fedora/docker-ce.repo
    - name: ghostty
      copr: "@group/ghostty"
packages:
  flatpak:
    - org.gimp.GIMP
    - flathub:org.mozilla.firefox
profiles:
  base:
    packages: [apt, flatpak, brew, dnf]
`))
	require.NoError(t, err)

	require.Len(t, m.Repositories.Apt, 1)
	apt := m.Repositories.Apt[0]
	require.Equal(t, []string{"deb"}, apt.Types, "types defaults to [deb]")
	require.Equal(t, "/etc/apt/keyrings/docker.asc", apt.Keyring, "keyring defaults to /etc/apt/keyrings/<name>.asc")
	require.Equal(t, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", apt.KeySHA256)
	require.Equal(t, "9DC858229FC7DD38854AE2D88D81803C0EBFCD88", apt.KeyFingerprint)
	require.True(t, apt.IsEnabled())

	require.Len(t, m.Repositories.Flatpak, 1)
	require.Equal(t, "user", m.Repositories.Flatpak[0].Scope, "flatpak scope defaults to user")
	require.Equal(t, "user", m.Repositories.Flatpak[0].EffectiveScope())

	require.Len(t, m.Repositories.Brew, 1)
	require.Equal(t, "hashicorp/tap", m.Repositories.Brew[0].Tap)

	require.Len(t, m.Repositories.Dnf, 2)
	require.True(t, m.Repositories.Dnf[0].IsEnabled())
	require.Equal(t, "@group/ghostty", m.Repositories.Dnf[1].Copr)

	require.True(t, m.Repositories.HasAny())
	require.False(t, (Repositories{}).HasAny())
	require.Equal(t, 0, m.Repositories.CountFor("snap"))
	require.Equal(t, "user", (FlatpakRemote{}).EffectiveScope())

	remote, ref, ok := ParseFlatpakRef("flathub:org.mozilla.firefox")
	require.True(t, ok)
	require.Equal(t, "flathub", remote)
	require.Equal(t, "org.mozilla.firefox", ref)

	remote, ref, ok = ParseFlatpakRef("org.gimp.GIMP")
	require.False(t, ok)
	require.Empty(t, remote)
	require.Equal(t, "org.gimp.GIMP", ref)
}

func TestRepositoriesValidationRejectsInvalidSpecs(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		yaml    string
		wantMsg string
	}{
		"apt http uri": {
			yaml:    "repositories:\n  apt:\n    - {name: x, uri: http://example.com, suites: [noble], components: [main]}\n",
			wantMsg: "https://",
		},
		"apt http key_url": {
			yaml:    "repositories:\n  apt:\n    - {name: x, uri: https://example.com, suites: [noble], components: [main], key_url: http://example.com/key}\n",
			wantMsg: "https://",
		},
		"apt unknown template var": {
			yaml:    "repositories:\n  apt:\n    - {name: x, uri: https://example.com, suites: ['{bogus}'], components: [main]}\n",
			wantMsg: "unsupported template variable",
		},
		"apt malformed template braces": {
			yaml:    "repositories:\n  apt:\n    - {name: x, uri: https://example.com, suites: ['{codename'], components: [main]}\n",
			wantMsg: "malformed template braces",
		},
		"apt keyring traversal": {
			yaml:    "repositories:\n  apt:\n    - {name: x, uri: https://example.com, suites: [noble], components: [main], keyring: /etc/apt/keyrings/../shadow.asc}\n",
			wantMsg: "path traversal",
		},
		"apt keyring outside allowed dirs": {
			yaml:    "repositories:\n  apt:\n    - {name: x, uri: https://example.com, suites: [noble], components: [main], keyring: /tmp/x.asc}\n",
			wantMsg: "/etc/apt/keyrings/",
		},
		"apt keyring bad extension": {
			yaml:    "repositories:\n  apt:\n    - {name: x, uri: https://example.com, suites: [noble], components: [main], keyring: /etc/apt/keyrings/x.txt}\n",
			wantMsg: ".asc or .gpg",
		},
		"apt invalid name with slash": {
			yaml:    "repositories:\n  apt:\n    - {name: '../evil', uri: https://example.com, suites: [noble], components: [main]}\n",
			wantMsg: "name",
		},
		"apt invalid name flag injection": {
			yaml:    "repositories:\n  apt:\n    - {name: '-evil', uri: https://example.com, suites: [noble], components: [main]}\n",
			wantMsg: "name",
		},
		"apt missing suites": {
			yaml:    "repositories:\n  apt:\n    - {name: x, uri: https://example.com, components: [main]}\n",
			wantMsg: "suites is required",
		},
		"apt missing components": {
			yaml:    "repositories:\n  apt:\n    - {name: x, uri: https://example.com, suites: [noble]}\n",
			wantMsg: "components is required",
		},
		"apt invalid type": {
			yaml:    "repositories:\n  apt:\n    - {name: x, uri: https://example.com, suites: [noble], components: [main], types: [rpm]}\n",
			wantMsg: "deb",
		},
		"apt invalid sha256": {
			yaml:    "repositories:\n  apt:\n    - {name: x, uri: https://example.com, suites: [noble], components: [main], key_url: https://example.com/k, key_sha256: nothex}\n",
			wantMsg: "64 hex",
		},
		"apt invalid fingerprint": {
			yaml:    "repositories:\n  apt:\n    - {name: x, uri: https://example.com, suites: [noble], components: [main], key_url: https://example.com/k, key_fingerprint: short}\n",
			wantMsg: "40 hex",
		},
		"apt duplicate name": {
			yaml: "repositories:\n  apt:\n" +
				"    - {name: dup, uri: https://a.example.com, suites: [noble], components: [main]}\n" +
				"    - {name: dup, uri: https://b.example.com, suites: [noble], components: [main]}\n",
			wantMsg: "duplicate repository name",
		},
		"apt unknown strict field": {
			yaml:    "repositories:\n  apt:\n    - {name: x, uri: https://example.com, suites: [noble], components: [main], copr: a/b}\n",
			wantMsg: "unknown field",
		},
		"flatpak bad scope": {
			yaml:    "repositories:\n  flatpak:\n    - {name: flathub, url: https://dl.flathub.org/repo/flathub.flatpakrepo, scope: global}\n",
			wantMsg: "scope",
		},
		"flatpak http url": {
			yaml:    "repositories:\n  flatpak:\n    - {name: flathub, url: http://dl.flathub.org/repo/flathub.flatpakrepo}\n",
			wantMsg: "https://",
		},
		"flatpak multiple defaults": {
			yaml: "repositories:\n  flatpak:\n" +
				"    - {name: a, url: https://a.example.com/a.flatpakrepo, default: true}\n" +
				"    - {name: b, url: https://b.example.com/b.flatpakrepo, default: true}\n",
			wantMsg: "at most one remote",
		},
		"flatpak invalid remote:ref": {
			yaml:    "packages:\n  flatpak: [':org.gimp.GIMP']\n",
			wantMsg: "invalid remote",
		},
		"brew invalid tap format": {
			yaml:    "repositories:\n  brew:\n    - {tap: not-a-tap}\n",
			wantMsg: "owner/repo",
		},
		"brew http url": {
			yaml:    "repositories:\n  brew:\n    - {tap: owner/repo, url: http://example.com/tap}\n",
			wantMsg: "https://",
		},
		"dnf neither repo_url nor copr": {
			yaml:    "repositories:\n  dnf:\n    - {name: x}\n",
			wantMsg: "either repo_url or copr",
		},
		"dnf both repo_url and copr": {
			yaml:    "repositories:\n  dnf:\n    - {name: x, repo_url: https://example.com/x.repo, copr: a/b}\n",
			wantMsg: "mutually exclusive",
		},
		"dnf invalid copr": {
			yaml:    "repositories:\n  dnf:\n    - {name: x, copr: invalid-copr}\n",
			wantMsg: "owner/project",
		},
		"dnf http repo_url": {
			yaml:    "repositories:\n  dnf:\n    - {name: x, repo_url: http://example.com/x.repo}\n",
			wantMsg: "https://",
		},
		"dnf sha256 without repo_url": {
			yaml:    "repositories:\n  dnf:\n    - {name: x, copr: a/b, repo_sha256: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa}\n",
			wantMsg: "repo_sha256 requires repo_url",
		},
		"dnf bad sha256": {
			yaml:    "repositories:\n  dnf:\n    - {name: x, repo_url: https://example.com/x.repo, repo_sha256: bad}\n",
			wantMsg: "64 hex",
		},
		"dnf duplicate name": {
			yaml: "repositories:\n  dnf:\n" +
				"    - {name: x, copr: a/b}\n" +
				"    - {name: x, copr: c/d}\n",
			wantMsg: "duplicate repository name",
		},
		"brew duplicate tap": {
			yaml: "repositories:\n  brew:\n" +
				"    - {tap: Owner/Repo}\n" +
				"    - {tap: owner/repo}\n",
			wantMsg: "duplicate tap",
		},
		"brew template in url": {
			yaml:    "repositories:\n  brew:\n    - {tap: a/b, url: 'https://example.com/{codename}'}\n",
			wantMsg: "does not support template",
		},
		"flatpak duplicate remote": {
			yaml: "repositories:\n  flatpak:\n" +
				"    - {name: flathub, url: https://a.example.com/a.flatpakrepo}\n" +
				"    - {name: flathub, url: https://b.example.com/b.flatpakrepo}\n",
			wantMsg: "duplicate remote name",
		},
		"flatpak empty package": {
			yaml:    "packages:\n  flatpak: ['   ']\n",
			wantMsg: "must not be empty",
		},
		"flatpak bad ref": {
			yaml:    "packages:\n  flatpak: ['flathub:-bad']\n",
			wantMsg: "invalid package ref",
		},
		"apt keyring relative": {
			yaml:    "repositories:\n  apt:\n    - {name: x, uri: https://example.com, suites: [noble], components: [main], keyring: etc/apt/keyrings/x.asc}\n",
			wantMsg: "must be absolute",
		},
		"apt url whitespace": {
			yaml:    "repositories:\n  apt:\n    - {name: x, uri: 'https://example.com/ bad', suites: [noble], components: [main]}\n",
			wantMsg: "whitespace",
		},
		"apt url missing host": {
			yaml:    "repositories:\n  apt:\n    - {name: x, uri: 'https:///path', suites: [noble], components: [main]}\n",
			wantMsg: "must include a host",
		},
		"apt sha256 without key": {
			yaml:    "repositories:\n  apt:\n    - {name: x, uri: https://example.com, suites: [noble], components: [main], key_sha256: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa}\n",
			wantMsg: "requires key_url or keyring",
		},
		"apt fingerprint without key": {
			yaml:    "repositories:\n  apt:\n    - {name: x, uri: https://example.com, suites: [noble], components: [main], key_fingerprint: 9DC858229FC7DD38854AE2D88D81803C0EBFCD88}\n",
			wantMsg: "requires key_url or keyring",
		},
		"apt component with template": {
			yaml:    "repositories:\n  apt:\n    - {name: x, uri: https://example.com, suites: [noble], components: ['{codename}']}\n",
			wantMsg: "template variables are not supported",
		},
		"profile inline repository invalid": {
			yaml:    "profiles:\n  work:\n    repositories:\n      brew:\n        - {tap: bad}\n",
			wantMsg: `profile "work"`,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := Parse([]byte("version: 2\n" + tc.yaml))
			require.ErrorIs(t, err, ErrValidation)
			require.Contains(t, err.Error(), tc.wantMsg)
		})
	}
}

func TestExpandRepoTemplate(t *testing.T) {
	t.Parallel()
	vars := map[string]string{"distro": "ubuntu", "codename": "noble", "arch": "amd64", "version_id": "24.04"}

	got, err := ExpandRepoTemplate("https://download.docker.com/linux/{distro}/{codename}/{arch}/{version_id}", vars)
	require.NoError(t, err)
	require.Equal(t, "https://download.docker.com/linux/ubuntu/noble/amd64/24.04", got)

	_, err = ExpandRepoTemplate("https://example.com/{codename}", map[string]string{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "codename")
}
