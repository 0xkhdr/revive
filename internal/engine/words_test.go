package engine

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xkhdr/revive/internal/paths"
)

func TestSplitWords(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		in   string
		want []string
	}{
		"plain":              {"mkdir -p /opt/app", []string{"mkdir", "-p", "/opt/app"}},
		"extra whitespace":   {"  echo   hello\tworld ", []string{"echo", "hello", "world"}},
		"single quotes":      {`echo 'hello world'`, []string{"echo", "hello world"}},
		"double quotes":      {`echo "hello world"`, []string{"echo", "hello world"}},
		"quotes are literal": {`echo '$HOME "x"'`, []string{"echo", `$HOME "x"`}},
		"escaped quote":      {`echo "say \"hi\""`, []string{"echo", `say "hi"`}},
		"escaped dollar":     {`echo "\$HOME"`, []string{"echo", "$HOME"}},
		"bare backslash":     {`echo a\ b`, []string{"echo", "a b"}},
		"adjacent quoting":   {`echo a"b"c`, []string{"echo", "abc"}},
		"empty argument":     {`echo ""`, []string{"echo", ""}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := splitWords(tc.in)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestSplitWordsRejectsMalformedInput(t *testing.T) {
	t.Parallel()
	for name, in := range map[string]string{
		"unterminated double": `echo "unterminated`,
		"unterminated single": `echo 'unterminated`,
		"trailing backslash":  `echo hello \`,
		"empty":               "",
		"whitespace only":     "   ",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := splitWords(in)
			require.ErrorIs(t, err, ErrBadHookSyntax, in)
		})
	}
}

// A hook is split here and executed without a shell, so shell metacharacters must survive as
// literal argument text rather than being interpreted.
func TestSplitWordsDoesNotInterpretMetacharacters(t *testing.T) {
	t.Parallel()
	got, err := splitWords(`echo a;rm -rf / && whoami`)
	require.NoError(t, err)
	require.Equal(t, []string{"echo", "a;rm", "-rf", "/", "&&", "whoami"}, got)
}

func TestExpandAndSplitWords(t *testing.T) {
	t.Parallel()
	env := map[string]string{
		"HOME": "/home/my user",
		"BIN":  "/usr/local/bin",
	}
	lookup := func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}

	t.Run("expands bare and double-quoted vars without re-splitting spaces", func(t *testing.T) {
		t.Parallel()
		got, err := ExpandAndSplitWords(
			`sudo install -m 755 ${HOME}/.local/share/vpn/vpn-compliance "${BIN}/vpn-compliance"`,
			lookup,
		)
		require.NoError(t, err)
		require.Equal(t, []string{
			"sudo", "install", "-m", "755",
			"/home/my user/.local/share/vpn/vpn-compliance",
			"/usr/local/bin/vpn-compliance",
		}, got)
	})

	t.Run("supports default values", func(t *testing.T) {
		t.Parallel()
		got, err := ExpandAndSplitWords(`echo ${MISSING:-fallback} "${OTHER:-with spaces}"`, lookup)
		require.NoError(t, err)
		require.Equal(t, []string{"echo", "fallback", "with spaces"}, got)
	})

	t.Run("keeps single-quoted and escaped vars literal for sh -c", func(t *testing.T) {
		t.Parallel()
		got, err := ExpandAndSplitWords(`sh -c 'X=1; echo ${X}' "\${LITERAL}"`, lookup)
		require.NoError(t, err)
		require.Equal(t, []string{"sh", "-c", "X=1; echo ${X}", "${LITERAL}"}, got)
	})

	t.Run("preserves bare $HOME for sh -c without error", func(t *testing.T) {
		t.Parallel()
		got, err := ExpandAndSplitWords(`sh -c "git clone https://example.com \"$HOME/.oh-my-zsh\""`, lookup)
		require.NoError(t, err)
		require.Equal(t, []string{"sh", "-c", `git clone https://example.com "$HOME/.oh-my-zsh"`}, got)
	})

	t.Run("fails fast on unset required var", func(t *testing.T) {
		t.Parallel()
		_, err := ExpandAndSplitWords(`echo ${NO_SUCH_VAR}`, lookup)
		require.ErrorIs(t, err, paths.ErrUnsetVariable)
	})
}
