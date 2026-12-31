package explain

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/emre-tiryaki/gostest/internal/backend"
	"github.com/emre-tiryaki/gostest/internal/compare"
	"github.com/emre-tiryaki/gostest/internal/distro"
)

var dashCtx = Context{Distro: "debian", Shell: "dash", RefShell: "bash"}

func explain(ref, got backend.Result, c Context) []Reason {
	return Explain(ref, got, compare.Compare(ref, got, compare.Options{}), c)
}

// explainStderr explains a target that printed stderr where the reference
// printed nothing, with the given exit codes.
func explainStderr(stderr string, refExit, gotExit int, c Context) []Reason {
	return explain(backend.Result{ExitCode: refExit}, backend.Result{Stderr: stderr, ExitCode: gotExit}, c)
}

func find(reasons []Reason, k Kind) (Reason, bool) {
	for _, r := range reasons {
		if r.Kind == k {
			return r, true
		}
	}
	return Reason{}, false
}

func mustFind(t *testing.T, reasons []Reason, k Kind, substrings ...string) Reason {
	t.Helper()
	r, ok := find(reasons, k)
	if !ok {
		t.Fatalf("no %s reason in %+v", k, reasons)
	}
	for _, s := range substrings {
		if !strings.Contains(r.Message, s) {
			t.Errorf("%s reason %q should contain %q", k, r.Message, s)
		}
	}
	return r
}

func mustNotFind(t *testing.T, reasons []Reason, k Kind) {
	t.Helper()
	if r, ok := find(reasons, k); ok {
		t.Fatalf("unexpected %s reason: %+v", k, r)
	}
}

func TestNoReasonsWhenMatching(t *testing.T) {
	r := backend.Result{Stdout: "ok\n", Stderr: "warn\n", ExitCode: 0}
	if got := explain(r, r, dashCtx); len(got) != 0 {
		t.Fatalf("matching results need no explanation: %+v", got)
	}
}

func TestReadmeExampleBashism(t *testing.T) {
	ref := backend.Result{Stdout: "matched\n"}
	got := backend.Result{Stderr: "sh: 1: [[: not found\n"}
	reasons := explain(ref, got, dashCtx)
	mustFind(t, reasons, KindBashism, "`[[`", "dash", "bash", "[ ... ]")
	mustFind(t, reasons, KindSilentError, "exit code 0")
	mustNotFind(t, reasons, KindMissingCommand)
	mustNotFind(t, reasons, KindExitCode)
}

func TestBashismBuiltins(t *testing.T) {
	tests := map[string]string{
		"sh: 1: source: not found":    ". file",
		"sh: 1: function: not found":  "name()",
		"sh: 1: declare: not found":   "declare",
		"sh: 1: typeset: not found":   "typeset",
		"sh: 1: shopt: not found":     "shopt",
		"sh: 1: let: not found":       "$((",
		"sh: 1: pushd: not found":     "cd",
		"sh: 1: popd: not found":      "cd",
		"sh: 1: mapfile: not found":   "while read",
		"sh: 1: readarray: not found": "while read",
		"sh: 1: builtin: not found":   "directly",
		"sh: 1: caller: not found":    "caller",
		"sh: 1: compgen: not found":   "completion",
		"sh: 1: complete: not found":  "completion",
		"sh: 1: compopt: not found":   "completion",
		"sh: 1: dirs: not found":      "cd",
		"sh: 1: disown: not found":    "nohup",
		"sh: 1: enable: not found":    "enable",
		"sh: [[: not found":           "[ ... ]",
	}
	for line, hint := range tests {
		t.Run(line, func(t *testing.T) {
			reasons := explainStderr(line+"\n", 0, 0, dashCtx)
			mustFind(t, reasons, KindBashism, hint)
			mustNotFind(t, reasons, KindMissingCommand)
		})
	}
}

func TestBashismMentionsUnknownShellGracefully(t *testing.T) {
	reasons := explainStderr("sh: 1: [[: not found\n", 0, 0, Context{Distro: "x"})
	r := mustFind(t, reasons, KindBashism, "`[[`")
	if strings.Contains(r.Message, "()") || strings.Contains(r.Message, "  ") {
		t.Fatalf("message should not contain empty shell placeholders: %q", r.Message)
	}
}

func TestBadSubstitution(t *testing.T) {
	for _, line := range []string{"sh: 1: Bad substitution", "sh: syntax error: bad substitution"} {
		t.Run(line, func(t *testing.T) {
			reasons := explainStderr(line+"\n", 0, 2, dashCtx)
			mustFind(t, reasons, KindBashism, "parameter expansion", "dash")
			mustNotFind(t, reasons, KindSyntax)
		})
	}
}

func TestUnexpectedOperator(t *testing.T) {
	reasons := explainStderr("sh: 1: [: a: unexpected operator\n", 0, 0, dashCtx)
	mustFind(t, reasons, KindBashism, "==", "=")
}

func TestBashAssignments(t *testing.T) {
	tests := map[string]string{
		"sh: 1: x+=b: not found":          "x+=",
		"sh: 1: x+=a b: not found":        "x+=",
		"./x.sh: 3: list[0]=a: not found": "list[0]=",
		"sh: 1: list[0]+=a: not found":    "list[0]+=",
		"sh: x+=b: not found":             "x+=",
	}
	for line, want := range tests {
		t.Run(line, func(t *testing.T) {
			reasons := explainStderr(line+"\n", 0, 127, dashCtx)
			mustFind(t, reasons, KindBashism, "`"+want+"`", "dash")
			mustNotFind(t, reasons, KindMissingCommand)
		})
	}
}

func TestSyntaxError(t *testing.T) {
	for _, line := range []string{
		`sh: 1: Syntax error: "(" unexpected`,
		`sh: syntax error: unexpected "("`,
		`/bin/sh: -c: line 1: syntax error near unexpected token '('`,
	} {
		t.Run(line, func(t *testing.T) {
			reasons := explainStderr(line+"\n", 0, 2, dashCtx)
			mustFind(t, reasons, KindSyntax, "dash", "(")
		})
	}
}

func TestMissingCommand(t *testing.T) {
	tests := map[string]string{
		"sh: 1: fzf: not found":                                                   "fzf",
		"sh: fzf: not found":                                                      "fzf",
		"bash: line 1: fzf: command not found":                                    "fzf",
		"bash: fzf: command not found":                                            "fzf",
		"/bin/sh: line 1: fzf: command not found":                                 "fzf",
		"zsh:1: command not found: fzf":                                           "fzf",
		"exec: fzf: not found":                                                    "fzf",
		"env: 'python3': No such file or directory":                               "python3",
		"env: ‘python3’: No such file or directory":                               "python3",
		"env: can't execute 'python3': No such file or directory":                 "python3",
		"timeout: failed to run command 'jq': No such file or directory":          "jq",
		"timeout: can't execute 'jq': No such file or directory":                  "jq",
		"time: can't execute 'jq': No such file or directory":                     "jq",
		"nice: 'jq': No such file or directory":                                   "jq",
		"xargs: jq: No such file or directory":                                    "jq",
		"setsid: failed to execute jq: No such file or directory":                 "jq",
		"taskset: failed to execute jq: No such file or directory":                "jq",
		"chrt: failed to execute jq: No such file or directory":                   "jq",
		"unshare: failed to execute jq: No such file or directory":                "jq",
		"prlimit: failed to execute jq: No such file or directory":                "jq",
		"runuser: failed to execute jq: No such file or directory":                "jq",
		"setpriv: failed to execute jq: No such file or directory":                "jq",
		"chroot: failed to run command 'jq': No such file or directory":           "jq",
		"nsenter: failed to execute jq: No such file or directory":                "jq",
		"setarch: failed to execute jq: No such file or directory":                "jq",
		"linux32: failed to execute jq: No such file or directory":                "jq",
		"x86_64: failed to execute jq: No such file or directory":                 "jq",
		"strace: Cannot find executable 'jq'":                                     "jq",
		"strace: Can't stat 'jq': No such file or directory":                      "jq",
		"/usr/bin/time: cannot run jq: No such file or directory":                 "jq",
		"sudo: 'jq': command not found":                                           "jq",
		"bash: line 1: don't: command not found":                                  "don't",
		"/usr/bin/timeout: failed to run command 'jq': No such file or directory": "jq",
		"/usr/bin/env: 'python3': No such file or directory":                      "python3",
		"which: no fzf in (/usr/bin:/bin)":                                        "fzf",
	}
	for line, name := range tests {
		t.Run(line, func(t *testing.T) {
			reasons := explainStderr(line+"\n", 0, 127, Context{Distro: "alpine", Shell: "busybox ash", RefShell: "bash"})
			mustFind(t, reasons, KindMissingCommand, "`"+name+"`", "--pkg alpine=")
			mustNotFind(t, reasons, KindBashism)
			mustNotFind(t, reasons, KindMissingFile)
		})
	}
}

func TestMissingCommandUsesFullDistroName(t *testing.T) {
	reasons := explainStderr("sh: 1: fzf: not found\n", 0, 127, Context{Distro: "ubuntu:22.04", Shell: "dash"})
	mustFind(t, reasons, KindMissingCommand, "--pkg ubuntu:22.04=")
}

func TestMissingExecutablePath(t *testing.T) {
	// dash and busybox report a script whose shebang interpreter is
	// missing exactly like a missing file.
	for _, line := range []string{"sh: 1: ./run.sh: not found", "sh: ./run.sh: not found"} {
		t.Run(line, func(t *testing.T) {
			reasons := explainStderr(line+"\n", 0, 127, dashCtx)
			mustFind(t, reasons, KindMissingInterpreter, "./run.sh", "shebang")
			mustNotFind(t, reasons, KindMissingCommand)
		})
	}
}

func TestBadInterpreter(t *testing.T) {
	reasons := explainStderr("bash: ./run.sh: /usr/bin/zsh: bad interpreter: No such file or directory\n", 0, 126, dashCtx)
	mustFind(t, reasons, KindMissingInterpreter, "./run.sh", "/usr/bin/zsh")
	mustNotFind(t, reasons, KindMissingFile)
}

func TestUnsupportedOption(t *testing.T) {
	tests := []struct {
		stderr, tool, option string
		busybox              bool
	}{
		{"grep: invalid option -- 'P'\nUsage: grep [OPTION]... PATTERNS [FILE]...\n", "grep", "-P", false},
		{"grep: unrecognized option '--perl-regexp'\n", "grep", "--perl-regexp", false},
		{"grep: unrecognized option: P\nBusyBox v1.36.1 (2024-06-10 07:11:47 UTC) multi-call binary.\n", "grep", "-P", true},
		{"sed: illegal option -- r\n", "sed", "-r", false},
		{"/usr/bin/grep: invalid option -- 'P'\n", "grep", "-P", false},
		{"ls: unknown option -- y\n", "ls", "-y", false},
	}
	for _, tt := range tests {
		t.Run(tt.stderr, func(t *testing.T) {
			reasons := explainStderr(tt.stderr, 0, 2, Context{Distro: "alpine", Shell: "busybox ash"})
			r := mustFind(t, reasons, KindUnsupportedOption, "`"+tt.tool+"`", "`"+tt.option+"`")
			if got := strings.Contains(r.Message, "BusyBox implementation"); got != tt.busybox {
				t.Errorf("BusyBox mentioned = %v, want %v: %q", got, tt.busybox, r.Message)
			}
		})
	}
}

func TestMissingFile(t *testing.T) {
	tests := map[string]string{
		"cat: /etc/os-release2: No such file or directory":                     "/etc/os-release2",
		"ls: cannot access 'build': No such file or directory":                 "build",
		"sh: 1: cannot open config.sh: No such file":                           "config.sh",
		"sh: can't open 'config.sh': No such file or directory":                "config.sh",
		"stat: cannot stat '/usr/share/dict/words': No such file or directory": "/usr/share/dict/words",
		"head: cannot open 'list.txt' for reading: No such file or directory":  "list.txt",
		"tac: failed to open 'my list' for reading: No such file or directory": "my list",
		"tar: src: Cannot stat: No such file or directory":                     "src",
		"tar: a.tar: Cannot open: No such file or directory":                   "a.tar",
		"cat: 'my file.txt': No such file or directory":                        "my file.txt",
		"cat: ‘my file.txt’: No such file or directory":                        "my file.txt",
		"mv: cannot move 'a b' to 'no dir/x': No such file or directory":       "no dir/x",
		"sed: can't read in.txt: No such file or directory":                    "in.txt",
		"Can't open perl script \"run.pl\": No such file or directory":         "run.pl",
	}
	for line, path := range tests {
		t.Run(line, func(t *testing.T) {
			reasons := explainStderr(line+"\n", 0, 1, dashCtx)
			mustFind(t, reasons, KindMissingFile, "`"+path+"`")
		})
	}
}

func TestPermissionDenied(t *testing.T) {
	reasons := explainStderr("sh: 1: ./run.sh: Permission denied\n", 0, 126, dashCtx)
	mustFind(t, reasons, KindPermission, "./run.sh")
}

func TestPermissionDeniedQuotedPath(t *testing.T) {
	tests := map[string]string{
		"touch: cannot touch 'a b': Permission denied":           "`a b`",
		"touch: cannot touch ‘a b’: Permission denied":           "`a b`",
		"mkdir: cannot create directory '/x': Permission denied": "`/x`",
	}
	for line, want := range tests {
		t.Run(line, func(t *testing.T) {
			reasons := explainStderr(line+"\n", 0, 1, dashCtx)
			mustFind(t, reasons, KindPermission, want)
		})
	}
}

func TestReadOnly(t *testing.T) {
	reasons := explainStderr("touch: cannot touch 'out.txt': Read-only file system\n", 0, 1, dashCtx)
	mustFind(t, reasons, KindReadOnly, "read-only", "/tmp")
}

func TestOnlyNewStderrLinesAreExplained(t *testing.T) {
	ref := backend.Result{Stderr: "sh: fzf: not found\n", ExitCode: 0}
	got := backend.Result{Stderr: "sh: fzf: not found\nextra\n", ExitCode: 0}
	reasons := explain(ref, got, dashCtx)
	mustNotFind(t, reasons, KindMissingCommand)
	mustFind(t, reasons, KindStderr)
}

func TestReasonsAreDeduplicated(t *testing.T) {
	reasons := explainStderr("sh: 1: [[: not found\nsh: 3: [[: not found\nsh: 5: [[: not found\n", 0, 0, dashCtx)
	n := 0
	for _, r := range reasons {
		if r.Kind == KindBashism {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("got %d bashism reasons, want 1: %+v", n, reasons)
	}
}

func TestTimeout(t *testing.T) {
	ref := backend.Result{Stdout: "done\n"}
	got := backend.Result{TimedOut: true, ExitCode: backend.ExitTimeout, Duration: 30 * time.Second}
	reasons := explain(ref, got, dashCtx)
	if len(reasons) == 0 || reasons[0].Kind != KindTimeout {
		t.Fatalf("timeout should be the first reason: %+v", reasons)
	}
	mustFind(t, reasons, KindTimeout, "30s")
	mustNotFind(t, reasons, KindExitCode)
}

func TestReferenceTimedOut(t *testing.T) {
	ref := backend.Result{TimedOut: true, ExitCode: backend.ExitTimeout}
	got := backend.Result{Stdout: "done\n"}
	mustFind(t, explain(ref, got, dashCtx), KindTimeout, "reference")
}

func TestExitCodeMeanings(t *testing.T) {
	tests := []struct {
		code int
		want string
	}{
		{1, "exit code 1, reference exited 0"},
		{2, "usage"},
		{126, "not executable"},
		{127, "command not found"},
		{137, "signal 9 (killed)"},
		{139, "signal 11 (segmentation fault)"},
		{141, "signal 13 (broken pipe)"},
	}
	for _, tt := range tests {
		reasons := explain(backend.Result{}, backend.Result{ExitCode: tt.code}, dashCtx)
		mustFind(t, reasons, KindExitCode, tt.want)
	}
}

func TestExitCodeReferenceNonZero(t *testing.T) {
	reasons := explain(backend.Result{ExitCode: 3}, backend.Result{ExitCode: 0}, dashCtx)
	mustFind(t, reasons, KindExitCode, "exit code 0, reference exited 3")
}

func TestSilentErrorOnlyWhenExitCodesAreZero(t *testing.T) {
	reasons := explainStderr("sh: 1: fzf: not found\n", 0, 127, dashCtx)
	mustNotFind(t, reasons, KindSilentError)
	reasons = explainStderr("sh: 1: fzf: not found\n", 1, 1, dashCtx)
	mustNotFind(t, reasons, KindSilentError)
	reasons = explainStderr("sh: 1: fzf: not found\n", 0, 0, dashCtx)
	mustFind(t, reasons, KindSilentError)
}

func TestGenericOutputReasons(t *testing.T) {
	reasons := explain(backend.Result{Stdout: "a\n"}, backend.Result{Stdout: "b\n"}, dashCtx)
	mustFind(t, reasons, KindStdout)
	mustNotFind(t, reasons, KindStderr)

	reasons = explain(backend.Result{}, backend.Result{Stderr: "some warning\n"}, dashCtx)
	mustFind(t, reasons, KindStderr)
	mustNotFind(t, reasons, KindStdout)
}

func TestStdoutReasonEvenWithSpecificReasons(t *testing.T) {
	ref := backend.Result{Stdout: "matched\n"}
	got := backend.Result{Stderr: "sh: 1: [[: not found\n"}
	mustFind(t, explain(ref, got, dashCtx), KindStdout)
}

func TestNoGenericStderrReasonWhenExplained(t *testing.T) {
	reasons := explainStderr("sh: 1: fzf: not found\n", 0, 127, dashCtx)
	mustNotFind(t, reasons, KindStderr)
}

func TestIgnoredStderrIsStillUsedForCauses(t *testing.T) {
	ref := backend.Result{Stdout: "matched\n"}
	got := backend.Result{Stderr: "sh: 1: [[: not found\n"}
	cmp := compare.Compare(ref, got, compare.Options{IgnoreStderr: true})
	reasons := Explain(ref, got, cmp, dashCtx)
	mustFind(t, reasons, KindBashism)
	mustNotFind(t, reasons, KindStderr)
}

func TestTruncated(t *testing.T) {
	reasons := explain(backend.Result{Stdout: "a"}, backend.Result{Stdout: "b", Truncated: true}, dashCtx)
	mustFind(t, reasons, KindTruncated, "1 MiB")
}

func TestReasonOrder(t *testing.T) {
	ref := backend.Result{Stdout: "ok\n"}
	got := backend.Result{Stderr: "grep: invalid option -- 'P'\nsh: 1: fzf: not found\n", ExitCode: 127}
	reasons := explain(ref, got, dashCtx)
	var kinds []Kind
	for _, r := range reasons {
		kinds = append(kinds, r.Kind)
	}
	want := []Kind{KindUnsupportedOption, KindMissingCommand, KindExitCode, KindStdout}
	if len(kinds) != len(want) {
		t.Fatalf("kinds = %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("kinds = %v, want %v", kinds, want)
		}
	}
}

func TestManyStderrLinesAreBounded(t *testing.T) {
	var b strings.Builder
	for i := range 10000 {
		b.WriteString("sh: 1: cmd")
		b.WriteString(strings.Repeat("x", i%50))
		b.WriteString(": not found\n")
	}
	start := time.Now()
	reasons := explainStderr(b.String(), 0, 127, dashCtx)
	if time.Since(start) > time.Second {
		t.Fatalf("explaining took %v", time.Since(start))
	}
	n := 0
	for _, r := range reasons {
		if r.Kind == KindMissingCommand {
			n++
		}
	}
	if n == 0 || n > MaxCauses {
		t.Fatalf("got %d missing-command reasons, want 1..%d", n, MaxCauses)
	}
}

var reorderRef = backend.Result{Stdout: "CLAUDE.md\ngo.mod\nMakefile\n"}
var reorderGot = backend.Result{Stdout: "CLAUDE.md\nMakefile\ngo.mod\n"}

func TestNotesReorderedStdout(t *testing.T) {
	c := dashCtx
	c.HostLocale = "en_US.UTF-8"
	cmp := compare.Compare(reorderRef, reorderGot, compare.Options{})
	notes := Notes(cmp, c)
	if len(notes) != 1 {
		t.Fatalf("notes = %+v", notes)
	}
	mustFind(t, notes, KindReordered, "stdout", "different order", "en_US.UTF-8", "--strict-order")
}

func TestNotesReorderedStderr(t *testing.T) {
	cmp := compare.Compare(backend.Result{Stderr: "x\ny\n"}, backend.Result{Stderr: "y\nx\n"}, compare.Options{})
	mustFind(t, Notes(cmp, dashCtx), KindReordered, "stderr", "different order")
}

func TestNotesWithoutHostLocale(t *testing.T) {
	for _, loc := range []string{"", "C", "POSIX", "C.UTF-8"} {
		c := dashCtx
		c.HostLocale = loc
		cmp := compare.Compare(reorderRef, reorderGot, compare.Options{})
		r := mustFind(t, Notes(cmp, c), KindReordered, "different order")
		if strings.Contains(r.Message, "locale") {
			t.Errorf("host locale %q: no locale hint expected: %s", loc, r.Message)
		}
	}
}

func TestNotesNoneWhenNotReordered(t *testing.T) {
	r := backend.Result{Stdout: "a\n"}
	if n := Notes(compare.Compare(r, r, compare.Options{}), dashCtx); n != nil {
		t.Fatalf("notes = %+v", n)
	}
}

func TestExplainReorderedWithStrictOrder(t *testing.T) {
	c := dashCtx
	c.HostLocale = "en_US.UTF-8"
	cmp := compare.Compare(reorderRef, reorderGot, compare.Options{StrictOrder: true})
	reasons := Explain(reorderRef, reorderGot, cmp, c)
	r := mustFind(t, reasons, KindReordered, "stdout", "different order", "en_US.UTF-8")
	if strings.Contains(r.Message, "--strict-order") {
		t.Errorf("under --strict-order the hint to enable it is pointless: %s", r.Message)
	}
	mustNotFind(t, reasons, KindStdout)
}

func TestExplainDifferentContentIsNotReordered(t *testing.T) {
	ref, got := backend.Result{Stdout: "a\nb\n"}, backend.Result{Stdout: "b\nc\n"}
	cmp := compare.Compare(ref, got, compare.Options{StrictOrder: true})
	reasons := Explain(ref, got, cmp, dashCtx)
	mustFind(t, reasons, KindStdout)
	mustNotFind(t, reasons, KindReordered)
}

func TestMissingCommands(t *testing.T) {
	tests := map[string][]string{
		"sh: 1: fzf: not found":                                                    {"fzf"},
		"sh: fzf: not found":                                                       {"fzf"},
		"bash: line 1: fzf: command not found":                                     {"fzf"},
		"zsh:1: command not found: fzf":                                            {"fzf"},
		"env: 'python3': No such file or directory":                                {"python3"},
		"env: can't execute 'python3': No such file or directory":                  {"python3"},
		"time: can't execute 'jq': No such file or directory":                      {"jq"},
		"nohup: failed to run command 'jq': No such file or directory":             {"jq"},
		"stdbuf: failed to run command 'jq': No such file or directory":            {"jq"},
		"ionice: failed to execute jq: No such file or directory":                  {"jq"},
		"flock: failed to execute jq: No such file or directory":                   {"jq"},
		"taskset: failed to execute jq: No such file or directory":                 {"jq"},
		"chrt: failed to execute jq: No such file or directory":                    {"jq"},
		"unshare: failed to execute jq: No such file or directory":                 {"jq"},
		"prlimit: failed to execute jq: No such file or directory":                 {"jq"},
		"runuser: failed to execute jq: No such file or directory":                 {"jq"},
		"setpriv: failed to execute jq: No such file or directory":                 {"jq"},
		"setarch: failed to execute jq: No such file or directory":                 {"jq"},
		"linux64: failed to execute jq: No such file or directory":                 {"jq"},
		"i386: failed to execute jq: No such file or directory":                    {"jq"},
		"chroot: failed to run command 'jq': No such file or directory":            {"jq"},
		"nsenter: failed to execute jq: No such file or directory":                 {"jq"},
		"strace: Cannot find executable 'jq'":                                      {"jq"},
		"strace: Can't stat 'jq': No such file or directory":                       {"jq"},
		"/usr/bin/time: cannot run jq: No such file or directory":                  {"jq"},
		"nice: jq: No such file or directory (os error 2)":                         {"jq"},
		"sudo: jq: command not found":                                              {"jq"},
		"sudo: 'jq': command not found":                                            {"jq"},
		"bash: line 1: don't: command not found":                                   nil,
		"/usr/bin/nohup: failed to run command 'jq': No such file or directory":    {"jq"},
		"/usr/bin/xargs: cannot open input file 'list': No such file or directory": nil,
		"timeout: failed to run command './run.sh': No such file or directory":     nil,
		"xargs: cannot open input file 'list': No such file or directory":          nil,
		"which: no fzf in (/usr/bin:/bin)":                                         {"fzf"},
		"bash: ./run.sh: /usr/bin/zsh: bad interpreter: No such file or directory": {"zsh"},
		"sh: 1: [[: not found":                                                     nil,
		"sh: source: not found":                                                    nil,
		"sh: 1: ./run.sh: not found":                                               nil,
		"sh: 1: /opt/tool/bin/x: not found":                                        nil,
		"Error: not found":                                                         nil,
		"Error: fzf: not found":                                                    nil,
		"sh: 1: exec: fzf: not found":                                              {"fzf"},
		"./run.sh: line 2: fzf: not found":                                         {"fzf"},
		"grep: invalid option -- 'P'":                                              nil,
		"cat: /etc/foo: No such file or directory":                                 nil,
	}
	for line, want := range tests {
		t.Run(line, func(t *testing.T) {
			got := MissingCommands(backend.Result{}, backend.Result{Stderr: line + "\n"})
			if !slices.Equal(got, want) {
				t.Errorf("MissingCommands = %q, want %q", got, want)
			}
		})
	}
}

// The timeout and stdbuf of uutils, and its nice in Ubuntu 25.10, do not name the command.
func TestWrapperErrorWithoutCommandName(t *testing.T) {
	for line, wrapper := range map[string]string{
		"timeout: failed to execute process: No such file or directory (os error 2)":          "timeout",
		"/usr/bin/timeout: failed to execute process: No such file or directory (os error 2)": "timeout",
		"stdbuf: failed to execute process: No such file or directory":                        "stdbuf",
		"nice: execvp: No such file or directory (os error 2)":                                "nice",
	} {
		t.Run(line, func(t *testing.T) {
			got := backend.Result{Stderr: line + "\n"}
			if cmds := MissingCommands(backend.Result{}, got); len(cmds) != 0 {
				t.Errorf("MissingCommands = %q, want none", cmds)
			}
			reasons := explainStderr(got.Stderr, 0, 127, dashCtx)
			mustFind(t, reasons, KindMissingCommand, "`"+wrapper+"`", "does not name")
			for _, r := range reasons {
				if strings.Contains(r.Message, "`process`") || strings.Contains(r.Message, "`execvp`") {
					t.Errorf("not a command: %s", r.Message)
				}
			}
		})
	}
}

func TestMissingCommandsOnlyNewAndUnique(t *testing.T) {
	ref := backend.Result{Stderr: "sh: jq: not found\n"}
	got := backend.Result{Stderr: "sh: jq: not found\nsh: fzf: not found\nsh: curl: not found\nsh: fzf: not found\nbash: line 3: curl: command not found\n"}
	if cmds := MissingCommands(ref, got); !slices.Equal(cmds, []string{"fzf", "curl"}) {
		t.Errorf("MissingCommands = %q, want [fzf curl]: jq is missing on the host too", cmds)
	}
}

func TestMissingCommandsSkipsBashBuiltins(t *testing.T) {
	got := backend.Result{Stderr: "sh: 1: disown: not found\nsh: 2: builtin: not found\nsh: 3: jq: not found\n"}
	if cmds := MissingCommands(backend.Result{}, got); !slices.Equal(cmds, []string{"jq"}) {
		t.Errorf("MissingCommands = %q, want only jq", cmds)
	}
}

func TestMissingCommandsRejectsUnsafeNames(t *testing.T) {
	got := MissingCommands(backend.Result{}, backend.Result{Stderr: "sh: $(id): not found\nsh: -x: not found\nsh: a'b: not found\n"})
	if len(got) != 0 {
		t.Errorf("MissingCommands = %q, want none", got)
	}
}

func TestMissingCommandWithoutPackage(t *testing.T) {
	c := Context{Distro: "alpine", Shell: "busybox ash", NotProvided: []string{"fzf"}}
	reasons := explainStderr("sh: fzf: not found\n", 0, 127, c)
	mustFind(t, reasons, KindMissingCommand, "`fzf`", "no package", "--pkg alpine=")

	reasons = explainStderr("sh: jq: not found\n", 0, 127, c)
	r := mustFind(t, reasons, KindMissingCommand, "`jq`")
	if strings.Contains(r.Message, "no package") {
		t.Errorf("jq was not tried, reason %q should not say no package was found", r.Message)
	}
}

func TestMountedScriptWithMissingInterpreter(t *testing.T) {
	ref := backend.Result{Stdout: "ok\n"}
	got := backend.Result{Stderr: "/bin/sh: mytool: not found\n", ExitCode: 127}
	c := Context{Distro: "alpine", Shell: "busybox ash", MountedInterpreters: map[string]string{"mytool": "bash"}}
	reasons := Explain(ref, got, compare.Compare(ref, got, compare.Options{}), c)
	mustFind(t, reasons, KindMissingInterpreter, "`mytool`", "`bash`", "--pkg alpine=")
	for _, r := range reasons {
		if r.Kind == KindMissingCommand {
			t.Errorf("unexpected missing-command reason %q", r.Message)
		}
	}
}

func TestMissingCommandsSkipsThoseTheHostWordsDifferently(t *testing.T) {
	bash := "/bin/sh: line 1: jqq: command not found\n"
	dash := "/bin/sh: 1: jqq: not found\n"
	for _, tt := range []struct{ name, ref, got string }{
		{"bash host", bash, dash},
		{"dash host", dash, bash},
		{"busybox target", bash, "/bin/sh: jqq: not found\n"},
		{"env on the host", "env: 'jqq': No such file or directory\n", dash},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := MissingCommands(backend.Result{Stderr: tt.ref}, backend.Result{Stderr: tt.got + "sh: fzf: not found\n"})
			if !slices.Equal(got, []string{"fzf"}) {
				t.Errorf("MissingCommands = %q, want [fzf]: jqq is missing on the host too", got)
			}
		})
	}
}

func TestRedirectIntoMissingDirectory(t *testing.T) {
	for line, dir := range map[string]string{
		"sh: 1: cannot create /nonexistent/x: Directory nonexistent": "/nonexistent",
		"sh: can't create /nonexistent/x: nonexistent directory":     "/nonexistent",
		"sh: 1: cannot create out/log.txt: Directory nonexistent":    "out",
	} {
		t.Run(line, func(t *testing.T) {
			mustFind(t, explainStderr(line+"\n", 0, 2, dashCtx), KindMissingFile, "`"+dir+"`")
		})
	}
}

func TestDashUnsupportedFeatures(t *testing.T) {
	tests := map[string]string{
		"sh: 0: Illegal option -o pipefail":                      "-o pipefail",
		"/bin/sh: 0: Illegal option --":                          "--",
		"sh: 1: local: -a: bad variable name":                    "local -a",
		"sh: 1: test: a: unexpected operator":                    "test",
		`sh: 1: arithmetic expression: expecting primary: "x++"`: "x++",
		"sh: 1: printf: %q: invalid directive":                   "%q",
	}
	for line, want := range tests {
		t.Run(line, func(t *testing.T) {
			reasons := explainStderr(line+"\n", 0, 2, dashCtx)
			mustFind(t, reasons, KindBashism, "`"+want+"`", "dash")
		})
	}
}

func TestDashBuiltinErrors(t *testing.T) {
	tests := map[string]string{
		"sh: 1: set: Illegal option -o pipefail": "set -o pipefail",
		"sh: 1: read: Illegal option -a":         "read -a",
		"./x.sh: 3: exec: -a: not found":         "exec -a",
		"trap: ERR: bad trap":                    "trap ... ERR",
	}
	for line, want := range tests {
		t.Run(line, func(t *testing.T) {
			reasons := explainStderr(line+"\n", 0, 2, Context{Distro: "debian", Shell: "dash", RefShell: "bash"})
			mustFind(t, reasons, KindBashism, "`"+want+"`", "dash")
			mustNotFind(t, reasons, KindMissingCommand)
		})
	}
}

var wslCtx = Context{Distro: "wsl", Shell: "dash", RefShell: "bash", WSL: true}

func TestWSLWindowsProgram(t *testing.T) {
	reasons := explainStderr("gostest: cmd.exe: Windows interop is simulated, Windows programs cannot run\n", 127, 1, wslCtx)
	mustFind(t, reasons, KindWSL, "`cmd.exe`", "Windows program")
	mustNotFind(t, reasons, KindStderr)
}

func TestWSLWindowsProgramWithoutStub(t *testing.T) {
	const stderr = "/bin/sh: 1: clip.exe: not found\n"
	reasons := explainStderr(stderr, 0, 127, wslCtx)
	mustFind(t, reasons, KindWSL, "`clip.exe`", "Windows program")
	mustNotFind(t, reasons, KindMissingCommand)

	// Elsewhere it is a command like any other.
	mustFind(t, explainStderr(stderr, 0, 127, dashCtx), KindMissingCommand, "`clip.exe`")

	// Windows ignores the case of file names.
	reasons = explainStderr("/bin/sh: 1: CMD.EXE: not found\n", 0, 127, wslCtx)
	mustFind(t, reasons, KindWSL, "`CMD.EXE`", "Windows program")
	mustNotFind(t, reasons, KindMissingCommand)
}

func TestWSLWindowsProgramByPath(t *testing.T) {
	const clip, spaced = "/mnt/c/Windows/System32/clip.exe", "/mnt/c/Program Files/a b/x.exe"
	for _, tt := range []struct{ stderr, program string }{
		{"./s.sh: line 2: " + clip + ": No such file or directory\n", clip},
		{"./s.sh: line 2: " + spaced + ": No such file or directory\n", spaced},
		{"./s.sh: 2: " + clip + ": not found\n", clip},
		{"./s.sh: 2: " + spaced + ": not found\n", spaced},
		{"./s.sh: 2: exec: " + spaced + ": not found\n", spaced},
		{"./s.sh: 2: /mnt/c/Windows/CLIP.EXE: not found\n", "/mnt/c/Windows/CLIP.EXE"},
		{"env: '" + clip + "': No such file or directory\n", clip},
		{"env: '" + spaced + "': No such file or directory\n", spaced},
		{"timeout: failed to run command '" + spaced + "': No such file or directory\n", spaced},
		{"nice: '" + spaced + "': No such file or directory\n", spaced},
		// The nice of uutils, in Ubuntu since 26.04.
		{"nice: " + spaced + ": No such file or directory (os error 2)\n", spaced},
		{"nohup: failed to run command '" + spaced + "': No such file or directory\n", spaced},
		{"setsid: failed to execute " + spaced + ": No such file or directory\n", spaced},
		{"xargs: " + spaced + ": No such file or directory\n", spaced},
		{"chroot: failed to run command '" + spaced + "': No such file or directory (os error 2)\n", spaced},
		{"stdbuf: failed to run command '" + spaced + "': No such file or directory\n", spaced},
		{"chrt: failed to execute " + spaced + ": No such file or directory\n", spaced},
		{"flock: failed to execute " + spaced + ": No such file or directory\n", spaced},
		{"ionice: failed to execute " + spaced + ": No such file or directory\n", spaced},
		{"nsenter: failed to execute " + spaced + ": No such file or directory\n", spaced},
		{"prlimit: failed to execute " + spaced + ": No such file or directory\n", spaced},
		{"runuser: failed to execute " + spaced + ": No such file or directory\n", spaced},
		{"setpriv: failed to execute " + spaced + ": No such file or directory\n", spaced},
		{"taskset: failed to execute " + spaced + ": No such file or directory\n", spaced},
		{"unshare: failed to execute " + spaced + ": No such file or directory\n", spaced},
		{"/usr/bin/time: cannot run " + spaced + ": No such file or directory\n", spaced},
		{"strace: Can't stat '" + spaced + "': No such file or directory\n", spaced},
		{"strace: Cannot stat '" + spaced + "': No such file or directory\n", spaced},
		{"sudo: " + spaced + ": command not found\n", spaced},
		{"sudo: '" + spaced + "': command not found\n", spaced},
		{"sudo: 'clip.exe': command not found\n", "clip.exe"},
	} {
		t.Run(tt.stderr, func(t *testing.T) {
			reasons := explainStderr(tt.stderr, 0, 127, wslCtx)
			mustFind(t, reasons, KindWSL, "`"+tt.program+"`", "Windows program")
			mustNotFind(t, reasons, KindMissingFile)
			mustNotFind(t, reasons, KindMissingInterpreter)
			mustNotFind(t, explainStderr(tt.stderr, 0, 127, dashCtx), KindWSL)
		})
	}
}

// Reading a missing .exe does not run it, nor does running a Linux program.
func TestWSLMissingFileIsNotAWindowsProgram(t *testing.T) {
	for _, stderr := range []string{
		"cat: /mnt/c/setup.exe: No such file or directory\n",
		"ls: cannot access '/mnt/c/setup.exe': No such file or directory\n",
		"./s.sh: line 2: /mnt/c/tools/run.sh: No such file or directory\n",
	} {
		reasons := explainStderr(stderr, 0, 1, wslCtx)
		mustFind(t, reasons, KindMissingFile)
		mustNotFind(t, reasons, KindWSL)
	}
}

func TestWSLKernelRelease(t *testing.T) {
	ref := backend.Result{Stdout: "7.3.7-arch1-1\n"}
	got := backend.Result{Stdout: "6.6.87.2-microsoft-standard-WSL2\n"}
	mustFind(t, explain(ref, got, wslCtx), KindWSL, "uname")
	mustNotFind(t, explain(ref, got, dashCtx), KindWSL)
	mustFind(t, explain(backend.Result{}, backend.Result{Stderr: got.Stdout}, wslCtx), KindWSL, "uname")

	// The host is WSL too: the release is not what differs.
	mustNotFind(t, explain(backend.Result{Stdout: "6.6.1-microsoft-standard-WSL2\n"}, got, wslCtx), KindWSL)
}

var macosCtx = Context{Distro: "macos", Shell: "bash 3.2", RefShell: "bash", MacOS: true}

// The same error has several causes, so the reason only offers them: "cat <(x)",
// "coproc P (x)" and a stray "(" all stop at the "(".
const macosSyntax = "if it uses process substitution, <(...) or >(...), run the script with /bin/bash, as the /bin/sh of macOS does not have it; &>>, |&, ;& and coproc need a newer bash"

func TestMacOSDifferences(t *testing.T) {
	// Messages of bash 3.2 and the BSD tools.
	tests := []struct {
		stderr string
		kind   Kind
		want   string
	}{
		{"./a.sh: line 2: declare: -A: invalid option", KindBashism, "`declare -A` needs a newer bash"},
		{"/bin/sh: line 0: shopt: globstar: invalid shell option name", KindBashism, "`shopt globstar` needs a newer bash"},
		{"/bin/sh: mapfile: command not found", KindBashism, "`mapfile` needs a newer bash"},
		{"/bin/sh: ${x,,}: bad substitution", KindBashism, "${var,,}"},
		{"/bin/sh: -c: line 0: syntax error near unexpected token `>'", KindSyntax, macosSyntax},
		{"sed: 1: \"f\": invalid command code f", KindUnsupportedOption, "sed -i.bak"},
		{"sed: 1: \"1i hello\": command i expects \\ followed by text", KindUnsupportedOption, "BSD sed"},
		{"date: illegal option -- d", KindUnsupportedOption, "`-d`"},
		{"grep: invalid option -- P", KindUnsupportedOption, "`-P`"},
		{"/bin/sh: timeout: command not found", KindMissingCommand, "macOS"},
		{"env: python3: No such file or directory", KindMissingCommand, "macOS"},
		{"xargs: jq: No such file or directory", KindMissingCommand, "macOS"},
		{"/bin/sh: coproc: command not found", KindBashism, "`coproc` needs a newer bash"},
		{"/bin/sh: -c: line 0: syntax error near unexpected token `('", KindSyntax, macosSyntax},
		{"/bin/sh: -c: line 0: syntax error near unexpected token `<'", KindSyntax, macosSyntax},
		{"gostest: cannot open /root/my dir as user 1000; the command did not run", KindPermission, "user 1000 cannot open the working directory `/root/my dir`"},
	}
	for _, tt := range tests {
		t.Run(tt.stderr, func(t *testing.T) {
			r := mustFind(t, explainStderr(tt.stderr+"\n", 0, 1, macosCtx), tt.kind, tt.want)
			if strings.Contains(r.Message, "--pkg") {
				t.Errorf("packages cannot be installed on macOS: %q", r.Message)
			}
		})
	}
}

func TestBash4HintsAreOnlyForMacOS(t *testing.T) {
	mustFind(t, explainStderr("sh: mapfile: command not found\n", 0, 127, dashCtx), KindBashism, "while read")
	mustNotFind(t, explainStderr("sed: 1: \"f\": invalid command code f\n", 0, 1, dashCtx), KindUnsupportedOption)
}

// FuzzExplain exercises arbitrary stderr without needing a shell or container.
// Seed messages are drawn from the existing shell and wrapper regressions.
func FuzzExplain(f *testing.F) {
	f.Add("", "", false, false)
	f.Add("", "sh: 1: fzf: not found\n", false, false)
	f.Add("sh: 1: fzf: not found\n", "sh: 1: fzf: not found\n", false, false)
	f.Add("", "sh: 1: fzf: not found\n", false, true)
	f.Add("", "sh: 1: [[: not found\n", false, false)
	f.Add("", "timeout: can't execute 'jq': No such file or directory\n", false, false)
	f.Add("", "sh: 1: fzf: not found\nbash: fzf: command not found\n", false, false)
	f.Add("first\nsecond\n", "second\nfirst\n", true, false)
	f.Add("first\nsecond\n", "second\nfirst\n", false, false)
	f.Add("warn\r\n", "warn\n", false, false)
	f.Add("", "\xff\x00", false, false)
	f.Add("", "sh: 1: ./run.sh: not found\n", false, false)
	f.Add("", "./a.sh: line 2: declare: -A: invalid option\n", false, false)
	f.Add("", "./s.sh: 2: /mnt/c/Windows/CLIP.EXE: not found\n", false, false)
	f.Add("", "6.6.87.2-microsoft-standard-WSL2\n", false, false)

	f.Fuzz(func(t *testing.T, refStderr, gotStderr string, strict, ignore bool) {
		// Keep the fuzz worker focused on diagnostic parsing rather than
		// spending its time constructing large line diffs.
		if len(refStderr)+len(gotStderr) > 8192 {
			return
		}
		ref := backend.Result{Stderr: refStderr}
		got := backend.Result{Stderr: gotStderr}
		cmp := compare.Compare(ref, got, compare.Options{
			StrictOrder:  strict,
			IgnoreStderr: ignore,
		})
		for _, name := range MissingCommands(ref, got) {
			if !distro.ValidCommandName(name) {
				t.Fatalf("invalid command name %q", name)
			}
		}
		for _, c := range []Context{dashCtx, macosCtx, wslCtx} {
			reasons := Explain(ref, got, cmp, c)
			if cmp.Match() {
				if len(reasons) != 0 {
					t.Fatalf("%s: matching runs need no reasons: %+v", c.Distro, reasons)
				}
				continue
			}
			if len(reasons) == 0 {
				t.Fatalf("%s: different stderr needs an explanation", c.Distro)
			}
			seen := make(map[Reason]bool)
			for _, r := range reasons {
				if r.Kind == "" || r.Message == "" {
					t.Fatalf("%s: empty reason: %+v", c.Distro, r)
				}
				if seen[r] {
					t.Fatalf("%s: duplicate reason: %+v", c.Distro, r)
				}
				seen[r] = true
			}
		}
	})
}
