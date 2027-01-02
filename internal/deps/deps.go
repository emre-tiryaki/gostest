// Package deps finds the external commands a shell command or script needs
// without running it, so they can be installed before the first run.
//
// It is a best-effort scanner, not a shell parser: it tokenizes POSIX shell
// (with the common bash extensions) well enough to tell command words from
// arguments, and leaves out what it cannot know without running the code,
// such as commands named by variables.
package deps

import (
	"bytes"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/emre-tiryaki/gostest/internal/backend"
	"github.com/emre-tiryaki/gostest/internal/distro"
)

// MaxFileSize is the largest script Scan parses; of larger files only the
// shebang line is used.
const MaxFileSize = 1 << 20

const (
	// maxFiles bounds the scripts Scan follows.
	maxFiles = 256
	// maxDepth bounds nested command substitutions and sh -c scripts.
	maxDepth = 64
)

// Commands returns the external commands script runs, in order of first
// appearance and without duplicates. Shell builtins and keywords, functions
// and aliases the script defines, paths and names only known at run time
// are left out. Arguments of command -v, type, hash and which count too:
// they are the commands a script checks for.
func Commands(script string) []string {
	r := newResult()
	r.parse(script)
	return r.commands()
}

// Scan returns Commands of command and, recursively, of the shell scripts
// it runs or sources by path (relative paths are resolved against dir),
// plus the interpreters in the shebang lines of the files it executes.
func Scan(command, dir string) []string {
	r := newResult()
	r.parse(command)
	seen := map[string]bool{}
	for k := 0; k < len(r.files) && len(seen) < maxFiles; k++ {
		f := r.files[k]
		p := f.path
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		p = filepath.Clean(p)
		if seen[p] {
			continue
		}
		seen[p] = true
		content, ok := readScript(p)
		if !ok {
			continue
		}
		shell := true
		if f.exec && bytes.HasPrefix(content, []byte("#!")) {
			interp, _ := backend.ScriptInterpreter(p)
			r.add(interp)
			shell = shells[interp]
		}
		if shell && len(content) <= MaxFileSize {
			r.parse(string(content))
		}
	}
	return r.commands()
}

// readScript returns up to MaxFileSize+1 bytes of the regular text file p.
func readScript(p string) ([]byte, bool) {
	f, err := os.Open(p)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxFileSize+1))
	if err != nil || bytes.IndexByte(b, 0) >= 0 {
		return nil, false
	}
	return b, true
}

// shells are the interpreters whose scripts are parsed.
var shells = set("sh", "bash", "dash", "ash", "ksh", "mksh", "zsh", "posh", "yash")

// builtins are never reported: every shell has them, or installing a
// package would not make them available.
var builtins = set(
	":", ".", "[", "[[", "]]", "alias", "bg", "bind", "break", "builtin", "caller", "cd",
	"command", "compgen", "complete", "compopt", "continue", "declare", "dirs",
	"disown", "echo", "enable", "eval", "exec", "exit", "export", "false", "fc", "fg",
	"getopts", "hash", "help", "history", "jobs", "kill", "let", "local", "logout",
	"mapfile", "popd", "printf", "pushd", "pwd", "read", "readarray", "readonly",
	"return", "set", "shift", "shopt", "source", "suspend", "test", "time", "times",
	"trap", "true", "type", "typeset", "ulimit", "umask", "unalias", "unset", "wait",
)

// wrapper describes a command that runs another command given as its
// arguments.
type wrapper struct {
	// argOpts are the single-letter options that take the next word as
	// their value.
	argOpts string
	// attachedOpts are the single-letter options whose optional value is
	// the rest of the word, never the next one, as nsenter -n/proc/1/ns/net.
	attachedOpts string
	// longArgOpts are the space separated long options that take the
	// next word as their value, unless it is given as --name=value.
	longArgOpts string
	// skipFirst is set when the first operand is not the command, as the
	// duration of timeout.
	skipFirst bool
	// noCmdOpts are the space separated options, single letters or long
	// names, after which no command follows, as taskset -p.
	noCmdOpts string
}

var wrappers = map[string]wrapper{
	"chronic":      {},
	"chroot":       {longArgOpts: "userspec groups", skipFirst: true},
	"chrt":         {argOpts: "TPD", longArgOpts: "sched-runtime sched-period sched-deadline", skipFirst: true, noCmdOpts: "p m pid max"},
	"command":      {},
	"doas":         {argOpts: "uC"},
	"eatmydata":    {},
	"env":          {argOpts: "uCS", longArgOpts: "unset chdir split-string"},
	"exec":         {argOpts: "a"},
	"fakeroot":     {argOpts: "lsib", longArgOpts: "lib faked fd-base"},
	"flock":        {argOpts: "wE", longArgOpts: "timeout wait conflict-exit-code", skipFirst: true},
	"ionice":       {argOpts: "cn", longArgOpts: "class classdata", noCmdOpts: "p P u pid pgid uid"},
	"ltrace":       {argOpts: "aADdeFlnopsuxXw", longArgOpts: "align config debug indent library max-depth output where"},
	"nice":         {argOpts: "n", longArgOpts: "adjustment"},
	"prlimit":      {argOpts: "po", longArgOpts: "pid output", noCmdOpts: "p pid"},
	"runuser":      {argOpts: "ugGcsw", longArgOpts: "user group supp-group shell command session-command whitelist-environment"},
	"setpriv":      {longArgOpts: "reuid regid ruid rgid groups inh-caps ambient-caps bounding-set securebits pdeathsig selinux-label apparmor-profile landlock-access", noCmdOpts: "d dump"},
	"nohup":        {},
	"nsenter":      {argOpts: "tNSG", attachedOpts: "muinpCUTrwW", longArgOpts: "target net-socket setuid setgid"},
	"pkexec":       {longArgOpts: "user"},
	"proxychains":  {argOpts: "f"},
	"proxychains4": {argOpts: "f"},
	"setarch":      {skipFirst: true, noCmdOpts: "list show"},
	"linux32":      {},
	"linux64":      {},
	"i386":         {},
	"x86_64":       {},
	"setsid":       {},
	"sshpass":      {argOpts: "fdpP", attachedOpts: "e"},
	"ssh-agent":    {argOpts: "aEOPt", noCmdOpts: "k"},
	"strace":       {argOpts: "abeopsuEIOPSUX", longArgOpts: "abbrev argv0 attach color columns const-print-style decode-pids detach-on env fault inject interruptible kvm output raw read signal signals stack-trace-frame-limit status string-limit summary-columns summary-sort-by summary-syscall-overhead syscall-limit trace trace-fds trace-path user verbose write"},
	"stdbuf":       {argOpts: "ioe", longArgOpts: "input output error"},
	"sudo":         {argOpts: "ugCDhprRtUT", longArgOpts: "user group close-from chdir host prompt role type other-user command-timeout chroot", noCmdOpts: "e edit"},
	"taskset":      {skipFirst: true, noCmdOpts: "p pid"},
	"time":         {argOpts: "fo", longArgOpts: "format output"},
	"timeout":      {argOpts: "sk", longArgOpts: "signal kill-after", skipFirst: true},
	"torsocks":     {argOpts: "upaP", longArgOpts: "user pass address port"},
	"unbuffer":     {},
	"unshare":      {argOpts: "RwSG", longArgOpts: "map-user map-group map-users map-groups propagation setgroups root wd setuid setgid monotonic boottime"},
	"watch":        {argOpts: "nqs", longArgOpts: "interval equexit shotsdir"},
	"xargs":        {argOpts: "adEILnPs", longArgOpts: "arg-file delimiter max-args max-procs max-chars process-slot-var"},
}

// takesValue reports whether the option word opt of the wrapper takes the
// next word as its value.
func (w wrapper) takesValue(opt string) bool {
	if long, ok := strings.CutPrefix(opt, "--"); ok {
		return slices.Contains(strings.Fields(w.longArgOpts), long)
	}
	// In a group such as -rn, the first option that takes a value uses
	// the rest of the word, or the next word when it is the last letter.
	i := strings.IndexAny(opt[1:], w.argOpts+w.attachedOpts)
	return i >= 0 && i == len(opt)-2 && strings.IndexByte(w.argOpts, opt[1+i]) >= 0
}

// runsNoCommand reports whether the option word opt of the wrapper means
// that no command follows.
func (w wrapper) runsNoCommand(opt string) bool {
	names := strings.Fields(w.noCmdOpts)
	if long, ok := strings.CutPrefix(opt, "--"); ok {
		long, _, _ = strings.Cut(long, "=")
		return slices.Contains(names, long)
	}
	// Letters after the first option that takes a value are that value.
	group := opt[1:]
	if i := strings.IndexAny(group, w.argOpts); i >= 0 {
		group = group[:i+1]
	}
	return slices.ContainsFunc(names, func(n string) bool { return len(n) == 1 && strings.Contains(group, n) })
}

// optionValue reports whether the option word opt is -short or one of the long
// names, and returns its value when it is part of the word. argOpts are the
// single-letter options that take a value, short included.
func optionValue(opt, argOpts string, short byte, long ...string) (string, bool) {
	if name, ok := strings.CutPrefix(opt, "--"); ok {
		name, v, _ := strings.Cut(name, "=")
		return v, slices.Contains(long, name)
	}
	// The first option that takes a value uses the rest of the word.
	i := strings.IndexAny(opt[1:], argOpts)
	if i < 0 || opt[1+i] != short {
		return "", false
	}
	return opt[2+i:], true
}

var assignRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\[[^]]*\])?\+?=`)

func set(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

type fileRef struct {
	path string
	// exec is set when the file is executed, so its shebang line counts;
	// a file given to a shell or sourced is read by that shell.
	exec bool
}

// result collects what the parsed sources need.
type result struct {
	cmds    []string
	seen    map[string]bool
	defined map[string]bool // functions and aliases
	// external are the commands run by a wrapper, which finds them on the
	// PATH even when a function or alias has the same name.
	external map[string]bool
	// checkers are functions that test whether the commands named in
	// their arguments exist, such as dep_ch() { command -v "$1" || die; }.
	checkers map[string]bool
	files    []fileRef
	depth    int
}

func newResult() *result {
	return &result{seen: map[string]bool{}, defined: map[string]bool{}, external: map[string]bool{}, checkers: map[string]bool{}}
}

func (r *result) add(name string) {
	if name == "" || builtins[name] || !distro.ValidCommandName(name) || r.seen[name] {
		return
	}
	r.seen[name] = true
	r.cmds = append(r.cmds, name)
}

func (r *result) define(name string) { r.defined[name] = true }

func (r *result) file(p string, exec bool) {
	r.files = append(r.files, fileRef{p, exec})
}

func (r *result) commands() []string {
	var out []string
	for _, c := range r.cmds {
		if !r.defined[c] || r.external[c] {
			out = append(out, c)
		}
	}
	return out
}

func (r *result) parse(src string) {
	if r.depth >= maxDepth {
		return
	}
	r.depth++
	defer func() { r.depth-- }()
	for _, name := range findCheckers(src) {
		r.checkers[name] = true
	}
	p := &parser{lexer: lexer{s: src}, res: r}
	for p.i < len(src) {
		p.toks = p.toks[:0]
		p.lex()
		p.run()
	}
}

// --- lexer ---

// token is an operator or a word.
type token struct {
	op   string
	word string // the word with quotes removed and expansions left out
	// quoted words are never reserved words.
	quoted bool
	// dynamic words contain expansions or globs: their value is only
	// known at run time.
	dynamic bool
	// negated is the offset of '(' in a possible negated subshell.
	negated int
	// subs are the command substitutions in the token (or, for a newline,
	// in the heredoc bodies it ends), parsed after the token itself.
	subs []string
}

type heredoc struct {
	delim         string
	strip, quoted bool
}

type lexer struct {
	s       string
	i       int
	toks    []token
	subs    []string
	pending []heredoc
}

func (l *lexer) peek(k int) byte {
	if l.i+k < len(l.s) {
		return l.s[l.i+k]
	}
	return 0
}

func (l *lexer) emit(t token) {
	t.subs, l.subs = l.subs, nil
	l.toks = append(l.toks, t)
}

func isOpStart(c byte) bool { return strings.IndexByte(";&|()<>", c) >= 0 }

// lex pauses at a possible negated subshell. Only the parser knows
// whether !(...) is in command position or is a glob argument.
func (l *lexer) lex() {
	for l.i < len(l.s) {
		c := l.s[l.i]
		switch {
		case c == ' ' || c == '\t' || c == '\r':
			l.i++
		case c == '\\' && l.peek(1) == '\n':
			l.i += 2
		case c == '#':
			for l.i < len(l.s) && l.s[l.i] != '\n' {
				l.i++
			}
		case c == '\n':
			l.i++
			l.heredocBodies()
			l.emit(token{op: "\n"})
		case c == '(' && l.peek(1) == '(':
			// Arithmetic command: (( i++ )).
			inner, end := balanced(l.s, l.i+1, '(', ')', false)
			l.scanText(inner)
			l.i = end
			l.emit(token{word: "((", dynamic: true})
		case isOpStart(c) && !((c == '<' || c == '>') && l.peek(1) == '('):
			l.operator()
		case c >= '0' && c <= '9' && l.ioNumber():
		default:
			start := l.i
			t := l.word()
			l.emit(t)
			if t.negated != 0 {
				return
			}
			if l.i == start {
				l.i++
			}
		}
	}
}

// ioNumber skips the file descriptor of a redirection such as 2>&1.
func (l *lexer) ioNumber() bool {
	j := l.i
	for j < len(l.s) && l.s[j] >= '0' && l.s[j] <= '9' {
		j++
	}
	if j < len(l.s) && (l.s[j] == '<' || l.s[j] == '>') {
		l.i = j
		return true
	}
	return false
}

var operators = []string{
	";;&", ";;", ";&", ";", "&&", "&>>", "&>", "&", "||", "|&", "|", "(", ")",
	"<<<", "<<-", "<<", "<&", "<>", "<", ">>", ">&", ">|", ">",
}

func (l *lexer) operator() {
	for _, op := range operators {
		if !strings.HasPrefix(l.s[l.i:], op) {
			continue
		}
		l.i += len(op)
		l.emit(token{op: op})
		if op == "<<" || op == "<<-" {
			l.heredocDelim(op == "<<-")
		}
		return
	}
	l.i++
}

func (l *lexer) heredocDelim(strip bool) {
	for l.i < len(l.s) && (l.s[l.i] == ' ' || l.s[l.i] == '\t') {
		l.i++
	}
	if l.i >= len(l.s) || l.s[l.i] == '\n' || isOpStart(l.s[l.i]) {
		return
	}
	t := l.word()
	l.pending = append(l.pending, heredoc{delim: t.word, strip: strip, quoted: t.quoted})
	l.emit(t)
}

// heredocBodies skips the bodies of the pending heredocs, which start at
// l.i, scanning those with unquoted delimiters for command substitutions.
func (l *lexer) heredocBodies() {
	for _, h := range l.pending {
		var body strings.Builder
		for l.i < len(l.s) {
			line := l.s[l.i:]
			if e := strings.IndexByte(line, '\n'); e >= 0 {
				line = line[:e]
				l.i += e + 1
			} else {
				l.i = len(l.s)
			}
			check := strings.TrimSuffix(line, "\r")
			if h.strip {
				check = strings.TrimLeft(check, "\t")
			}
			if check == h.delim {
				break
			}
			body.WriteString(line)
			body.WriteByte('\n')
		}
		if !h.quoted {
			l.scanText(body.String())
		}
	}
	l.pending = nil
}

// Empty parentheses followed by a function body belong to the definition,
// even when the last character of the name is a glob operator (warn!()).
var funcBodyRe = regexp.MustCompile(`^\([ \t]*\)[ \t\r\n]*[({]`)

func (l *lexer) word() token {
	var b strings.Builder
	var t token
	start := l.i
	globDepth := 0
loop:
	for l.i < len(l.s) {
		c := l.s[l.i]
		switch {
		case l.peek(1) == '(' && strings.IndexByte("?*+@!", c) >= 0:
			if l.i > start && globDepth == 0 && funcBodyRe.MatchString(l.s[l.i+1:]) {
				b.WriteByte(c)
				l.i++
				break loop
			}
			// Keep an extended glob in this word. Quotes, escapes and
			// substitutions inside the pattern still use the usual rules.
			globDepth++
			t.dynamic = true
			b.WriteString(l.s[l.i : l.i+2])
			l.i += 2
		case globDepth > 0 && strings.IndexByte(" \t\r\n;&|()<>", c) >= 0:
			switch c {
			case '(':
				globDepth++
			case ')':
				globDepth--
			}
			b.WriteByte(c)
			l.i++
		case strings.IndexByte(" \t\r\n;&|)", c) >= 0:
			break loop
		case c == '(':
			if b.Len() == 0 || !strings.HasSuffix(b.String(), "=") {
				break loop
			}
			// Array assignment: a=(x y).
			inner, end := balanced(l.s, l.i+1, '(', ')', false)
			l.scanText(inner)
			b.WriteString("(" + inner + ")")
			l.i = end
		case c == '<' || c == '>':
			if l.peek(1) != '(' {
				break loop
			}
			// Process substitution: <(cmd).
			inner, end := balanced(l.s, l.i+2, '(', ')', false)
			l.subs = append(l.subs, inner)
			t.dynamic = true
			l.i = end
		case c == '\\':
			if n := l.peek(1); n != 0 && n != '\n' {
				b.WriteByte(n)
				t.quoted = true
			}
			l.i = min(l.i+2, len(l.s))
		case c == '\'':
			t.quoted = true
			end := strings.IndexByte(l.s[l.i+1:], '\'')
			if end < 0 {
				b.WriteString(l.s[l.i+1:])
				l.i = len(l.s)
			} else {
				b.WriteString(l.s[l.i+1 : l.i+1+end])
				l.i += end + 2
			}
		case c == '"':
			t.quoted = true
			l.i++
			l.doubleQuoted(&b, &t)
		case c == '$':
			l.dollar(&b, &t, false)
		case c == '`':
			l.backtick()
			t.dynamic = true
		case c == '*' || c == '?' || c == '[' || (c == '~' && l.i == start):
			t.dynamic = true
			b.WriteByte(c)
			l.i++
		default:
			b.WriteByte(c)
			l.i++
		}
	}
	if strings.HasPrefix(l.s[start:], "!(") {
		t.negated = start + 1
	}
	t.word = b.String()
	return t
}

func (l *lexer) doubleQuoted(b *strings.Builder, t *token) {
	for l.i < len(l.s) {
		switch c := l.s[l.i]; c {
		case '"':
			l.i++
			return
		case '\\':
			n := l.peek(1)
			switch n {
			case '$', '`', '"', '\\':
				b.WriteByte(n)
			case '\n', 0:
			default:
				b.WriteByte('\\')
				b.WriteByte(n)
			}
			l.i = min(l.i+2, len(l.s))
		case '$':
			l.dollar(b, t, true)
		case '`':
			l.backtick()
			t.dynamic = true
		default:
			b.WriteByte(c)
			l.i++
		}
	}
}

func isNameChar(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// quotedDefaultRe matches the start of an expansion whose word, inside
// double quotes, takes ' literally: "${x:-can't}".
var quotedDefaultRe = regexp.MustCompile(`^\$\{[A-Za-z0-9_@*#?!]+:?[-=?+]`)

// dollar handles the expansion starting at l.s[l.i] == '$'. quoted is set
// inside double quotes.
func (l *lexer) dollar(b *strings.Builder, t *token, quoted bool) {
	n := l.peek(1)
	switch {
	case n == '(' && l.peek(2) == '(':
		inner, end := balanced(l.s, l.i+2, '(', ')', false)
		l.scanText(inner)
		t.dynamic, l.i = true, end
	case n == '(':
		inner, end := balanced(l.s, l.i+2, '(', ')', false)
		l.subs = append(l.subs, inner)
		t.dynamic, l.i = true, end
	case n == '{':
		literal := quoted && quotedDefaultRe.MatchString(l.s[l.i:])
		inner, end := balanced(l.s, l.i+2, '{', '}', literal)
		l.scanText(inner)
		t.dynamic, l.i = true, end
	case n == '\'':
		// ANSI-C quoting: $'...'.
		j := l.i + 2
		for j < len(l.s) && l.s[j] != '\'' {
			if l.s[j] == '\\' {
				j++
			}
			j++
		}
		j = min(j, len(l.s))
		b.WriteString(l.s[l.i+2 : j])
		t.quoted, l.i = true, min(j+1, len(l.s))
	case n == '"':
		l.i++
	case isNameChar(n):
		j := l.i + 1
		for j < len(l.s) && isNameChar(l.s[j]) {
			j++
		}
		t.dynamic, l.i = true, j
	case n != 0 && strings.IndexByte("@*#?$!-", n) >= 0:
		t.dynamic, l.i = true, l.i+2
	default:
		b.WriteByte('$')
		l.i++
	}
}

func (l *lexer) backtick() {
	var inner strings.Builder
	j := l.i + 1
	for j < len(l.s) && l.s[j] != '`' {
		if l.s[j] == '\\' && j+1 < len(l.s) {
			j++
		}
		inner.WriteByte(l.s[j])
		j++
	}
	l.subs = append(l.subs, inner.String())
	l.i = min(j+1, len(l.s))
}

// scanText adds the command substitutions in text, which is not split into
// words: the body of a heredoc or of ${...}.
func (l *lexer) scanText(text string) {
	sub := &lexer{s: text}
	var b strings.Builder
	var t token
	for sub.i < len(sub.s) {
		switch sub.s[sub.i] {
		case '\\':
			sub.i += 2
		case '$':
			sub.dollar(&b, &t, false)
		case '`':
			sub.backtick()
		default:
			sub.i++
		}
	}
	l.subs = append(l.subs, sub.subs...)
}

// balanced returns the text from start up to the close matching an open
// before start, and the index after that close; quotes are respected, and
// so are comments between parentheses. With literalQuote, ' is an ordinary
// character. An unterminated text runs to the end of s.
func balanced(s string, start int, open, close byte, literalQuote bool) (string, int) {
	start = min(start, len(s))
	depth := 1
	for j := start; j < len(s); j++ {
		switch c := s[j]; {
		case c == '\\':
			j++
		case c == '#' && open == '(' && (j == start || strings.IndexByte(" \t\n;&|(", s[j-1]) >= 0):
			for j+1 < len(s) && s[j+1] != '\n' {
				j++
			}
		case c == '\'' && !literalQuote:
			if e := strings.IndexByte(s[j+1:], '\''); e >= 0 {
				j += e + 1
			} else {
				j = len(s)
			}
		case c == '"':
			for j++; j < len(s) && s[j] != '"'; j++ {
				if s[j] == '\\' {
					j++
				}
			}
		case c == open:
			depth++
		case c == close:
			if depth--; depth == 0 {
				return s[start:j], j + 1
			}
		}
	}
	return s[start:], len(s)
}

// --- parser ---

type mode int

const (
	modeCmd      mode = iota // the next word is a command name
	modeArgs                 // the next words are arguments of cur
	modeFor                  // the header of for/select, up to do
	modeCaseWord             // the word after case
	modeCaseIn               // up to the in of a case
	modeCasePat              // a case pattern, up to )
)

type parser struct {
	lexer
	res  *result
	mode mode

	cur      string // the command whose arguments follow, "" if unknown
	operands int    // operands of cur seen
	skipNext bool   // the next word is the value of an option
	endOpts  bool   // -- seen
	shellC   bool   // sh -c seen: the next word is a script
	inFind   int    // nested find -exec commands
	external bool   // the next command is run by a wrapper, not by the shell
	exec     bool   // watch -x or runuser -u seen: the operands are the command itself
}

func (p *parser) run() {
	for i := 0; i < len(p.toks); {
		var next int
		if p.toks[i].op != "" {
			next = p.operator(i)
		} else {
			next = p.word(i)
		}
		for j := i; j < next; j++ {
			for _, s := range p.toks[j].subs {
				p.res.parse(s)
			}
		}
		i = next
	}
}

func (p *parser) args(name string) {
	p.mode, p.cur, p.operands, p.skipNext, p.endOpts, p.shellC, p.external, p.exec = modeArgs, name, 0, false, false, false, false, false
}

func (p *parser) reset(m mode) {
	p.args("")
	p.mode, p.inFind = m, 0
}

func (p *parser) isWord(i int) bool { return i < len(p.toks) && p.toks[i].op == "" }

func (p *parser) isOp(i int, op string) bool { return i < len(p.toks) && p.toks[i].op == op }

// compoundStart reports whether toks[i] begins a compound command that
// may follow the optional NAME of a coproc.
func (p *parser) compoundStart(i int) bool {
	if i >= len(p.toks) {
		return false
	}
	t := p.toks[i]
	if t.op == "(" {
		return true
	}
	if t.op != "" || t.quoted {
		return false
	}
	switch t.word {
	case "{", "((", "while", "until", "if", "for", "select", "case", "[[":
		return true
	}
	return false
}

func (p *parser) operator(i int) int {
	switch op := p.toks[i].op; op {
	case "<", ">", ">>", "<&", ">&", "<>", ">|", "&>", "&>>", "<<<", "<<", "<<-":
		// The next word is the target of the redirection.
		if p.isWord(i + 1) {
			return i + 2
		}
	case ";;", ";&", ";;&":
		p.reset(modeCasePat)
	default:
		switch p.mode {
		case modeCasePat:
			if op == ")" {
				p.mode = modeCmd
			}
		case modeCaseWord, modeCaseIn:
		case modeFor:
			if op == ";" || op == "\n" {
				p.mode = modeCmd
			}
		default:
			if op == ")" {
				p.reset(modeArgs)
			} else {
				p.reset(modeCmd)
			}
		}
	}
	return i + 1
}

func (p *parser) word(i int) int {
	t := p.toks[i]
	switch p.mode {
	case modeCasePat:
		if !t.quoted && t.word == "esac" {
			p.reset(modeArgs)
		}
	case modeCaseWord:
		p.mode = modeCaseIn
	case modeCaseIn:
		if t.word == "in" {
			p.mode = modeCasePat
		}
	case modeFor:
		if !t.quoted && t.word == "do" {
			p.mode = modeCmd
		}
	case modeArgs:
		return p.arg(i)
	default:
		return p.command(i)
	}
	return i + 1
}

func (p *parser) command(i int) int {
	t := p.toks[i]
	if t.negated != 0 {
		// Consume only '!'. Let the ordinary shell lexer handle the
		// subshell, including its comments, heredocs and case patterns.
		p.i = t.negated
		p.toks[i].subs = nil
		return i + 1
	}
	w := t.word
	if !t.quoted {
		switch w {
		case "if", "then", "else", "elif", "do", "while", "until", "!", "{":
			return i + 1
		case "fi", "done", "esac", "}":
			p.reset(modeArgs)
			return i + 1
		case "for", "select":
			p.mode = modeFor
			return i + 1
		case "case":
			p.mode = modeCaseWord
			return i + 1
		case "[[":
			// &&, || and ( up to ]] belong to the test, not to the
			// shell. Substitutions in the skipped tokens are still
			// parsed by run.
			for j := i + 1; j < len(p.toks); j++ {
				if p.toks[j].negated != 0 {
					// Inside [[ ... ]] this is a pattern. Keep looking for ]].
					p.lex()
				}
				if p.toks[j].word == "]]" && !p.toks[j].quoted {
					p.args("")
					return j + 1
				}
			}
		case "coproc":
			// Bash: coproc [NAME] command. NAME is allowed only
			// before a compound command; skip it so it is not
			// reported. The command (or the body) is parsed next.
			j := i + 1
			if p.isWord(j) && !p.toks[j].quoted && !p.toks[j].dynamic && p.compoundStart(j+1) {
				return j + 1
			}
			return i + 1
		case "function":
			j := i + 1
			if p.isWord(j) {
				p.res.define(p.toks[j].word)
				j++
			}
			if p.isOp(j, "(") && p.isOp(j+1, ")") {
				j += 2
			}
			return j
		}
	}
	if assignRe.MatchString(w) {
		return i + 1
	}
	if p.isOp(i+1, "(") && p.isOp(i+2, ")") {
		p.res.define(w)
		return i + 3
	}
	if t.dynamic && !builtins[w] {
		p.args("")
		return i + 1
	}
	if strings.Contains(w, "/") {
		// A path is not a package dependency, but it may be a script
		// to follow or a wrapper such as /usr/bin/env.
		p.res.file(w, true)
		p.args(path.Base(w))
		return i + 1
	}
	p.res.add(w)
	if p.external {
		p.res.external[w] = true
	}
	p.args(w)
	return i + 1
}

// joined parses the words from toks[i] on as one shell command line and
// returns the index after them.
// shortcut: stops at the first dynamic word, whose value is unknown.
func (p *parser) joined(i int) int {
	var words []string
	for ; p.isWord(i) && !p.toks[i].dynamic; i++ {
		if p.inFind > 0 && (p.toks[i].word == ";" || p.toks[i].word == "+") {
			break // the end of find -exec
		}
		words = append(words, p.toks[i].word)
	}
	p.res.parse(strings.Join(words, " "))
	p.args("")
	return i
}

func (p *parser) arg(i int) int {
	t := p.toks[i]
	w := t.word
	if p.inFind > 0 && p.cur != "find" && (w == ";" || w == "+") {
		p.inFind--
		p.args("find")
		return i + 1
	}
	if p.skipNext {
		p.skipNext = false
		return i + 1
	}
	if w == "--" && !p.endOpts {
		if p.cur == "script" {
			// script FILE -- COMMAND ARG... joins the words after --
			// and runs them with the shell.
			return p.joined(i + 1)
		}
		p.endOpts = true
		return i + 1
	}
	opt := !p.endOpts && len(w) > 1 && w[0] == '-'

	if p.cur == "su" || (p.cur == "runuser" && !p.exec) {
		return p.su(i, opt)
	}
	if spec, ok := wrappers[p.cur]; ok {
		switch {
		case p.cur == "flock" && p.operands == 1 && (w == "-c" || w == "--command"):
			// flock FILE -c COMMAND runs COMMAND with sh -c.
			if p.isWord(i+1) && !p.toks[i+1].dynamic {
				p.res.parse(p.toks[i+1].word)
			}
			p.args("")
		case opt:
			// In a group, x is -x only after options that take no value.
			if p.cur == "watch" && (w == "--exec" || strings.HasPrefix(strings.TrimLeft(w[1:], "bcCdefgprtw"), "x")) {
				p.exec = true
			}
			if p.cur == "setarch" {
				p.operands = 1 // the architecture is optional before options
			}
			if p.cur == "command" && strings.ContainsAny(w[1:], "vV") {
				p.cur = "command -v"
			} else if v, ok := optionValue(w, spec.argOpts, 'S', "split-string"); ok && p.cur == "env" {
				// The value is the command line env runs; an empty one
				// leaves the next operand as the command.
				dynamic := t.dynamic
				if v == "" && !t.dynamic && p.isWord(i+1) {
					i++
					v, dynamic = p.toks[i].word, p.toks[i].dynamic
				}
				if dynamic {
					p.args("")
				} else if strings.TrimSpace(v) != "" {
					p.res.parse(v)
					p.args("")
				}
			} else if spec.runsNoCommand(w) {
				p.args("")
			} else if spec.takesValue(w) {
				p.skipNext = true
			}
		case (p.cur == "env" && w == "-") || ((p.cur == "env" || p.cur == "sudo") && assignRe.MatchString(w)):
			// env - is env -i; env and sudo read options after VAR=value.
		case spec.skipFirst && p.operands == 0:
			p.operands++
		case p.cur == "time" && t.negated != 0:
			// time is a shell keyword, so it can time a negated subshell.
			return p.command(i)
		case t.dynamic:
			p.args("")
		case p.cur == "watch" && !p.exec:
			// watch joins its operands and runs them with sh -c.
			return p.joined(i)
		default:
			// The operand is the command to run. time is a keyword: the
			// shell itself runs what follows.
			p.mode, p.external = modeCmd, p.cur != "time"
			return i
		}
		return i + 1
	}

	switch {
	case p.res.checkers[p.cur]:
		if !opt && !t.dynamic {
			for _, name := range strings.Split(w, ",") {
				if !strings.Contains(name, "/") {
					p.res.add(name)
				}
			}
		}
	case p.cur == "command -v" || p.cur == "type" || p.cur == "hash" || p.cur == "which":
		if !opt && !t.dynamic {
			p.res.add(w)
		}
	case shells[p.cur]:
		switch {
		case p.shellC:
			if !t.dynamic {
				p.res.parse(w)
			}
			p.args("")
		case opt || (len(w) > 1 && w[0] == '+'):
			if w[0] == '-' && !strings.HasPrefix(w, "--") && strings.ContainsRune(w[1:], 'c') {
				p.shellC = true
			}
			if !strings.HasPrefix(w, "--") && (strings.HasSuffix(w, "o") || strings.HasSuffix(w, "O")) {
				p.skipNext = true
			}
		default:
			if !t.dynamic {
				p.res.file(w, false)
			}
			p.args("")
		}
	case p.cur == "busybox":
		// busybox APPLET ARG... is APPLET ARG...; the applet itself is
		// part of busybox. Its options (--list, --install) run nothing.
		if opt || t.dynamic {
			p.args("")
		} else {
			p.args(w)
		}
	case p.cur == "sg":
		// sg [-|-l] GROUP [[-c] COMMAND] runs COMMAND with a shell and
		// ignores later words. The sg of util-linux also takes -c and
		// --command before GROUP.
		switch {
		case p.operands == 0 && (w == "-" || w == "-l"):
			// A login shell; GROUP follows.
		case opt:
			if !p.shellCommand(i, "c", "command") {
				p.args("") // --help and --version run nothing
			}
		case p.operands == 0:
			p.operands++
		default:
			if !t.dynamic {
				p.res.parse(w)
			}
			p.args("")
		}
	case p.cur == "trap" && opt:
		// trap -p and trap -l only list.
		p.args("")
	case p.cur == "eval" || (p.cur == "trap" && p.isWord(i+1)):
		// The first word is shell code, as for sh -c; a lone trap
		// operand only resets a signal.
		if !t.dynamic {
			p.res.parse(w)
		}
		p.args("")
	case p.cur == "script" && opt:
		// script -c COMMAND runs COMMAND with the shell, as sh -c.
		p.shellCommand(i, "IOBTtmEoc", "command")
	case p.cur == "." || p.cur == "source":
		if !t.dynamic {
			p.res.file(w, false)
		}
		p.args("")
	case p.cur == "find":
		if !t.quoted && (w == "-exec" || w == "-execdir" || w == "-ok" || w == "-okdir") {
			p.inFind++
			p.mode = modeCmd
		}
	case p.cur == "alias":
		if name, value, ok := strings.Cut(w, "="); ok {
			// alias grep='grep -E' still runs the grep command.
			if f := strings.Fields(value); len(f) == 0 || f[0] != name {
				p.res.define(name)
			}
			// dash and bash in POSIX mode expand aliases in scripts.
			if !t.dynamic {
				p.res.parse(value)
			}
		}
	}
	return i + 1
}

// shellCommand reports whether the option word toks[i] is -c or one of the
// long names, and parses its value, which a shell runs. argOpts is as in
// optionValue.
func (p *parser) shellCommand(i int, argOpts string, long ...string) bool {
	t := p.toks[i]
	v, ok := optionValue(t.word, argOpts, 'c', long...)
	if !ok {
		return false
	}
	// --command= has an empty value; -c and --command use the next word.
	if v == "" && !t.dynamic && !strings.HasSuffix(t.word, "=") && p.isWord(i+1) {
		t = p.toks[i+1]
		v = t.word
	}
	if !t.dynamic {
		p.res.parse(v)
	}
	p.args("")
	return true
}

// su reads toks[i], an argument of su or of runuser without -u, which work
// the same: the first operand is the user, whose shell runs the -c command
// or gets the other operands.
// shortcut: runuser also accepts -u after the command, which is then taken
// for the user; look ahead for -u if scripts use that order.
func (p *parser) su(i int, opt bool) int {
	t := p.toks[i]
	w := t.word
	if opt {
		spec := wrappers["runuser"] // su has the same options, except -u
		if p.shellCommand(i, spec.argOpts, "command", "session-command") {
			return i + 1
		}
		if _, ok := optionValue(w, spec.argOpts, 'u', "user"); ok && p.cur == "runuser" {
			p.exec = true // the first operand is the command
		}
		p.skipNext = spec.takesValue(w)
		return i + 1
	}
	if w == "-" { // su - is su -l
		return i + 1
	}
	if p.operands == 1 && p.endOpts {
		p.args("sh") // after --, the user's shell also gets the options
		return i
	}
	p.operands++
	if p.operands == 2 && !t.dynamic {
		// The shell reads the word after the user as a script.
		// shortcut: also followed when a later -c makes it an argument.
		p.res.file(w, false)
	}
	return i + 1
}

// findCheckers returns the functions defined in src whose body looks a
// command up with command -v, type, which or hash. Their arguments name
// dependencies.
func findCheckers(src string) []string {
	var out []string
	for _, m := range funcDefRe.FindAllStringSubmatchIndex(src, -1) {
		body, _ := balanced(src, m[1], '{', '}', false)
		if lookupRe.MatchString(body) {
			out = append(out, src[m[2]:m[3]])
		}
	}
	return out
}

var (
	// funcDefRe matches "name() {" and "function name {", up to the brace.
	funcDefRe = regexp.MustCompile(`(?m)^[ \t]*(?:function[ \t]+)?([A-Za-z_][A-Za-z0-9_.-]*)[ \t]*(?:\([ \t]*\))?[ \t]*\{`)
	// lookupRe matches a command lookup of a variable: command -v "$1".
	lookupRe = regexp.MustCompile(`\b(?:command[ \t]+-[vV]|type|which|hash)[ \t]+(?:-[A-Za-z]+[ \t]+)*["']?\$`)
)
