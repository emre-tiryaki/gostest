// Package explain turns the difference between a target result and the
// reference into human readable reasons: not just "it failed", but which
// shell feature, command, option or file is the likely cause.
package explain

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/emre-tiryaki/gostest/internal/backend"
	"github.com/emre-tiryaki/gostest/internal/compare"
	"github.com/emre-tiryaki/gostest/internal/distro"
)

// Kind classifies a reason.
type Kind string

// Reason kinds, roughly from most to least specific.
const (
	KindTimeout            Kind = "timeout"
	KindBashism            Kind = "bashism"
	KindSyntax             Kind = "syntax"
	KindMissingCommand     Kind = "missing-command"
	KindMissingInterpreter Kind = "missing-interpreter"
	KindUnsupportedOption  Kind = "unsupported-option"
	KindMissingFile        Kind = "missing-file"
	KindPermission         Kind = "permission"
	KindReadOnly           Kind = "read-only"
	KindSilentError        Kind = "silent-error"
	KindExitCode           Kind = "exit-code"
	KindStdout             Kind = "stdout"
	KindStderr             Kind = "stderr"
	KindTruncated          Kind = "truncated"
	KindReordered          Kind = "reordered"
	KindInstalled          Kind = "installed"
	KindWSL                Kind = "wsl"
)

// Reason explains one aspect of a difference.
type Reason struct {
	Kind    Kind   `json:"kind"`
	Message string `json:"message"`
}

// Context describes the environments being compared.
type Context struct {
	// Distro is the target distribution name, e.g. "alpine".
	Distro string
	// Shell is what /bin/sh is in the target, e.g. "dash".
	Shell string
	// RefShell is what /bin/sh is on the host.
	RefShell string
	// HostLocale is the collation locale of the host, e.g. "en_US.UTF-8";
	// empty when none is set.
	HostLocale string
	// NotProvided lists commands that were installed automatically
	// without success because no package provides them.
	NotProvided []string
	// MountedInterpreters maps host tools mounted into the target to the
	// interpreter of their shebang line.
	MountedInterpreters map[string]string
	// WSL is set when the target simulates WSL2.
	WSL bool
	// MacOS is set when the target simulates macOS.
	MacOS bool
}

// MaxCauses bounds the number of causes derived from stderr.
const MaxCauses = 10

// wslRelease is part of the kernel release of WSL2.
const wslRelease = "microsoft-standard-WSL2"

// maxLines bounds how many new stderr lines are analysed.
const maxLines = 500

// Explain returns the reasons why got differs from the reference ref, most
// important first: timeouts, causes found in the new stderr lines, silent
// failures, exit codes and finally generic output differences. It returns
// nil when cmp reports a match.
func Explain(ref, got backend.Result, cmp compare.Comparison, c Context) []Reason {
	if cmp.Match() {
		return nil
	}
	var out []Reason
	seen := map[Reason]bool{}
	add := func(r Reason) {
		if !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}

	switch {
	case got.TimedOut && !ref.TimedOut:
		add(Reason{KindTimeout, fmt.Sprintf("timed out after %s; the reference finished in %s", round(got.Duration), round(ref.Duration))})
	case ref.TimedOut && !got.TimedOut:
		add(Reason{KindTimeout, "the reference run timed out, but this run finished; the results cannot be compared reliably"})
	}

	// BusyBox prints its banner on a separate line after usage errors.
	busybox := strings.Contains(got.Stderr, "BusyBox")
	causes := 0
	for _, line := range newLines(ref.Stderr, got.Stderr) {
		r, ok := diagnose(line, c, busybox)
		if !ok || seen[r] {
			continue
		}
		add(r)
		if causes++; causes == MaxCauses {
			break
		}
	}

	if causes > 0 && cmp.ExitCodeMatch && got.ExitCode == 0 {
		add(Reason{KindSilentError, "errors were printed but /bin/sh kept going and returned exit code 0 like the reference: checking the exit code alone would call this run a success"})
	}
	if !cmp.ExitCodeMatch && !got.TimedOut && !ref.TimedOut {
		add(Reason{KindExitCode, exitMessage(got.ExitCode, ref.ExitCode)})
	}
	if c.WSL && strings.Contains(got.Stdout+got.Stderr, wslRelease) && !strings.Contains(ref.Stdout+ref.Stderr, wslRelease) {
		add(Reason{KindWSL, "the output contains the WSL2 kernel release that uname reports here; on the host it reports another kernel"})
	}
	if !cmp.StdoutMatch {
		if compare.SameLines(ref.Stdout, got.Stdout) {
			add(reordered("stdout", c, true))
		} else {
			add(Reason{KindStdout, "stdout differs from the reference"})
		}
	}
	if !cmp.StderrMatch && causes == 0 {
		if compare.SameLines(ref.Stderr, got.Stderr) {
			add(reordered("stderr", c, true))
		} else {
			add(Reason{KindStderr, "stderr differs from the reference"})
		}
	}
	if got.Truncated {
		add(Reason{KindTruncated, fmt.Sprintf("output was truncated at %d MiB; later differences are not shown", backend.MaxOutput>>20)})
	}
	return out
}

func round(d time.Duration) time.Duration {
	if d >= time.Second {
		return d.Round(100 * time.Millisecond)
	}
	return d.Round(time.Millisecond)
}

// newLines returns the non-empty lines of got that do not appear in ref.
func newLines(ref, got string) []string {
	known := map[string]bool{}
	for l := range strings.SplitSeq(ref, "\n") {
		known[strings.TrimSpace(l)] = true
	}
	var out []string
	for l := range strings.SplitSeq(got, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || known[l] {
			continue
		}
		known[l] = true
		if out = append(out, l); len(out) == maxLines {
			break
		}
	}
	return out
}

// shellDesc describes the target and reference shells for messages, e.g.
// " (here /bin/sh is dash, on the host it is bash)".
func shellDesc(c Context) string {
	switch {
	case known(c.Shell) && known(c.RefShell):
		return fmt.Sprintf(" (here /bin/sh is %s, on the host it is %s)", c.Shell, c.RefShell)
	case known(c.Shell):
		return fmt.Sprintf(" (here /bin/sh is %s)", c.Shell)
	}
	return ""
}

func known(shell string) bool { return shell != "" && shell != "unknown" }

// bashisms maps bash/ksh-only keywords and builtins to a POSIX alternative.
var bashisms = map[string]string{
	"[[":        "use [ ... ] or case instead",
	"source":    "use . file instead",
	"function":  "define functions as name() { ...; } instead",
	"declare":   "declare is bash-only; use plain assignments",
	"typeset":   "typeset is ksh/bash-only; use plain assignments",
	"shopt":     "shopt options only exist in bash",
	"let":       "use $(( ... )) arithmetic instead",
	"pushd":     "use cd (and remember the old directory) instead",
	"popd":      "use cd (and remember the old directory) instead",
	"mapfile":   "read lines with a while read loop instead",
	"readarray": "read lines with a while read loop instead",
	"builtin":   "call the command directly instead",
	"caller":    "caller is bash-only and has no POSIX equivalent",
	"compgen":   "programmable completion only exists in bash",
	"complete":  "programmable completion only exists in bash",
	"coproc":    "use a background job and a named pipe (mkfifo) instead",
	"compopt":   "programmable completion only exists in bash",
	"dirs":      "use cd (and remember the old directory) instead",
	"disown":    "start the job with nohup instead",
	"enable":    "enable is bash-only; builtins cannot be loaded or disabled here",
}

// wrapperError starts the error of a program that cannot run the command it is given.
const wrapperError = `(?:\S*/)?(?:chroot|chrt|env|flock|ionice|nice|nohup|nsenter|prlimit|runuser|setpriv|setsid|stdbuf|taskset|time|timeout|unshare|xargs): (?:can't execute |cannot run |failed to (?:run command|execute) )?`

var (
	// Printed by the Windows programs of the simulated wsl target.
	reInterop = regexp.MustCompile(`^gostest: (\S+): Windows interop is simulated`)
	// A Windows program run by its path, which often has spaces: bash
	// "s.sh: line 2: /mnt/c/x.exe: No such file", dash "s.sh: 2: /mnt/c/x.exe: not found",
	// "env: '/mnt/c/x.exe': No such file", with "(os error 2)" from uutils. Tools that
	// only read the file print neither a line number nor a wrapper's name.
	reWindowsPath    = regexp.MustCompile(`^(?:.+?: (?:line )?\d+: (?:exec: )?|` + wrapperError + `|sudo: |strace: Can(?:not|'t) stat )['‘]?(/mnt/[a-z]/[^:]+(?i:\.exe))['’]?: (?:(?:command )?not found|No such file or directory(?: \(os error 2\))?)$`)
	reBadInterpreter = regexp.MustCompile(`(\S+): (\S+): bad interpreter`)
	reWrapperMissing = regexp.MustCompile(`^` + wrapperError + `['‘]?([^'’:\s]+)['’]?: No such file`)
	// uutils does not name the command: "timeout: failed to execute process: No such file".
	reWrapperUnnamed = regexp.MustCompile(`^(?:\S*/)?(?:(nice): execvp|(stdbuf|timeout): failed to execute process): No such file`)
	reStraceMissing  = regexp.MustCompile(`^(?:\S*/)?strace: Can(?:not|'t) (?:find executable|stat) '([^'\s]+)'`)
	reWhich          = regexp.MustCompile(`^which: no (\S+) in `)
	reZshNotFound    = regexp.MustCompile(`command not found: (\S+)`)
	reCmdNotFound    = regexp.MustCompile(`['‘]?(\S+?)['’]?: command not found`)
	// dash "sh: 1: x", BusyBox "sh: x" / "./s.sh: line 2: x", "sh: 1: exec: x".
	// Without a line number, only a shell name may come first.
	reNotFound = regexp.MustCompile(`^(?:(?:\S*/)?(?:ash|bash|dash|ksh|mksh|sh|zsh|exec)|\S+: (?:line )?\d+)(?:: exec)?: (\S+): not found$`)
	// dash: "sh: 1: set: Illegal option -o pipefail", "sh: 1: exec: -a: not found",
	// "sh: 1: local: -a: bad variable name".
	reBuiltinOption = regexp.MustCompile(`: \d+: ([a-z]+): (?:Illegal option (-.+)|(-\S+): (?:not found|bad variable name))$`)
	reBadTrap       = regexp.MustCompile(`^trap: (\S+): bad trap$`)
	reOption        = regexp.MustCompile(`^(\S+?): (?:invalid|unrecognized|illegal|unknown) option\b(.*)$`)
	reBadSubst      = regexp.MustCompile(`(?i)bad substitution`)
	reUnexpectedOp  = regexp.MustCompile(`(\[|\btest): .*unexpected operator`)
	reShellOption   = regexp.MustCompile(`^\S+: 0: Illegal option (-.+)$`)
	reArithmetic    = regexp.MustCompile(`arithmetic expression: expecting \S+: "(.*)"$`)
	rePrintf        = regexp.MustCompile(`printf: (%\S*): invalid directive$`)
	reSyntax        = regexp.MustCompile(`(?i)syntax error:?\s*(.*)$`)
	reReadOnly      = regexp.MustCompile(`Read-only file system`)
	rePermission    = regexp.MustCompile(`(?:['‘]([^'’]+)['’]|(\S+)): Permission denied`)
	reNoDirectory   = regexp.MustCompile(`(?:cannot|can't) create (.+): (?:Directory nonexistent|nonexistent directory)$`)
	reFileOp        = regexp.MustCompile(`(?:cannot access|cannot open|can't open|cannot stat|can't cd to|cannot touch)\s+['‘"]?([^'’":]+?)['’"]?(?::|$)`)
	// head "cannot open 'x' for reading: No such file", tar "x: Cannot stat: No such file".
	reNoSuchFile = regexp.MustCompile(`(?:['‘"]([^'’"]+)['’"]|([^\s:'‘’"]+))(?: for reading|: Cannot (?:open|stat))?: No such file`)
	// dash runs x+=1 and a[0]=1 as commands: "sh: 1: x+=1: not found".
	reBashAssign = regexp.MustCompile(`^\S+: (?:(?:line )?\d+: )?([A-Za-z_]\w*(?:\[[^\]]*\]\+?|\+)=).*: not found$`)
)

var (
	// bash 3.2: "sh: line 0: declare: -A: invalid option",
	// "sh: line 0: shopt: globstar: invalid shell option name".
	reNewBashOption = regexp.MustCompile(`: ([a-z]+): (\S+): invalid (?:shell )?option(?: name)?$`)
	// BSD sed: `sed: 1: "f": invalid command code f`.
	reBSDSed = regexp.MustCompile(`^sed: \d+: ".*`)
	// Printed by the /bin/sh of the simulated macOS (backend/macos/sh).
	reNoWorkingDir = regexp.MustCompile(`^gostest: cannot open (.+) as user (\d+); the command did not run$`)
	// bash 3.2 in POSIX mode: "cat <(x)" stops at the "(", "cat < <(x)" at the "<".
	reProcessSubst = regexp.MustCompile("syntax error near unexpected token `[(<]'$")
)

// needsNewerBash explains the use of a feature that bash 3.2 lacks.
func needsNewerBash(what string) Reason {
	return Reason{KindBashism, what + " needs a newer bash: macOS has bash 3.2 as both /bin/sh and /bin/bash"}
}

// diagnoseMacOS finds causes that only the bash 3.2 and the BSD tools of
// macOS have.
func diagnoseMacOS(line string) (Reason, bool) {
	if m := reNoWorkingDir.FindStringSubmatch(line); m != nil {
		return Reason{KindPermission, fmt.Sprintf("the command did not run: user %s cannot open the working directory `%s`, and commands do not run as root in the simulated macOS; let others read it (chmod o+rx) or test a copy that they can read", m[2], m[1])}, true
	}
	if m := reNewBashOption.FindStringSubmatch(line); m != nil {
		return needsNewerBash(fmt.Sprintf("`%s %s`", m[1], m[2])), true
	}
	if reBadSubst.MatchString(line) {
		return needsNewerBash("parameter expansion such as ${var,,}, ${var^^} or ${var@Q}"), true
	}
	if reProcessSubst.MatchString(line) {
		return Reason{KindSyntax, "the /bin/sh of macOS, bash 3.2 in POSIX mode, cannot parse process substitution <(...); run the script with /bin/bash, which can"}, true
	}
	if reSyntax.MatchString(line) {
		return Reason{KindSyntax, "bash 3.2, the /bin/sh and /bin/bash of macOS, cannot parse the script; &>>, |&, ;& and coproc need a newer bash, and >(...) only works in /bin/bash"}, true
	}
	if reBSDSed.MatchString(line) {
		return Reason{KindUnsupportedOption, "macOS has BSD sed, which cannot parse the sed script; its -i takes the next argument as the backup suffix, so write `sed -i.bak ...`, which GNU sed accepts too"}, true
	}
	return Reason{}, false
}

// diagnose finds the cause behind one stderr line. Rules are ordered from
// most to least specific; the first that matches wins.
func diagnose(line string, c Context, busybox bool) (Reason, bool) {
	if c.MacOS {
		if r, ok := diagnoseMacOS(line); ok {
			return r, true
		}
	}
	if m := reInterop.FindStringSubmatch(line); m != nil {
		return windowsProgram(m[1]), true
	}
	if m := reWindowsPath.FindStringSubmatch(line); m != nil && c.WSL {
		return windowsProgram(m[1]), true
	}
	if m := reBadInterpreter.FindStringSubmatch(line); m != nil {
		return Reason{KindMissingInterpreter, fmt.Sprintf("`%s` cannot run: its shebang interpreter `%s` does not exist here", m[1], m[2])}, true
	}
	if m := reBashAssign.FindStringSubmatch(line); m != nil {
		return Reason{KindBashism, fmt.Sprintf("the assignment `%s` is run as a command%s: += and array elements are bash/ksh features, use x=\"${x}...\" and plain variables instead", m[1], shellDesc(c))}, true
	}
	if m := reBuiltinOption.FindStringSubmatch(line); m != nil {
		return Reason{KindBashism, fmt.Sprintf("the shell builtin does not support `%s %s`%s", m[1], m[2]+m[3], shellDesc(c))}, true
	}
	if m := reBadTrap.FindStringSubmatch(line); m != nil {
		return Reason{KindBashism, fmt.Sprintf("`trap ... %s` is not supported%s", m[1], shellDesc(c))}, true
	}
	if m := reWrapperUnnamed.FindStringSubmatch(line); m != nil {
		return Reason{KindMissingCommand, fmt.Sprintf("the command that `%s` should run does not exist here; the error does not name it", m[1]+m[2])}, true
	}
	for _, re := range []*regexp.Regexp{reWrapperMissing, reStraceMissing, reWhich, reZshNotFound, reCmdNotFound, reNotFound} {
		if m := re.FindStringSubmatch(line); m != nil {
			return notFound(m[1], c), true
		}
	}
	if m := reOption.FindStringSubmatch(line); m != nil {
		return unsupportedOption(path.Base(m[1]), m[2], busybox), true
	}
	if reBadSubst.MatchString(line) {
		return Reason{KindBashism, "bash-only parameter expansion such as ${var:0:3}, ${var//a/b} or ${var^^} is not supported" + shellDesc(c)}, true
	}
	if m := reUnexpectedOp.FindStringSubmatch(line); m != nil {
		return Reason{KindBashism, fmt.Sprintf("`%s` got an operator it does not know%s; `==` is a bash extension, POSIX `[` compares strings with `=`", m[1], shellDesc(c))}, true
	}
	if m := reShellOption.FindStringSubmatch(line); m != nil {
		return Reason{KindBashism, fmt.Sprintf("the shell was started with `%s`, which it does not support%s", m[1], shellDesc(c))}, true
	}
	if m := reArithmetic.FindStringSubmatch(line); m != nil {
		return Reason{KindBashism, fmt.Sprintf("the shell cannot evaluate `%s`%s; ++, -- and ** in $(( ... )) are bash extensions", m[1], shellDesc(c))}, true
	}
	if m := rePrintf.FindStringSubmatch(line); m != nil {
		return Reason{KindBashism, fmt.Sprintf("the printf builtin does not support `%s`%s", m[1], shellDesc(c))}, true
	}
	if m := reSyntax.FindStringSubmatch(line); m != nil {
		detail := strings.TrimSpace(m[1])
		if detail != "" {
			detail = " (" + detail + ")"
		}
		return Reason{KindSyntax, "/bin/sh cannot parse the script" + detail + shellDesc(c) + "; arrays, process substitution <(...) and the function keyword are common bash-only culprits"}, true
	}
	if reReadOnly.MatchString(line) {
		return Reason{KindReadOnly, "the working directory is mounted read-only in containers; write temporary files under /tmp instead"}, true
	}
	if m := rePermission.FindStringSubmatch(line); m != nil {
		return Reason{KindPermission, fmt.Sprintf("permission denied for `%s`; check its file mode (is it executable?)", m[1]+m[2])}, true
	}
	if m := reNoDirectory.FindStringSubmatch(line); m != nil {
		return missingFile(path.Dir(m[1])), true
	}
	if m := reFileOp.FindStringSubmatch(line); m != nil {
		return missingFile(m[1]), true
	}
	if m := reNoSuchFile.FindStringSubmatch(line); m != nil {
		return missingFile(m[1] + m[2]), true
	}
	return Reason{}, false
}

// MissingCommands returns the commands that got reports as not found while
// the reference does not, without duplicates and in order of appearance:
// the candidates for installing automatically. Shells word these errors
// differently, so the names the reference reports are compared, not its
// lines. A missing shebang interpreter counts by its base name (/bin/bash
// -> bash). Shell keywords such as [[, paths and names that are not safe to
// look up are left out.
func MissingCommands(ref, got backend.Result) []string {
	var onHost, out []string
	if ref.Stderr != "" {
		// With an empty reference, these are all the names ref reports.
		onHost = MissingCommands(backend.Result{}, ref)
	}
	add := func(name string) {
		if _, bashism := bashisms[name]; bashism || !distro.ValidCommandName(name) || slices.Contains(onHost, name) || slices.Contains(out, name) {
			return
		}
		out = append(out, name)
	}
	for _, line := range newLines(ref.Stderr, got.Stderr) {
		if m := reBadInterpreter.FindStringSubmatch(line); m != nil {
			add(path.Base(m[2]))
			continue
		}
		if reWrapperUnnamed.MatchString(line) {
			continue
		}
		for _, re := range []*regexp.Regexp{reWrapperMissing, reStraceMissing, reWhich, reZshNotFound, reCmdNotFound, reNotFound} {
			if m := re.FindStringSubmatch(line); m != nil {
				add(m[1])
				break
			}
		}
	}
	return out
}

// IsWindowsProgram reports whether name is that of a Windows program, whose
// case Windows ignores.
func IsWindowsProgram(name string) bool {
	return strings.HasSuffix(strings.ToLower(name), ".exe")
}

func windowsProgram(name string) Reason {
	return Reason{KindWSL, fmt.Sprintf("`%s` is a Windows program: WSL would run it, but gostest only simulates WSL, so test this part on Windows", name)}
}

func notFound(name string, c Context) Reason {
	// Only a few Windows programs have a stand-in that says so itself.
	if c.WSL && IsWindowsProgram(name) {
		return windowsProgram(name)
	}
	if hint, ok := bashisms[name]; ok {
		if c.MacOS {
			return needsNewerBash("`" + name + "`")
		}
		return Reason{KindBashism, fmt.Sprintf("`%s` is not available%s: it is a bash/ksh feature, %s", name, shellDesc(c), hint)}
	}
	if interp, ok := c.MountedInterpreters[name]; ok {
		d := c.Distro
		if d == "" {
			d = "<distro>"
		}
		return Reason{KindMissingInterpreter, fmt.Sprintf("`%s` is mounted from the host, but its interpreter `%s` is not installed here; add its package with --pkg %s=<package>", name, interp, d)}
	}
	if strings.Contains(name, "/") {
		return Reason{KindMissingInterpreter, fmt.Sprintf("`%s` could not be executed: the file or the interpreter in its shebang line does not exist here", name)}
	}
	if c.MacOS {
		return Reason{KindMissingCommand, fmt.Sprintf("`%s` does not exist in the simulated macOS; a Mac has it only if the user installed it, or if it is one of the few commands the simulation lacks (such as jq and pgrep)", name)}
	}
	distro := c.Distro
	if distro == "" {
		distro = "<distro>"
	}
	if slices.Contains(c.NotProvided, name) {
		return Reason{KindMissingCommand, fmt.Sprintf("`%s` is not installed here and no package providing it was found; add its package with --pkg %s=<package>", name, distro)}
	}
	return Reason{KindMissingCommand, fmt.Sprintf("`%s` is not installed here; add its package with --pkg %s=<package>", name, distro)}
}

func unsupportedOption(tool, rest string, busybox bool) Reason {
	opt := strings.TrimSpace(rest)
	opt = strings.TrimPrefix(opt, "--")
	opt = strings.Trim(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(opt), ":")), `'‘’"`)
	if f := strings.Fields(opt); len(f) > 0 {
		opt = f[0]
	}
	switch {
	case opt == "":
		opt = "an option"
	case strings.HasPrefix(opt, "-"):
	case len(opt) == 1:
		opt = "-" + opt
	default:
		opt = "--" + opt
	}
	msg := fmt.Sprintf("`%s` does not support option `%s` here; core tools differ between distributions (GNU, BusyBox, BSD)", tool, opt)
	if busybox {
		msg = fmt.Sprintf("`%s` here is the BusyBox implementation and does not support option `%s`", tool, opt)
	}
	return Reason{KindUnsupportedOption, msg}
}

func missingFile(p string) Reason {
	return Reason{KindMissingFile, fmt.Sprintf("`%s` does not exist here; paths and file layouts differ between distributions", p)}
}

func exitMessage(code, ref int) string {
	msg := fmt.Sprintf("exit code %d, reference exited %d", code, ref)
	switch {
	case code == 2:
		msg += " (2 usually means a usage error or a misused shell builtin)"
	case code == 126:
		msg += " (126: found but not executable)"
	case code == 127:
		msg += " (127: command not found)"
	case code > 128 && code < 128+65:
		sig := syscall.Signal(code - 128)
		msg += fmt.Sprintf(" (killed by signal %d (%s))", int(sig), sig)
	}
	return msg
}

// Notes returns remarks about a run that are not differences, such as
// streams that matched only because their order was ignored.
func Notes(cmp compare.Comparison, c Context) []Reason {
	var out []Reason
	if cmp.StdoutReordered {
		out = append(out, reordered("stdout", c, false))
	}
	if cmp.StderrReordered {
		out = append(out, reordered("stderr", c, false))
	}
	return out
}

// reordered describes a stream with the same lines as the reference in a
// different order. strict is set when the order is being compared, so the
// hint to enable --strict-order is left out.
func reordered(stream string, c Context, strict bool) Reason {
	msg := stream + " has the same lines in a different order"
	loc := c.HostLocale
	switch {
	case loc != "" && !cLocale(loc) && strict:
		msg += fmt.Sprintf(" (host locale %s, which the container does not inherit; LC_ALL=C in the command makes them agree)", loc)
	case loc != "" && !cLocale(loc):
		msg += fmt.Sprintf(" (host locale %s, which the container does not inherit)", loc)
	}
	if !strict {
		msg += "; --strict-order fails this"
	}
	return Reason{KindReordered, msg}
}

// cLocale reports whether loc collates by byte value like the C locale.
func cLocale(loc string) bool {
	return loc == "C" || loc == "POSIX" || strings.HasPrefix(loc, "C.")
}
