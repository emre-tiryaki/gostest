package backend

import (
	"context"
	_ "embed"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/emre-tiryaki/gostest/internal/distro"
)

var wsl = distro.Distro{Name: "wsl", Image: "ubuntu:latest", PackageManager: distro.APT, WSL: true}

//go:embed testdata/wsl_check.sh
var wslCheck string

func TestPrepareAddsTheWSLLayer(t *testing.T) {
	f := newFakeEngine()
	f.images["ubuntu:latest"] = "sha256:uuu"
	d := newTestDocker(f)
	env, err := d.Prepare(context.Background(), wsl, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(env.Image, "gostest/wsl:") {
		t.Errorf("image = %q, want gostest/wsl:<hash>", env.Image)
	}
	// The result cache is keyed by the image ID.
	if env.ImageID == "sha256:uuu" || env.ImageID != f.images[env.Image] {
		t.Errorf("image ID = %q, want the one of the layer, not of ubuntu", env.ImageID)
	}
	df := f.stdinOf("build")
	for _, want := range []string{"FROM ubuntu:latest\n", "COPY uname /usr/local/bin/uname\n", "WSL_DISTRO_NAME=Ubuntu", "/mnt/c/Windows/System32"} {
		if !strings.Contains(df, want) {
			t.Errorf("Dockerfile should contain %q:\n%s", want, df)
		}
	}

	if _, err := d.Prepare(context.Background(), wsl, nil, false); err != nil {
		t.Fatal(err)
	}
	if n := len(f.callsTo("build")); n != 1 {
		t.Errorf("%d builds, want the layer to be reused", n)
	}
}

// The version is part of the tag: one that misses a change would keep users on
// the layer of an older gostest.
func TestLayerVersionCoversTheWholeLayer(t *testing.T) {
	version := func(steps, name, content string) string {
		t.Helper()
		v, err := layerVersion(steps, fstest.MapFS{name: {Data: []byte(content)}})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	base := version("COPY a /a", "a", "1")
	if version("COPY a /a", "a", "1") != base {
		t.Error("the same layer should keep its version")
	}
	for change, v := range map[string]string{
		"steps":        version("COPY a /b", "a", "1"),
		"file name":    version("COPY a /a", "b", "1"),
		"file content": version("COPY a /a", "a", "2"),
	} {
		if v == base {
			t.Errorf("a change of the %s should change the version", change)
		}
	}
}

func TestPrepareInstallsPackagesOnTheWSLLayer(t *testing.T) {
	f := newFakeEngine()
	f.images["ubuntu:latest"] = "sha256:uuu"
	env, err := newTestDocker(f).Prepare(context.Background(), wsl, []string{"curl"}, false)
	if err != nil {
		t.Fatal(err)
	}
	builds, dfs := f.callsTo("build"), f.dockerfiles()
	if len(builds) != 2 {
		t.Fatalf("builds = %v, want the layer, then the packages", builds)
	}
	layer := argAfter(builds[0], "-t")
	if !strings.Contains(dfs[1], "FROM "+layer+"\n") || !strings.Contains(dfs[1], "'curl'") {
		t.Errorf("second Dockerfile = %q, want curl installed on %s", dfs[1], layer)
	}
	if env.Image != argAfter(builds[1], "-t") || env.Image == layer {
		t.Errorf("image = %q, want the one with the packages", env.Image)
	}
}

// The tag of the package image depends on the ID of the layer: rebuilding the
// layer would leave another package image behind on every run.
func TestPrepareRebuildKeepsTheWSLLayer(t *testing.T) {
	f := newFakeEngine()
	f.images["ubuntu:latest"] = "sha256:uuu"
	d := newTestDocker(f)
	var images []string
	for _, rebuild := range []bool{false, true, true} {
		env, err := d.Prepare(context.Background(), wsl, []string{"curl"}, rebuild)
		if err != nil {
			t.Fatal(err)
		}
		images = append(images, env.Image)
	}
	if images[1] != images[0] || images[2] != images[0] {
		t.Errorf("images = %v, want rebuilds to replace the same one", images)
	}
	builds := f.callsTo("build")
	if len(builds) != 4 {
		t.Fatalf("builds = %v, want the layer once and the packages three times", builds)
	}
	for _, b := range builds[2:] {
		if argAfter(b, "-t") != images[0] || !slices.Contains(b, "--no-cache") {
			t.Errorf("build = %v, want the packages rebuilt with --no-cache", b)
		}
	}
}

func TestPrepareWSLBuildFailure(t *testing.T) {
	f := newFakeEngine()
	f.images["ubuntu:latest"] = "sha256:uuu"
	f.buildErr = "no space left on device"
	_, err := newTestDocker(f).Prepare(context.Background(), wsl, nil, false)
	if err == nil || !strings.Contains(err.Error(), "the WSL simulation") || !strings.Contains(err.Error(), "no space left") {
		t.Fatalf("err = %v, want it to name the WSL simulation and the cause", err)
	}
}

func TestCleanupRemovesTheWSLLayer(t *testing.T) {
	f := newFakeEngine()
	f.images["ubuntu:latest"] = "sha256:uuu"
	d := newTestDocker(f)
	env, err := d.Prepare(context.Background(), wsl, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Cleanup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.images[env.Image]; ok {
		t.Errorf("%s was not removed", env.Image)
	}
	if _, ok := f.images["ubuntu:latest"]; !ok {
		t.Error("ubuntu:latest existed before the run and must be kept")
	}
}

// The same script passes in a real WSL2 distribution.
func TestIntegrationWSLLooksLikeWSL(t *testing.T) {
	d := realDocker(t)
	for _, tag := range []string{"latest", "22.04"} {
		t.Run(tag, func(t *testing.T) {
			t.Parallel()
			dist := wsl
			dist.Name, dist.Image = "wsl:"+tag, "ubuntu:"+tag
			env := prepare(t, d, dist, nil)
			res, err := d.Run(context.Background(), Spec{Image: env.Image, Command: wslCheck, Timeout: time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			if res.ExitCode != 0 || !strings.Contains(res.Stdout, "ok   uname -r\n") {
				t.Errorf("exit %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
			}
		})
	}
}

func TestIntegrationWSLWindowsPrograms(t *testing.T) {
	d := realDocker(t)
	env := prepare(t, d, wsl, nil)
	res, err := d.Run(context.Background(), Spec{Image: env.Image, Command: "cmd.exe /c ver"})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 1 || res.Stdout != "" || !strings.HasPrefix(res.Stderr, "gostest: cmd.exe: Windows interop is simulated") {
		t.Errorf("unexpected result %+v", res)
	}
}

// On a host that is WSL itself, the real release is kept.
func TestIntegrationWSLKeepsARealWSLRelease(t *testing.T) {
	d := realDocker(t)
	env := prepare(t, d, wsl, nil)
	res, err := d.Run(context.Background(), Spec{Image: env.Image, Command: `printf '#!/bin/sh\necho 5.15.1-microsoft-standard-WSL2\n' >/usr/bin/uname; uname -r`})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || res.Stdout != "5.15.1-microsoft-standard-WSL2\n" {
		t.Errorf("unexpected result %+v", res)
	}
}

func TestIntegrationWSLPathIgnoresPATH(t *testing.T) {
	d := realDocker(t)
	env := prepare(t, d, wsl, nil)
	res, err := d.Run(context.Background(), Spec{Image: env.Image, Command: `PATH=/nonexistent; /usr/bin/wslpath -u 'C:\x'; /usr/bin/wslpath -m /etc/passwd`})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || res.Stdout != "/mnt/c/x\n//wsl.localhost/Ubuntu/etc/passwd\n" {
		t.Errorf("unexpected result %+v", res)
	}
}

func TestIntegrationWSLPathErrorKeepsBackslashes(t *testing.T) {
	d := realDocker(t)
	env := prepare(t, d, wsl, nil)
	res, err := d.Run(context.Background(), Spec{Image: env.Image, Command: `wslpath -u '\\srv\new\table'`})
	if err != nil {
		t.Fatal(err)
	}
	if want := `wslpath: \\srv\new\table` + "\n"; res.ExitCode != 1 || res.Stderr != want {
		t.Errorf("exit %d, stderr %q, want exit 1, %q", res.ExitCode, res.Stderr, want)
	}
}

func TestIntegrationWSLSurvivesProvide(t *testing.T) {
	d := realDocker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	env, err := d.Provide(ctx, prepare(t, d, wsl, nil), []string{"jq"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(env.Provided, "jq") {
		t.Fatalf("provided = %v, want jq", env.Provided)
	}
	res, err := d.Run(ctx, Spec{Image: env.Image, Command: `jq -n 1; uname -r; echo "$WSL_DISTRO_NAME"`})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stdout != "1\n6.6.87.2-microsoft-standard-WSL2\nUbuntu\n" {
		t.Errorf("unexpected result %+v", res)
	}
}
