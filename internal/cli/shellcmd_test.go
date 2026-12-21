package cli

import "testing"

func TestShellCommand(t *testing.T) {
	tests := []struct {
		name string
		rest []string
		want string
	}{
		{"one word is a command line", []string{"curl --version | head -1"}, "curl --version | head -1"},
		{"safe words stay bare", []string{"echo", "-n", "hi"}, "echo -n hi"},
		{"percent and newline are quoted", []string{"printf", `%s\n`, "a b"}, `printf '%s\n' 'a b'`},
		{"pipe is quoted", []string{"grep", "-E", "a|b", "f"}, "grep -E 'a|b' f"},
		{"dollar is quoted", []string{"echo", "$HOME"}, "echo '$HOME'"},
		{"single quote is escaped", []string{"echo", "it's"}, `echo 'it'\''s'`},
		{"empty word is quoted", []string{"echo", ""}, "echo ''"},
		{"space is quoted", []string{"./install.sh", "My Dir"}, "./install.sh 'My Dir'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shellCommand(tt.rest); got != tt.want {
				t.Fatalf("shellCommand(%q) = %q, want %q", tt.rest, got, tt.want)
			}
		})
	}
}

func TestCommandFromSeveralArgsQuotesEach(t *testing.T) {
	h := newHarness(t)
	expectExit(t, h, h.run("-d", "alpine", "--", "printf", `%s\n`, "a b"), ExitOK)
	want := `printf '%s\n' 'a b'`
	if got := h.containers.runs[0].Command; got != want {
		t.Fatalf("command = %q, want %q", got, want)
	}
	if got := h.host.specs[0].Command; got != want {
		t.Fatalf("reference command = %q, want %q", got, want)
	}
}
