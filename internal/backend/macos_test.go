package backend

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/emre-tiryaki/gostest/internal/distro"
)

var macos = distro.Distro{Name: "macos", Image: "ubuntu:26.04", MacOS: true}

//go:embed testdata/macos_check.sh
var macosCheck string

func TestPrepareAddsTheMacOSLayer(t *testing.T) {
	f := newFakeEngine()
	f.images["ubuntu:26.04"] = "sha256:uuu"
	d := newTestDocker(f)
	for _, rebuild := range []bool{false, true} {
		env, err := d.Prepare(context.Background(), macos, nil, rebuild)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(env.Image, "gostest/macos:") || env.ImageID != f.images[env.Image] {
			t.Errorf("environment = %+v, want the image of the layer", env)
		}
		if env.Shell != "bash 3.2" {
			t.Errorf("shell = %q, want bash 3.2", env.Shell)
		}
	}
	if n := len(f.callsTo("build")); n != 1 {
		t.Errorf("%d builds, want the layer to be reused", n)
	}
	if df := f.stdinOf("build"); !strings.Contains(df, "FROM ubuntu:26.04\n") || !strings.Contains(df, "USER gostest\n") {
		t.Errorf("unexpected Dockerfile:\n%s", df)
	}
}

// Darling is downloaded by the layer: without this, nothing would update it.
func TestPullRefreshesTheMacOSLayer(t *testing.T) {
	f := newFakeEngine()
	f.images["ubuntu:26.04"] = "sha256:uuu"
	if _, err := newTestDocker(f).Prepare(context.Background(), macos, nil, false); err != nil {
		t.Fatal(err)
	}
	f.remote["ubuntu:26.04"] = "sha256:uuu"
	d := newTestDocker(f)
	d.Pull = true
	if _, err := d.Prepare(context.Background(), macos, nil, false); err != nil {
		t.Fatal(err)
	}
	builds := f.callsTo("build")
	if len(builds) != 2 || !slices.Contains(builds[1], "--no-cache") {
		t.Errorf("builds = %v, want a second one with --no-cache", builds)
	}
	if got := f.removed(); !slices.Equal(got, []string{"sha256:built1"}) {
		t.Errorf("removed %v, want the 4.7 GB of the old layer", got)
	}
}

func TestPrepareMacOSRefusesPackages(t *testing.T) {
	f := newFakeEngine()
	_, err := newTestDocker(f).Prepare(context.Background(), macos, []string{"jq"}, false)
	if err == nil || !strings.Contains(err.Error(), "macos: packages cannot be installed") {
		t.Fatalf("err = %v", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("calls = %v, want none", f.calls)
	}
}

func TestMacOSStepsUser(t *testing.T) {
	for uid, want := range map[int]string{1234: "install 1234 ", 0: "install 1000 ", -1: "install 1000 "} {
		if steps := macosSteps(uid); !strings.Contains(steps, want) {
			t.Errorf("macosSteps(%d) should contain %q:\n%s", uid, want, steps)
		}
	}
}

// prepareMacOS builds the layer if needed: a download of 300 MB that is
// unpacked to 3.5 GB. Opt-in, so that a broken nightly build of Darling does
// not fail the other tests.
func prepareMacOS(t *testing.T) (*Docker, Environment) {
	t.Helper()
	if os.Getenv("GOSTEST_TEST_MACOS") == "" {
		t.Skip("set GOSTEST_TEST_MACOS=1 to test the simulated macOS")
	}
	d := realDocker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Minute)
	defer cancel()
	env, err := d.Prepare(ctx, macos, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	return d, env
}

// The same script passes on a real Mac.
func TestIntegrationMacOSLooksLikeMacOS(t *testing.T) {
	d, env := prepareMacOS(t)
	res, err := d.Run(context.Background(), Spec{Image: env.Image, Command: macosCheck, Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "ok   uname\n") || res.Stderr != "" {
		t.Errorf("exit %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
}

func TestIntegrationMacOSRunsInTheWorkingDirectory(t *testing.T) {
	d, env := prepareMacOS(t)
	// Below /tmp, which Darling replaces by its own, and readable only by
	// its owner.
	dir := filepath.Join(t.TempDir(), "my dir")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "s.sh"), []byte("#!/usr/bin/env bash\npwd\necho \"$1 $BASH_VERSION\"\nexit 7\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	res, err := d.Run(context.Background(), Spec{Image: env.Image, Dir: dir, Command: `touch x; ./s.sh "it's \"q\""`, Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 7 || res.Stdout != dir+"\nit's \"q\" 3.2.57(1)-release\n" || res.Stderr != "touch: x: Read-only file system\n" {
		t.Errorf("unexpected result %+v", res)
	}
}

// explain recognizes this line; without it, the run looks like a difference.
func TestIntegrationMacOSReportsAnUnreadableWorkingDirectory(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("the container does not run as the owner of the directory")
	}
	d, env := prepareMacOS(t)
	dir := filepath.Join(t.TempDir(), "my dir")
	if err := os.Mkdir(dir, 0); err != nil {
		t.Fatal(err)
	}
	res, err := d.Run(context.Background(), Spec{Image: env.Image, Dir: dir, Command: "echo ran", Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("gostest: cannot open %s as user %d; the command did not run\n", dir, os.Getuid())
	if res.ExitCode != 1 || res.Stdout != "" || res.Stderr != want {
		t.Errorf("result = %+v, want exit 1 and %q", res, want)
	}
}

func TestIntegrationMacOSGrep(t *testing.T) {
	d, env := prepareMacOS(t)
	for command, want := range map[string]int{
		"echo aP | grep -P a":            2,
		"echo aP | grep -oiP a":          2,
		"echo aP | grep --perl-regexp a": 2,
		"echo aP | egrep -P a":           2,
		"echo a-P | grep -e -P":          0,
		"echo aP | grep -eP":             0,
		"echo a-P | grep -- -P":          0,
		"echo aP | grep -A 1 P":          0,
		"echo aP | grep x":               1,
		"export bad=1; echo a | grep a":  0,
	} {
		res, err := d.Run(context.Background(), Spec{Image: env.Image, Command: command, Timeout: time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		if res.ExitCode != want {
			t.Errorf("%s: exit %d, want %d: %s", command, res.ExitCode, want, res.Stderr)
		}
	}
}
