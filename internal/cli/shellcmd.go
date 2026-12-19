package cli

import "strings"

// shellCommand joins the words the user gave after -- so that the shell that
// runs them sees the same words the user typed. A single word is already a
// command line (gostest 'curl --version | head -1') and is kept as written;
// with several words each one is quoted when it needs it.
func shellCommand(rest []string) string {
	if len(rest) == 1 {
		return rest[0]
	}
	quoted := make([]string, len(rest))
	for i, word := range rest {
		quoted[i] = shellQuote(word)
	}
	return strings.Join(quoted, " ")
}

// shellQuote returns word unchanged when every byte is in the set of characters
// a shell reads literally, and single-quoted otherwise.
func shellQuote(word string) string {
	if word == "" {
		return "''"
	}
	for i := 0; i < len(word); i++ {
		c := word[i]
		safe := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			strings.IndexByte("_@%+=:,./-", c) >= 0
		if !safe {
			return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
		}
	}
	return word
}
