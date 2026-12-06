// Package shellquote turns a string into one POSIX shell word.
package shellquote

import "strings"

// Quote is s as one single-quoted shell word: inside single quotes no
// character is special, so the only one to handle is the single quote itself,
// which closes the quote, is written escaped, and reopens it. The result reads
// back as s in sh, bash and zsh alike.
func Quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
