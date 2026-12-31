package engine

import (
	"errors"
	"fmt"
	"strings"

	"github.com/0xkhdr/revive/internal/paths"
)

// ErrBadHookSyntax is returned when a hook command cannot be word-split, typically an unbalanced
// quote. It is caught at plan time, before anything is snapshotted.
var ErrBadHookSyntax = errors.New("invalid hook command syntax")

// SplitWords splits a hook command the way a POSIX shell would. Exported so doctor validates a
// hook exactly as planning does.
func SplitWords(s string) ([]string, error) { return splitWords(s) }

// ExpandAndSplitWords splits a hook command into argv tokens while expanding ${VAR} and
// ${VAR:-default} references inside bare and double-quoted segments. Single-quoted segments and
// escaped dollar signs stay literal, and expanded values are never re-split on whitespace.
func ExpandAndSplitWords(s string, lookup paths.Lookup) ([]string, error) {
	return splitAndExpandWords(s, lookup)
}

// splitWords splits a command the way a POSIX shell would, and the result is then executed
// WITHOUT a shell. Handing the raw string to `sh -c` instead would reintroduce every injection
// this splitting exists to avoid.
//
// Written rather than imported: the rules that matter here are single quotes (fully literal),
// double quotes (backslash escapes a quote, a backslash or a dollar), and a bare backslash. An
// unterminated quote is an error, never a silently truncated command.
func splitWords(s string) ([]string, error) {
	return splitAndExpandWords(s, nil)
}

func splitAndExpandWords(s string, lookup paths.Lookup) ([]string, error) {
	var (
		words   []string
		current strings.Builder
		segment strings.Builder
		started bool
	)
	const (
		bare = iota
		inSingle
		inDouble
	)
	state := bare

	flushSegment := func() error {
		if segment.Len() == 0 {
			return nil
		}
		raw := segment.String()
		segment.Reset()
		if lookup != nil {
			expanded, err := paths.Interpolate(raw, lookup)
			if err != nil {
				return err
			}
			current.WriteString(expanded)
			return nil
		}
		current.WriteString(raw)
		return nil
	}

	for i := 0; i < len(s); i++ {
		c := s[i]
		switch state {
		case bare:
			switch c {
			case ' ', '\t', '\n', '\r':
				if started {
					if err := flushSegment(); err != nil {
						return nil, err
					}
					words = append(words, current.String())
					current.Reset()
					started = false
				}
			case '\'':
				if err := flushSegment(); err != nil {
					return nil, err
				}
				state, started = inSingle, true
			case '"':
				if err := flushSegment(); err != nil {
					return nil, err
				}
				state, started = inDouble, true
			case '\\':
				if i+1 >= len(s) {
					return nil, fmt.Errorf("%w: trailing backslash in %q", ErrBadHookSyntax, s)
				}
				if err := flushSegment(); err != nil {
					return nil, err
				}
				i++
				current.WriteByte(s[i])
				started = true
			default:
				segment.WriteByte(c)
				started = true
			}
		case inSingle:
			if c == '\'' {
				state = bare
				continue
			}
			current.WriteByte(c)
		case inDouble:
			switch {
			case c == '"':
				if err := flushSegment(); err != nil {
					return nil, err
				}
				state = bare
			case c == '\\' && i+1 < len(s) && (s[i+1] == '"' || s[i+1] == '\\' || s[i+1] == '$' || s[i+1] == '`'):
				if err := flushSegment(); err != nil {
					return nil, err
				}
				i++
				current.WriteByte(s[i])
			default:
				segment.WriteByte(c)
			}
		}
	}

	if state != bare {
		return nil, fmt.Errorf("%w: unbalanced quote in %q", ErrBadHookSyntax, s)
	}
	if started {
		if err := flushSegment(); err != nil {
			return nil, err
		}
		words = append(words, current.String())
	}
	if len(words) == 0 {
		return nil, fmt.Errorf("%w: empty command", ErrBadHookSyntax)
	}
	return words, nil
}
