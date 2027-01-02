package deps

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCommands(t *testing.T) {
	tests := []struct {
		name   string
		script string
		want   []string
	}{
		{"empty", "", nil},
		{"simple", "curl -fsSL https://example.com", []string{"curl"}},
		{"order and duplicates", "jq . a.json; curl x; jq . b.json", []string{"jq", "curl"}},
		{"pipeline", "ps aux | grep foo | awk '{print $2}' | sort -u", []string{"ps", "grep", "awk", "sort"}},
		{"and or", "git pull && make || notify-send failed", []string{"git", "make", "notify-send"}},
		{"background", "sleep 1 & wait", []string{"sleep"}},
		{"newlines", "tar xf a.tar\nunzip b.zip\n", []string{"tar", "unzip"}},
		{"builtins left out", "cd /tmp; echo hi; printf '%s\\n' x; test -f a; [ -d b ]; read x; export A=1; set -e; true; false; exit 0", nil},
		{"bashisms left out", "local x; declare -a y; shopt -s nullglob; source ./lib.sh; [[ -n $x ]] && let i++", nil},
		{"arguments are not commands", "grep -r curl .", []string{"grep"}},
		{"assignments before a command", "LC_ALL=C FOO='a b' sort file", []string{"sort"}},
		{"assignment only", "X=1 Y=2", nil},
		{"comments", "# curl is not used\nwget x # jq neither", []string{"wget"}},
		{"hash inside a word", "echo a#b; sed s#a#b# f", []string{"sed"}},
		{"apostrophe in an array comment", "a=(\n  x # don't\n)\ncurl y", []string{"curl"}},
		{"parenthesis in a substitution comment", "v=$(\n  # step 1) fetch\n  git log\n)", []string{"git"}},
		{"hash inside a substitution word", "v=$(echo a#); curl y", []string{"curl"}},
		{"apostrophe in a quoted default", "echo \"${x:-can't}\"\ncurl y", []string{"curl"}},
		{"quoted pattern in a quoted expansion", "echo \"${x#'}'}\"; curl y", []string{"curl"}},
		{"single quotes", "echo 'curl; jq' ; date", []string{"date"}},
		{"double quotes", `echo "curl; jq" ; date`, []string{"date"}},
		{"quoted command name", `"jq" . f; 'yq' . g`, []string{"jq", "yq"}},
		{"escaped separator", `echo a\; curl`, nil},
		{"dynamic command name", `$CC -o a a.c; "${TOOL}" x; $(which cc) y`, []string{"which", "cc"}},
		{"command substitution", "x=$(git rev-parse HEAD); echo \"$(date +%s)\"", []string{"git", "date"}},
		{"nested substitution", "echo $(basename $(dirname $(pwd)))", []string{"basename", "dirname"}},
		{"backticks", "v=`uname -r`", []string{"uname"}},
		{"negated arithmetic", "if !((count)); then ls; fi", []string{"ls"}},
		{"redirected negated subshell", "if !(grep x f)2>/dev/null; then curl y; fi", []string{"grep", "curl"}},
		{"negated subshell before then", "if !(grep x f)then :; fi", []string{"grep"}},
		{"negated glob in test", "[[ $x == !(a|b) && date == $b ]]; jq .", []string{"jq"}},
		{"arithmetic is not a command", "echo $((1 + 2)); i=$(( i * 3 ))", nil},
		{"parameter expansion", "echo ${x:-$(id -u)} ${#y} ${z//a/b}", []string{"id"}},
		{"process substitution", "diff <(sort a) <(sort b)", []string{"diff", "sort"}},
		{"redirections", "make >out.log 2>&1 </dev/null; cat >>log 2>/dev/null", []string{"make", "cat"}},
		{"redirection before command", ">out 2>&1 curl x", []string{"curl"}},
		{"here string", "base64 -d <<<\"$x\"", []string{"base64"}},
		{"heredoc body skipped", "cat <<EOF\ncurl not run\njq neither\nEOF\nwc -l f", []string{"cat", "wc"}},
		{"heredoc with tabs", "cat <<-END\n\tcurl\n\tEND\nwc f", []string{"cat", "wc"}},
		{"quoted heredoc", "cat <<'EOF'\n$(curl x)\nEOF\nwc f", []string{"cat", "wc"}},
		{"heredoc expansions", "cat <<EOF\nnow: $(date)\nEOF", []string{"cat", "date"}},
		{"two heredocs", "cat <<A <<B\na\nA\nb\nB\ntr a b", []string{"cat", "tr"}},
		{"extended glob arguments", "ls *.@(jpg|png) ?(one|two) *(red|blue) +(a|b)", []string{"ls"}},
		{"negated glob", "shopt -s extglob; rm !(keep|lib)", []string{"rm"}},
		{"hash in negated glob", "ls !(#tag|lib); date", []string{"ls", "date"}},
		{"closing parenthesis in negated heredoc", "!(cat <<'EOF'\n) don't stop\nEOF\n); jq .", []string{"cat", "jq"}},
		{"case with extended glob", "case $x in +([0-9])) foo;; !(a|b)) baz;; esac; bar", []string{"foo", "baz", "bar"}},
		{"nested globs", "ls dir/@(foo|+(bar|baz)).txt; date", []string{"ls", "date"}},
		{"parentheses in extended glob", "ls @((a|b)c|curl); jq .", []string{"ls", "jq"}},
		{"glob with substitutions", "ls @(a|$(basename file)|'$(literal)'); date", []string{"ls", "basename", "date"}},
		{"negated subshell", "if !(grep x f | sort); then notify-send failed; fi", []string{"grep", "sort", "notify-send"}},
		{"comment in negated subshell", "if !(\n  # don't stop\n  grep x f\n); then curl y; fi\njq .", []string{"grep", "curl", "jq"}},
		{"substitution in negated subshell comment", "!(\n # $(curl x)\n ls\n); jq .", []string{"ls", "jq"}},
		{"heredoc in negated subshell", "if !(cat <<EOF\ndon't stop\nEOF\n); then curl y; fi\njq .", []string{"cat", "curl", "jq"}},
		{"comment before quoted parenthesis", "if !(\n  # don't stop\n  grep x f\n); then curl y; fi\nsed 's/)//' f\njq .", []string{"grep", "curl", "sed", "jq"}},
		{"heredoc before quoted parenthesis", "if !(cat <<EOF\ndon't stop\nEOF\n); then curl y; fi\nsed 's/)//' f\njq .", []string{"cat", "curl", "sed", "jq"}},
		{"function name ending in bang", "warn!() { curl x; }; jq .", []string{"curl", "jq"}},
		{"timed negated subshell", "time !(grep x f); jq .", []string{"grep", "jq"}},
		{"case in negated subshell", "!(case $x in a) grep x f;; esac)", []string{"grep"}},
		{"subshell and group", "(cd x && make); { gzip f; }", []string{"make", "gzip"}},
		{"if", "if grep -q x f; then curl a; elif wget b; then :; else jq c; fi", []string{"grep", "curl", "wget", "jq"}},
		{"negation", "if ! command -v git >/dev/null; then apt-get install git; fi", []string{"git", "apt-get"}},
		{"while and until", "while read l; do md5sum \"$l\"; done < f; until ping -c1 h; do sleep 1; done", []string{"md5sum", "ping", "sleep"}},
		{"for", "for f in curl wget *.sh; do shellcheck \"$f\"; done", []string{"shellcheck"}},
		{"for without in", "for a; do stat \"$a\"; done", []string{"stat"}},
		{"case", "case $1 in\n  start|run) systemctl start x ;;\n  (stop) systemctl stop x;;\n  *) logger bad ;;\nesac", []string{"systemctl", "logger"}},
		{"case words are not commands", "case curl in curl) date;; esac", []string{"date"}},
		{"function definitions", "build() { make all; }\nfunction deploy { rsync -a . h:; }\nbuild; deploy", []string{"make", "rsync"}},
		{"function defined later", "main; main() { tar cf a b; }", []string{"tar"}},
		{"function with spaces", "f () (curl x)\nf", []string{"curl"}},
		{"alias", "alias ll='ls -l'; ll", []string{"ls"}},
		{"alias value", "alias get='curl -fsSL'\nget https://x", []string{"curl"}},
		{"alias of itself", "alias grep='grep -E'; alias sudo='sudo '; grep x f; sudo make", []string{"grep", "sudo", "make"}},
		{"wrappers", "env -i PATH=/bin FOO=1 curl x; exec nginx -g x; nohup node app.js & nice -n 5 gzip f; sudo -u root apt-get update", []string{"env", "curl", "nginx", "nohup", "node", "nice", "gzip", "sudo", "apt-get"}},
		{"command builtin", "command ls; command -p cat f", []string{"ls", "cat"}},
		{"chroot and prlimit", "chroot /srv jq .; prlimit --nofile=10 curl x; prlimit -p 42 -o VALUE", []string{"chroot", "jq", "prlimit", "curl"}},
		{"runuser and setpriv", "runuser -u bob -- jq .; setpriv --reuid=0 jq .; setpriv --dump", []string{"runuser", "jq", "setpriv"}},
		{"time", "time make", []string{"make"}},
		{"timeout and xargs", "timeout 5s curl x; find . -name '*.go' | xargs -0 -n1 gofmt -l", []string{"timeout", "curl", "find", "xargs", "gofmt"}},
		{"find exec", `find . -type f -exec sha256sum {} \; -exec chmod 644 {} +`, []string{"find", "sha256sum", "chmod"}},
		{"checked commands", "command -v jq >/dev/null || type yq; hash git 2>/dev/null; which -a node", []string{"jq", "yq", "git", "which", "node"}},
		{"sh -c", "sh -c 'curl x | jq .'; bash -ec \"wget y\"", []string{"sh", "curl", "jq", "bash", "wget"}},
		{"interpreters", "python3 script.py; perl -e 'print 1'; node -e x", []string{"python3", "perl", "node"}},
		{"paths left out", "./build.sh; ../x; /opt/tool/bin/run", nil},
		{"wrapper by path", "/usr/bin/env ls", []string{"ls"}},
		{"invalid names left out", "a=; =b; ++ x", nil},
		{"keywords as arguments", "echo if then fi; grep done f", []string{"grep"}},
		{"reserved word in argument position", "echo do; ls", []string{"ls"}},
		{"pipe stderr", "make |& tee log", []string{"make", "tee"}},
		{"line continuation", "curl \\\n  -o f \\\n  https://x && unzip f", []string{"curl", "unzip"}},
		{"unterminated quote", "echo 'oops; curl x", nil},
		{"unterminated substitution", "echo $(date", []string{"date"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Commands(tt.script); !slices.Equal(got, tt.want) {
				t.Errorf("Commands(%q)\n got %q\nwant %q", tt.script, got, tt.want)
			}
		})
	}
}

func TestCommandsNeverPanics(t *testing.T) {
	inputs := []string{"$(", "`", "${", "<<", "<<EOF", "case", "case x in", "for", "function", "f(", "((", "$((", "'", "\"", "\\", "a |", "&&", ";;", ")", "}", "<(", "cat <<", "x=$(", "sh -c"}
	for _, in := range inputs {
		Commands(in)
		Commands(in + " curl")
	}
}

func write(t *testing.T, dir, name, content string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestScanCommandOnly(t *testing.T) {
	if got := Scan("curl x | jq .", t.TempDir()); !slices.Equal(got, []string{"curl", "jq"}) {
		t.Errorf("Scan = %q", got)
	}
}

func TestScanFollowsExecutedScript(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "install.sh", "#!/bin/bash\nset -e\ncurl -fsSL x | tar xz\n", 0o755)
	got := Scan("./install.sh --prefix /opt", dir)
	want := []string{"bash", "curl", "tar"}
	if !slices.Equal(got, want) {
		t.Errorf("Scan = %q, want %q", got, want)
	}
}

func TestScanEnvShebang(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "run", "#!/usr/bin/env -S bash -e\ngit status\n", 0o755)
	if got, want := Scan("./run", dir), []string{"bash", "git"}; !slices.Equal(got, want) {
		t.Errorf("Scan = %q, want %q", got, want)
	}
}

func TestScanNonShellScript(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "tool.py", "#!/usr/bin/env python3\nimport os\nos.system('curl x')\n", 0o755)
	if got, want := Scan("./tool.py", dir), []string{"python3"}; !slices.Equal(got, want) {
		t.Errorf("Scan = %q, want %q (python code is not parsed)", got, want)
	}
}

func TestScanScriptWithoutShebang(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "plain.sh", "rsync -a src/ dst/\n", 0o755)
	if got, want := Scan("./plain.sh", dir), []string{"rsync"}; !slices.Equal(got, want) {
		t.Errorf("Scan = %q, want %q", got, want)
	}
}

func TestScanScriptGivenToShell(t *testing.T) {
	dir := t.TempDir()
	// The shell named on the command line runs it: its shebang is not used.
	write(t, dir, "a.sh", "#!/bin/zsh\nxz -d f\n", 0o644)
	write(t, dir, "b.sh", "zstd -d g\n", 0o644)
	got := Scan("sh a.sh && bash -x b.sh arg", dir)
	want := []string{"sh", "bash", "xz", "zstd"}
	if !slices.Equal(got, want) {
		t.Errorf("Scan = %q, want %q", got, want)
	}
}

func TestScanScriptGivenToUserShell(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "run.sh", "jq . f\n", 0o644)
	tests := map[string][]string{
		"runuser bob ./run.sh curl":   {"runuser", "jq"},
		"runuser bob -- ./run.sh":     {"runuser", "jq"},
		"runuser bob -- -e ./run.sh":  {"runuser", "jq"},
		"su - bob ./run.sh":           {"su", "jq"},
		"runuser bob x ./run.sh":      {"runuser"},
		"runuser -s /bin/sh ./run.sh": {"runuser"},
	}
	for command, want := range tests {
		if got := Scan(command, dir); !slices.Equal(got, want) {
			t.Errorf("Scan(%q) = %q, want %q", command, got, want)
		}
	}
}

func TestScanSourcedFile(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "lib/common.sh", "log() { logger \"$@\"; }\n", 0o644)
	write(t, dir, "main.sh", "#!/bin/sh\n. ./lib/common.sh\nsource lib/common.sh\nlog hi\n", 0o755)
	if got, want := Scan("./main.sh", dir), []string{"sh", "logger"}; !slices.Equal(got, want) {
		t.Errorf("Scan = %q, want %q", got, want)
	}
}

func TestScanFunctionsFromSourcedFile(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "lib.sh", "fetch() { curl \"$1\"; }\n", 0o644)
	if got, want := Scan(". ./lib.sh; fetch x", dir), []string{"curl"}; !slices.Equal(got, want) {
		t.Errorf("Scan = %q, want %q (fetch is a function of lib.sh)", got, want)
	}
}

func TestScanNested(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.sh", "#!/bin/sh\n./scripts/b.sh\n", 0o755)
	write(t, dir, "scripts/b.sh", "#!/bin/sh\njq . f\n", 0o755)
	if got, want := Scan("./a.sh", dir), []string{"sh", "jq"}; !slices.Equal(got, want) {
		t.Errorf("Scan = %q, want %q", got, want)
	}
}

func TestScanRelativeToScriptDirIsNotGuessed(t *testing.T) {
	// Paths in a script are relative to the working directory, not to the
	// script.
	dir := t.TempDir()
	write(t, dir, "sub/a.sh", "#!/bin/sh\n./b.sh\n", 0o755)
	write(t, dir, "sub/b.sh", "#!/bin/sh\njq . f\n", 0o755)
	if got, want := Scan("./sub/a.sh", dir), []string{"sh"}; !slices.Equal(got, want) {
		t.Errorf("Scan = %q, want %q", got, want)
	}
}

func TestScanCycles(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.sh", "#!/bin/sh\n./b.sh\ngzip f\n", 0o755)
	write(t, dir, "b.sh", "#!/bin/sh\n./a.sh\nbzip2 f\n", 0o755)
	if got, want := Scan("./a.sh", dir), []string{"sh", "gzip", "bzip2"}; !slices.Equal(got, want) {
		t.Errorf("Scan = %q, want %q", got, want)
	}
}

func TestScanAbsolutePath(t *testing.T) {
	dir := t.TempDir()
	p := write(t, dir, "x.sh", "#!/bin/dash\nfile f\n", 0o755)
	if got, want := Scan(p, t.TempDir()), []string{"dash", "file"}; !slices.Equal(got, want) {
		t.Errorf("Scan = %q, want %q", got, want)
	}
}

func TestScanSkipsMissingAndBinaryFiles(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "bin", "\x7fELF\x02\x01\x01\x00curl\x00", 0o755)
	if err := os.Mkdir(filepath.Join(dir, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, want := Scan("./missing.sh; ./bin; ./d; sh nope.sh", dir), []string{"sh"}; !slices.Equal(got, want) {
		t.Errorf("Scan = %q, want %q", got, want)
	}
}

func TestScanSkipsHugeFiles(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "big.sh", "#!/bin/sh\ncurl x\n"+strings.Repeat("# filler\n", MaxFileSize/9+1), 0o755)
	if got, want := Scan("./big.sh", dir), []string{"sh"}; !slices.Equal(got, want) {
		t.Errorf("Scan = %q, want %q (the body of a file over MaxFileSize is not parsed)", got, want)
	}
}

func TestScanDynamicPathsAreNotFollowed(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.sh", "#!/bin/sh\ncurl x\n", 0o755)
	if got := Scan("$PWD/a.sh; ./*.sh", dir); len(got) != 0 {
		t.Errorf("Scan = %q, want nothing", got)
	}
}

func TestCheckerFunctions(t *testing.T) {
	check := `dep_ch() { command -v "$1" >/dev/null || exit 1; }` + "\n"
	failover := `dep_ch_failover() {
    [ -z "$1" ] && return 1
    prog=${1%%,*}
    command -v "$prog" >/dev/null 2>&1 && printf "%s" "$prog" && return 0
    [ "$1" != "$prog" ] && dep_ch_failover "${1#*,}"
}` + "\n"
	tests := []struct {
		name, script string
		want         []string
	}{
		{"single argument", check + `dep_ch "patch"; dep_ch sed`, []string{"patch", "sed"}},
		{"comma list", failover + `x=$(dep_ch_failover "mpv,vlc") || exit 1`, []string{"mpv", "vlc"}},
		{"paths in a list are skipped", failover + `dep_ch_failover "iina,/Applications/IINA.app/Contents/MacOS/iina-cli,mpv"`, []string{"iina", "mpv"}},
		{"dynamic arguments", check + `dep_ch "$menu"; dep_ch "mpv,$HOME/x"`, nil},
		{"function keyword", "function need { type \"$1\" >/dev/null; }\nneed jq", []string{"jq"}},
		{"which and hash", "a() { which \"$1\"; }\nb() { hash \"$1\"; }\na x; b y", []string{"which", "x", "y"}},
		{"command -v with a literal is not a checker", "has_git() { command -v git; }\nhas_git foo", []string{"git"}},
		{"options are skipped", check + `dep_ch -q jq`, []string{"jq"}},
		{"unrelated function", "log() { echo \"$1\"; }\nlog hello", nil},
		{"unused checker", check, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Commands(tt.script); !slices.Equal(got, tt.want) {
				t.Errorf("Commands\n got %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestWrapperOptionsWithSeparateValues(t *testing.T) {
	tests := []struct {
		script string
		want   []string
	}{
		{"timeout --signal KILL --kill-after 3 5 curl", []string{"timeout", "curl"}},
		{"timeout --signal=KILL 5 curl", []string{"timeout", "curl"}},
		{"sudo --user root --group wheel id", []string{"sudo", "id"}},
		{"env --unset FOO --chdir /tmp jq", []string{"env", "jq"}},
		// The -S value is the command line env runs.
		{"env -S 'xz -d' f", []string{"env", "xz"}},
		{"env --split-string 'xz -d' f", []string{"env", "xz"}},
		{"env -iS 'xz -d' f", []string{"env", "xz"}},
		{"env -S'xz -d' f", []string{"env", "xz"}},
		{"env --split-string='xz -d' f", []string{"env", "xz"}},
		// An empty -S value leaves the next operand as the command.
		{"env -S '' xz f", []string{"env", "xz"}},
		{"env -S\"$x\" xz f", []string{"env"}},
		// A lone - is -i.
		{"env - xz f", []string{"env", "xz"}},
		{"env - PATH=/bin xz f", []string{"env", "xz"}},
		{"env --split-string= xz f", []string{"env", "xz"}},
		{"nice --adjustment 5 gzip", []string{"nice", "gzip"}},
		{"xargs --max-args 1 curl", []string{"xargs", "curl"}},
		{"stdbuf --output L awk 1", []string{"stdbuf", "awk"}},
		{"sudo -nu root id", []string{"sudo", "id"}},
		{"xargs -rn 1 curl", []string{"xargs", "curl"}},
		{"timeout -vk 3 5 curl", []string{"timeout", "curl"}},
		// The value is part of the word.
		{"xargs -rn1 curl", []string{"xargs", "curl"}},
		{"sudo -uroot id", []string{"sudo", "id"}},
		// Long flags without a value.
		{"sudo --non-interactive id", []string{"sudo", "id"}},
	}
	for _, tt := range tests {
		if got := Commands(tt.script); !slices.Equal(got, tt.want) {
			t.Errorf("Commands(%q) = %q, want %q", tt.script, got, tt.want)
		}
	}
}

func TestShellOptionGroupTakesValue(t *testing.T) {
	tests := map[string][]string{
		"bash -euo pipefail -c 'jq .'": {"bash", "jq"},
		"bash -eo pipefail -c 'jq .'":  {"bash", "jq"},
		"bash +eO extglob -c 'jq .'":   {"bash", "jq"},
		"sh -o errexit -c 'jq .'":      {"sh", "jq"},
	}
	for script, want := range tests {
		if got := Commands(script); !slices.Equal(got, want) {
			t.Errorf("Commands(%q) = %v, want %v", script, got, want)
		}
	}
}

func TestScanFollowsScriptAfterShellOptionGroup(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "build.sh", "jq .\n", 0o644)
	got := Scan("bash -euo pipefail build.sh", dir)
	if want := []string{"bash", "jq"}; !slices.Equal(got, want) {
		t.Errorf("Scan = %v, want %v", got, want)
	}
}

func TestCommandsSkipsDoubleBracketTests(t *testing.T) {
	tests := map[string][]string{
		`[[ $level =~ ^(error|warning)$ ]] && jq .`:              {"jq"},
		`[[ -n $a && date == "$b" ]]`:                            nil,
		`if [[ $x == y || sort -nt z ]]; then curl x; fi`:        {"curl"},
		"[[ -n $a &&\n date ]]; wget x":                          {"wget"},
		`[[ -n $(git status) && $(<f) == [[:digit:]]* ]] || tar`: {"git", "tar"},
		// Unterminated: the rest is still scanned.
		`[[ -n $a && curl x`: {"curl"},
	}
	for script, want := range tests {
		if got := Commands(script); !slices.Equal(got, want) {
			t.Errorf("Commands(%q) = %q, want %q", script, got, want)
		}
	}
}

func TestCommandsInEvalAndTrapStrings(t *testing.T) {
	tests := map[string][]string{
		`eval 'jq . f'`:                       {"jq"},
		`eval "curl x; git status"`:           {"curl", "git"},
		`eval wget x`:                         {"wget"},
		`eval "$cmd"; date`:                   {"date"},
		`eval "$(ssh-agent -s)"`:              {"ssh-agent"},
		`trap 'rm -f "$tmp"' EXIT`:            {"rm"},
		`trap -- 'pkill -P $$' INT TERM`:      {"pkill"},
		`cleanup() { rm x; }; trap cleanup 0`: {"rm"},
		`trap "$handler" EXIT; date`:          {"date"},
		// Resetting, ignoring or listing traps runs nothing.
		`trap - EXIT; trap '' INT; trap -p; trap INT`: nil,
		`trap -p INT TERM; trap -l`:                   nil,
	}
	for script, want := range tests {
		if got := Commands(script); !slices.Equal(got, want) {
			t.Errorf("Commands(%q) = %q, want %q", script, got, want)
		}
	}
}

func TestCommandsUtilLinuxWrappers(t *testing.T) {
	tests := map[string][]string{
		"taskset 03 make":             {"taskset", "make"},
		"taskset -c 0,1 make":         {"taskset", "make"},
		"taskset -ac 0 gzip f":        {"taskset", "gzip"},
		"chrt -o 0 gzip f":            {"chrt", "gzip"},
		"chrt -f 10 jq .":             {"chrt", "jq"},
		"chrt -d -T 5 -P 9 0 jq .":    {"chrt", "jq"},
		"chrt --sched-runtime 5 0 jq": {"chrt", "jq"},
		"unshare -n curl x":           {"unshare", "curl"},
		"unshare --mount=/f -r curl":  {"unshare", "curl"},
		"unshare -S 0 -G 0 curl":      {"unshare", "curl"},
		"unshare --wd /tmp curl":      {"unshare", "curl"},
		"unshare --map-user 0 curl":   {"unshare", "curl"},
		// -p acts on an existing process and runs no command.
		"taskset -p 700":       {"taskset"},
		"taskset -p 03 700":    {"taskset"},
		"taskset -pc 0,3 700":  {"taskset"},
		"taskset --pid 03 700": {"taskset"},
		"chrt -p 700":          {"chrt"},
		"chrt -f --pid 10 700": {"chrt"},
		"chrt -m":              {"chrt"},
		// For unshare, -p is the pid namespace.
		"unshare -p -f curl": {"unshare", "curl"},
		// setarch takes the architecture first, unless options come first.
		"setarch x86_64 curl x":           {"setarch", "curl"},
		"setarch x86_64 -R curl":          {"setarch", "curl"},
		"setarch \"$(uname -m)\" -R curl": {"setarch", "uname", "curl"},
		"setarch -R curl":                 {"setarch", "curl"},
		"setarch --list":                  {"setarch"},
		"setarch x86_64 --show":           {"setarch"},
		"setarch --show=linux32 curl":     {"setarch"},
		"linux32 curl":                    {"linux32", "curl"},
		"linux64 -R curl":                 {"linux64", "curl"},
		"i386 curl":                       {"i386", "curl"},
		"x86_64 -3 curl":                  {"x86_64", "curl"},
	}
	for script, want := range tests {
		if got := Commands(script); !slices.Equal(got, want) {
			t.Errorf("Commands(%q) = %q, want %q", script, got, want)
		}
	}
}

func TestCommandsChrootPrlimit(t *testing.T) {
	tests := map[string][]string{
		"chroot /srv jq .":                    {"chroot", "jq"},
		"chroot --userspec bob:bob /srv jq .": {"chroot", "jq"},
		"chroot --groups=wheel /srv jq .":     {"chroot", "jq"},
		"chroot --skip-chdir / jq .":          {"chroot", "jq"},
		// With no command, chroot runs the shell of the new root.
		"chroot /srv": {"chroot"},
		// Limits take their value only when attached.
		"prlimit --nofile=10 curl x":    {"prlimit", "curl"},
		"prlimit -n10 --nproc curl x":   {"prlimit", "curl"},
		"prlimit -o RESOURCE,SOFT curl": {"prlimit", "curl"},
		"prlimit --output SOFT curl":    {"prlimit", "curl"},
		// The p in an attached -o value is not the -p option.
		"prlimit -odescription curl": {"prlimit", "curl"},
		// -p changes the limits of an existing process.
		"prlimit -p 700 --nofile=10":         {"prlimit"},
		"prlimit --nofile=10 --pid 700":      {"prlimit"},
		"prlimit --pid=700 --nofile=10 curl": {"prlimit"},
	}
	for script, want := range tests {
		if got := Commands(script); !slices.Equal(got, want) {
			t.Errorf("Commands(%q) = %q, want %q", script, got, want)
		}
	}
}

func TestCommandsFakerootEatmydataPkexec(t *testing.T) {
	tests := map[string][]string{
		"fakeroot make install":                 {"fakeroot", "make"},
		"fakeroot -- dpkg-deb --build pkg":      {"fakeroot", "dpkg-deb"},
		"fakeroot -s state -i state tar cf a b": {"fakeroot", "tar"},
		"fakeroot -l /lib/libfakeroot.so make":  {"fakeroot", "make"},
		"fakeroot --faked faked-tcp -b 3 make":  {"fakeroot", "make"},
		"fakeroot -u --lib=x.so make":           {"fakeroot", "make"},
		"eatmydata apt-get install x":           {"eatmydata", "apt-get"},
		"pkexec gparted":                        {"pkexec", "gparted"},
		"pkexec --user bob --keep-cwd jq .":     {"pkexec", "jq"},
	}
	for script, want := range tests {
		if got := Commands(script); !slices.Equal(got, want) {
			t.Errorf("Commands(%q) = %q, want %q", script, got, want)
		}
	}
}

func TestCommandsSg(t *testing.T) {
	tests := map[string][]string{
		"sg docker -c 'docker ps'":        {"sg", "docker"},
		"sg docker -c \"jq . f; curl x\"": {"sg", "jq", "curl"},
		"sg docker jq . f":                {"sg", "jq"},
		"sg - docker -c 'curl x'":         {"sg", "curl"},
		"sg -l docker -c 'jq . f'":        {"sg", "jq"},
		"sg -l docker 'jq . f'":           {"sg", "jq"},
		"sg docker":                       {"sg"},
		"sg docker -c \"$cmd\"; tar xf a": {"sg", "tar"},
		// Only the word after the group is the command; sg ignores the
		// others.
		"sg wheel make install curl": {"sg", "make"},
		// The sg of util-linux reads its options in any position.
		"sg docker --command 'jq . f'":    {"sg", "jq"},
		"sg docker --command='jq . f'":    {"sg", "jq"},
		"sg docker '-cjq . f'":            {"sg", "jq"},
		"sg '-cjq . f' docker":            {"sg", "jq"},
		"sg -c 'jq . f' docker curl":      {"sg", "jq"},
		"sg --command 'jq . f' docker":    {"sg", "jq"},
		"sg -c \"$cmd\" docker; tar xf a": {"sg", "tar"},
		"sg docker -- 'jq . f'":           {"sg", "jq"},
		"sg docker --version curl":        {"sg"},
	}
	for script, want := range tests {
		if got := Commands(script); !slices.Equal(got, want) {
			t.Errorf("Commands(%q) = %q, want %q", script, got, want)
		}
	}
}

func TestCommandsStraceNsenter(t *testing.T) {
	tests := map[string][]string{
		"strace jq .":                             {"strace", "jq"},
		"strace -f -o trace.log jq .":             {"strace", "jq"},
		"strace -fo trace.log jq .":               {"strace", "jq"},
		"strace -e trace=open -s 80 jq .":         {"strace", "jq"},
		"strace --output trace.log jq .":          {"strace", "jq"},
		"strace --trace=open -u nobody jq":        {"strace", "jq"},
		"strace -E LANG=C --argv0 x jq .":         {"strace", "jq"},
		"strace --signals none jq .":              {"strace", "jq"},
		"strace --color always jq .":              {"strace", "jq"},
		"strace -p 700":                           {"strace"},
		"nsenter -t 1 -m jq .":                    {"nsenter", "jq"},
		"nsenter --target=1 --mount jq .":         {"nsenter", "jq"},
		"nsenter --target 1 -W/srv jq .":          {"nsenter", "jq"},
		"nsenter -t 1 -m -W jq .":                 {"nsenter", "jq"},
		"nsenter -t 1 -S 1000 -G 1000 jq .":       {"nsenter", "jq"},
		"nsenter -t 1 --setuid 0 --setgid 0 jq .": {"nsenter", "jq"},
		"nsenter -t 1 -N 3 jq .":                  {"nsenter", "jq"},
		"nsenter -t 1 --net-socket 3 jq .":        {"nsenter", "jq"},
		"nsenter -n/proc/1/ns/net jq .":           {"nsenter", "jq"},
		"nsenter -m/proc/1/ns/mnt -r jq .":        {"nsenter", "jq"},
		// Without a command nsenter runs the shell.
		"nsenter -t 1 -m": {"nsenter"},
	}
	for script, want := range tests {
		if got := Commands(script); !slices.Equal(got, want) {
			t.Errorf("Commands(%q) = %q, want %q", script, got, want)
		}
	}
}

func TestCommandsUnbufferChronicTorsocksProxychains(t *testing.T) {
	tests := map[string][]string{
		"unbuffer jq .":                                {"unbuffer", "jq"},
		"unbuffer -p jq . | less":                      {"unbuffer", "jq", "less"},
		"chronic jq .":                                 {"chronic", "jq"},
		"chronic -ve jq .":                             {"chronic", "jq"},
		"torsocks curl example.org":                    {"torsocks", "curl"},
		"torsocks -i -P 9050 curl example.org":         {"torsocks", "curl"},
		"torsocks -u me -p secret -a 127.0.0.1 curl x": {"torsocks", "curl"},
		"torsocks --port 9050 --user=me curl x":        {"torsocks", "curl"},
		"proxychains curl x":                           {"proxychains", "curl"},
		"proxychains -f p.conf curl x":                 {"proxychains", "curl"},
		"proxychains4 curl x":                          {"proxychains4", "curl"},
		"proxychains4 -q -f p.conf curl x":             {"proxychains4", "curl"},
	}
	for script, want := range tests {
		if got := Commands(script); !slices.Equal(got, want) {
			t.Errorf("Commands(%q) = %q, want %q", script, got, want)
		}
	}
}

func TestCommandsSshpassLtrace(t *testing.T) {
	tests := map[string][]string{
		"sshpass -p secret rsync a b":         {"sshpass", "rsync"},
		"sshpass -psecret ssh host":           {"sshpass", "ssh"},
		"sshpass -e scp a b":                  {"sshpass", "scp"},
		"sshpass -eSFTP rsync a b":            {"sshpass", "rsync"},
		"sshpass -f pw.txt -P pass: ssh h":    {"sshpass", "ssh"},
		"sshpass -d 3 ssh h":                  {"sshpass", "ssh"},
		"ltrace curl x":                       {"ltrace", "curl"},
		"ltrace -o log -e malloc curl x":      {"ltrace", "curl"},
		"ltrace -fS -s 64 curl x":             {"ltrace", "curl"},
		"ltrace --output log --align=40 jq .": {"ltrace", "jq"},
		"ltrace --library libc.so.6 jq .":     {"ltrace", "jq"},
		"ltrace -fd 3 curl x":                 {"ltrace", "curl"},
		"ltrace --max-depth 3 curl x":         {"ltrace", "curl"},
		"ltrace -p 123":                       {"ltrace"},
	}
	for script, want := range tests {
		if got := Commands(script); !slices.Equal(got, want) {
			t.Errorf("Commands(%q) = %q, want %q", script, got, want)
		}
	}
}

func TestCommandsSSHAgent(t *testing.T) {
	tests := map[string][]string{
		"ssh-agent bash -c 'ssh-add k; git pull'": {"ssh-agent", "bash", "ssh-add", "git"},
		"ssh-agent -t 60 make deploy":             {"ssh-agent", "make"},
		"ssh-agent -a /tmp/s -E md5 rsync a b":    {"ssh-agent", "rsync"},
		"ssh-agent -t60 -P '/usr/lib/*' jq .":     {"ssh-agent", "jq"},
		"ssh-agent -k":                            {"ssh-agent"},
		"ssh-agent -s -k foo":                     {"ssh-agent"},
		"eval \"$(ssh-agent -s)\"; ssh-add k":     {"ssh-agent", "ssh-add"},
	}
	for script, want := range tests {
		if got := Commands(script); !slices.Equal(got, want) {
			t.Errorf("Commands(%q) = %q, want %q", script, got, want)
		}
	}
}

func TestCommandsScriptCommand(t *testing.T) {
	tests := map[string][]string{
		"script -c curl /dev/null":            {"script", "curl"},
		"script -qec 'jq . f' /dev/null":      {"script", "jq"},
		"script -qeccurl /dev/null":           {"script", "curl"},
		"script --command='curl x' log":       {"script", "curl"},
		"script --command 'gzip f; curl x' l": {"script", "gzip", "curl"},
		"script -c \"$cmd\" log; tar xf a":    {"script", "tar"},
		// A value only known at run time is not the next word.
		"script -c\"$cmd\" jq":         {"script"},
		"script --command=\"$cmd\" jq": {"script"},
		// Neither is an empty value.
		"script --command= jq": {"script"},
		// The operand is the log file.
		"script out.log": {"script"},
		// After -- comes the command, run with the shell.
		"script log -- jq .; tar xf a": {"script", "jq", "tar"},
		"script -q -- 'jq . | xz'":     {"script", "jq", "xz"},
		"script -- jq \"$f\" xz":       {"script", "jq"},
		"script -- \"$cmd\" jq":        {"script"},
		// Here c is the value of -O, and after -- it is the command.
		"script -Oc log":        {"script"},
		"script -- -c 'jq .'":   {"script"},
		"script -T t -c jq log": {"script", "jq"},
	}
	for script, want := range tests {
		if got := Commands(script); !slices.Equal(got, want) {
			t.Errorf("Commands(%q) = %q, want %q", script, got, want)
		}
	}
}

func TestCommandsBusybox(t *testing.T) {
	tests := map[string][]string{
		// The applet is part of busybox; what it runs is parsed as if
		// the applet were run directly.
		"busybox sh -c 'jq . f'":         {"busybox", "jq"},
		"busybox timeout 5 curl x":       {"busybox", "curl"},
		"busybox xargs -n1 gzip":         {"busybox", "gzip"},
		"busybox env -i A=1 jq .":        {"busybox", "jq"},
		"busybox find . -exec xz {} \\;": {"busybox", "xz"},
		"/bin/busybox nice -n 5 jq .":    {"jq"},
		"busybox ls -l; jq .":            {"busybox", "jq"},
		// Options and an applet only known at run time run nothing known.
		"busybox --list":         {"busybox"},
		"busybox --install -s":   {"busybox"},
		"busybox \"$applet\" jq": {"busybox"},
	}
	for script, want := range tests {
		if got := Commands(script); !slices.Equal(got, want) {
			t.Errorf("Commands(%q) = %q, want %q", script, got, want)
		}
	}
}

func TestScanScriptGivenToBusyboxShell(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "run.sh", "jq . f\n", 0o644)
	if got, want := Scan("busybox sh ./run.sh", dir), []string{"busybox", "jq"}; !slices.Equal(got, want) {
		t.Errorf("Scan = %q, want %q", got, want)
	}
}

func TestCommandsSuCommand(t *testing.T) {
	tests := map[string][]string{
		"su -c 'jq .' bob":                {"su", "jq"},
		"su - bob -c 'gzip f; curl x'":    {"su", "gzip", "curl"},
		"su --command 'jq .' bob":         {"su", "jq"},
		"su bob --session-command 'jq .'": {"su", "jq"},
		"su -c \"$cmd\" bob; tar xf a":    {"su", "tar"},
		"su bob":                          {"su"},
		"su -lc 'jq .' bob":               {"su", "jq"},
		"su -c'jq .' bob":                 {"su", "jq"},
		"su --command='jq .' bob":         {"su", "jq"},
		"su --command= jq":                {"su"},
		"su -s /bin/sh bob x -c 'jq .'":   {"su", "jq"},
		// After --, -c is a user name.
		"su -- -c 'jq .'": {"su"},
		// After -- and the user, -c is an option of the shell.
		"su - bob -- -c 'jq .'": {"su", "jq"},
		"su -- bob -c 'jq .'":   {"su", "jq"},
	}
	for script, want := range tests {
		if got := Commands(script); !slices.Equal(got, want) {
			t.Errorf("Commands(%q) = %q, want %q", script, got, want)
		}
	}
}

func TestCommandsRunuserUser(t *testing.T) {
	// Without -u, runuser works as su: the first operand is the user.
	tests := map[string][]string{
		"runuser -l bob -c 'jq .'":             {"runuser", "jq"},
		"runuser bob -c 'gzip f; curl x'":      {"runuser", "gzip", "curl"},
		"runuser - bob -c 'jq .'":              {"runuser", "jq"},
		"runuser --session-command 'jq .' bob": {"runuser", "jq"},
		"runuser -c \"$cmd\" bob; tar xf a":    {"runuser", "tar"},
		"runuser -l bob":                       {"runuser"},
		"runuser -s /bin/sh bob -c 'jq .'":     {"runuser", "jq"},
		"runuser -u bob jq .":                  {"runuser", "jq"},
		"runuser -u bob -- jq .":               {"runuser", "jq"},
		"runuser --user=bob jq .":              {"runuser", "jq"},
		"runuser --user bob jq .":              {"runuser", "jq"},
		"runuser -pu bob jq .":                 {"runuser", "jq"},
		"runuser -ubob jq .":                   {"runuser", "jq"},
		"runuser --supp-group=x bob -c 'jq .'": {"runuser", "jq"},
		"runuser -g staff -u bob -- jq .":      {"runuser", "jq"},
		// The command may be part of the option word.
		"runuser -lc 'jq .' bob":               {"runuser", "jq"},
		"runuser -fc 'jq .' bob":               {"runuser", "jq"},
		"runuser -c'jq .' bob":                 {"runuser", "jq"},
		"runuser --command='jq .' bob":         {"runuser", "jq"},
		"runuser --session-command='jq .' bob": {"runuser", "jq"},
		"runuser -c\"$cmd\" bob; tar xf a":     {"runuser", "tar"},
		"runuser --command=\"$cmd\" bob":       {"runuser"},
		// -w takes a value, which is not a group of options.
		"runuser -w PATH bob -c 'jq .'":                      {"runuser", "jq"},
		"runuser -wu,x bob -c 'jq .'":                        {"runuser", "jq"},
		"runuser --whitelist-environment PATH bob -c 'jq .'": {"runuser", "jq"},
		"runuser -u bob -w PATH jq .":                        {"runuser", "jq"},
		// The words after the user are arguments of the shell.
		"runuser bob x -c 'jq .'":    {"runuser", "jq"},
		"runuser - bob curl":         {"runuser"},
		"runuser bob -- curl; tar x": {"runuser", "tar"},
		// After --, they may be options of the shell.
		"runuser bob -- -c 'jq .'; tar x":           {"runuser", "jq", "tar"},
		"runuser bob -- -o pipefail -c 'jq .' curl": {"runuser", "jq"},
		"runuser bob -- -c \"$cmd\" curl; tar x":    {"runuser", "tar"},
		"runuser bob -- -c \"$(jq .)\"; tar x":      {"runuser", "jq", "tar"},
		"runuser bob -- x -c 'jq .'":                {"runuser"},
	}
	for script, want := range tests {
		if got := Commands(script); !slices.Equal(got, want) {
			t.Errorf("Commands(%q) = %q, want %q", script, got, want)
		}
	}
}

func TestCommandsFlockCommand(t *testing.T) {
	tests := map[string][]string{
		"flock /tmp/l make": {"flock", "make"},
		// -n (--nonblock) takes no value.
		"flock -n /tmp/l make":                     {"flock", "make"},
		"flock -xn /tmp/l make":                    {"flock", "make"},
		"flock -n /tmp/l -c 'rsync -a src/ dst/'":  {"flock", "rsync"},
		"flock -w 5 /tmp/l --command 'gzip f; jq'": {"flock", "gzip", "jq"},
		"flock /tmp/l -c \"$cmd\"; tar xf a":       {"flock", "tar"},
		// -c is only read right after the lock file.
		"flock /tmp/l make -c 'curl x'": {"flock", "make"},
		// A file descriptor alone runs no command.
		"flock -n 9 || exit 1": {"flock"},
	}
	for script, want := range tests {
		if got := Commands(script); !slices.Equal(got, want) {
			t.Errorf("Commands(%q) = %q, want %q", script, got, want)
		}
	}
}

func TestCommandsWatch(t *testing.T) {
	tests := map[string][]string{
		"watch date":                       {"watch", "date"},
		"watch -n 1 date":                  {"watch", "date"},
		"watch -n1 -d date":                {"watch", "date"},
		"watch --interval 1 -q 3 date":     {"watch", "date"},
		"watch --interval=1 date":          {"watch", "date"},
		"watch -n 1 'df -h | grep x'":      {"watch", "df", "grep"},
		"watch -- date":                    {"watch", "date"},
		"watch \"$cmd\"; tar xf a":         {"watch", "tar"},
		"watch -n 1 date; curl x":          {"watch", "date", "curl"},
		"watch -n 1 date | tee f":          {"watch", "date", "tee"},
		"watch -x jq .":                    {"watch", "jq"},
		"watch -q 3 --exec sh -c 'gzip f'": {"watch", "sh", "gzip"},
		// watch joins its operands and runs them with sh -c.
		"watch cat a '|' grep a": {"watch", "cat", "grep"},
		// With -x, they are the command and its arguments.
		"watch -x cat a '|' grep a":   {"watch", "cat"},
		"watch -s shots date":         {"watch", "date"},
		"watch --shotsdir shots date": {"watch", "date"},
		"watch -tx cat a '|' grep a":  {"watch", "cat"},
		// The x is part of the directory, not -x.
		"watch -s/tmp/xshots cat a '|' grep a": {"watch", "cat", "grep"},
		// The ; ends the command of -exec, not the one of watch.
		"find . -exec watch cat {} \\; -exec gzip {} \\;": {"find", "watch", "cat", "gzip"},
	}
	for script, want := range tests {
		if got := Commands(script); !slices.Equal(got, want) {
			t.Errorf("Commands(%q) = %q, want %q", script, got, want)
		}
	}
}

func TestCommandsIonice(t *testing.T) {
	tests := map[string][]string{
		"ionice -c3 make":          {"ionice", "make"},
		"ionice -c 2 -n 7 make":    {"ionice", "make"},
		"ionice --class idle make": {"ionice", "make"},
		"ionice -t -c3 make":       {"ionice", "make"},
		// -p, -P and -u act on running processes and take a list of IDs.
		"ionice -p 1 2 3":             {"ionice"},
		"ionice -c3 -P 7":             {"ionice"},
		"ionice -c2 -n0 -u 1000 1001": {"ionice"},
		"ionice --pid 1 2":            {"ionice"},
		"ionice --pgid 7":             {"ionice"},
		"ionice --uid 1000 1001":      {"ionice"},
		"ionice --pid=1 2":            {"ionice"},
		"ionice --uid=1000 1001":      {"ionice"},
	}
	for script, want := range tests {
		if got := Commands(script); !slices.Equal(got, want) {
			t.Errorf("Commands(%q) = %q, want %q", script, got, want)
		}
	}
}

func TestCommandsSudoEdit(t *testing.T) {
	tests := map[string][]string{
		"sudo -u bob make": {"sudo", "make"},
		// -e and --edit edit files, as sudoedit does.
		"sudo -e foo":        {"sudo"},
		"sudo --edit foo":    {"sudo"},
		"sudo -u bob -e foo": {"sudo"},
		"sudo -ne foo":       {"sudo"},
		// Here e is the value of -u.
		"sudo -ue foo": {"sudo", "foo"},
		// Here it is part of the value of -R.
		"sudo -R/newroot make":  {"sudo", "make"},
		"sudo -R /newroot make": {"sudo", "make"},
	}
	for script, want := range tests {
		if got := Commands(script); !slices.Equal(got, want) {
			t.Errorf("Commands(%q) = %q, want %q", script, got, want)
		}
	}
}

func TestCommandsSudoAssignments(t *testing.T) {
	// sudo keeps reading options after VAR=value.
	tests := map[string][]string{
		"sudo FOO=1 -u bob make": {"sudo", "make"},
		"sudo FOO=1 make":        {"sudo", "make"},
		"sudo FOO=1 BAR=2 make":  {"sudo", "make"},
		"sudo -u bob FOO=1 make": {"sudo", "make"},
		"sudo FOO=1 -e foo":      {"sudo"},
	}
	for script, want := range tests {
		if got := Commands(script); !slices.Equal(got, want) {
			t.Errorf("Commands(%q) = %q, want %q", script, got, want)
		}
	}
}

func TestScanDoesNotFollowFileEditedBySudo(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "notes"), []byte("jq .\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := Scan("sudo -e ./notes", dir), []string{"sudo"}; !slices.Equal(got, want) {
		t.Errorf("Scan = %q, want %q", got, want)
	}
}

func TestCommandsCoproc(t *testing.T) {
	tests := map[string][]string{
		`coproc cat`:                            {"cat"},
		`coproc { head; }`:                      {"head"},
		`coproc WORKER { jq .; }`:               {"jq"},
		`coproc ( date )`:                       {"date"},
		`coproc NAME ( uname )`:                 {"uname"},
		`coproc while false; do sleep 1; done`:  {"sleep"},
		`coproc W while false; do gzip f; done`: {"gzip"},
		`coproc N (( i++ )); jq .`:              {"jq"},
		`coproc (( i++ )); jq .`:                {"jq"},
		// NAME is not a command; only the body is.
		`coproc curl { tar xf a; }`: {"tar"},
	}
	for script, want := range tests {
		if got := Commands(script); !slices.Equal(got, want) {
			t.Errorf("Commands(%q) = %q, want %q", script, got, want)
		}
	}
}

func TestCommandsWrappingFunctions(t *testing.T) {
	tests := map[string][]string{
		// A function that wraps a command of the same name still runs it.
		`curl() { command curl -fsSL "$@"; }; curl x`:  {"curl"},
		`jq() { env LC_ALL=C jq "$@"; }; jq .`:         {"env", "jq"},
		`tar() { sudo -u bob tar "$@"; }; tar xf a`:    {"sudo", "tar"},
		`alias curl='curl -s'; command curl x`:         {"curl"},
		`gzip() { time command gzip "$@"; }; gzip f`:   {"gzip"},
		`sed() { command "$prog" "$@"; }; sed -n 1p f`: nil,
		// The shell runs the function itself here.
		`curl() { echo fake; }; curl x`:         nil,
		`curl() { echo fake; }; time curl x`:    nil,
		`f() { command ls; }; command ls; f; f`: {"ls"},
	}
	for script, want := range tests {
		if got := Commands(script); !slices.Equal(got, want) {
			t.Errorf("Commands(%q) = %q, want %q", script, got, want)
		}
	}
}
