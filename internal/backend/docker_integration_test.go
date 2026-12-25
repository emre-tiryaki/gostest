package backend

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/emre-tiryaki/gostest/internal/distro"
)

// realDocker returns a Docker backend talking to the local engine, or skips
// the test when running with -short or when no engine is reachable.
func realDocker(t *testing.T) *Docker {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test skipped in -short mode")
	}
	d := NewDocker("docker")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := d.Available(ctx); err != nil {
		t.Skipf("docker not available: %v", err)
	}
	return d
}

func prepare(t *testing.T, d *Docker, dist distro.Distro, pkgs []string) Environment {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	env, err := d.Prepare(ctx, dist, pkgs, false)
	if err != nil {
		t.Fatalf("Prepare(%s): %v", dist.Name, err)
	}
	return env
}

func TestIntegrationAlpine(t *testing.T) {
	d := realDocker(t)
	env := prepare(t, d, alpine, nil)
	if env.Shell != "busybox ash" {
		t.Errorf("alpine shell = %q, want busybox ash", env.Shell)
	}
	if !strings.HasPrefix(env.ImageID, "sha256:") {
		t.Errorf("ImageID = %q", env.ImageID)
	}

	res, err := d.Run(context.Background(), Spec{Image: env.Image, Command: "echo out; echo err >&2; exit 3"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stdout != "out\n" || res.Stderr != "err\n" || res.ExitCode != 3 {
		t.Fatalf("unexpected result %+v", res)
	}
}

func TestIntegrationSignalsEndTheShell(t *testing.T) {
	d := realDocker(t)
	env := prepare(t, d, alpine, nil)
	res, err := d.Run(context.Background(), Spec{Image: env.Image, Command: "echo before; kill -TERM $$; echo after"})
	if err != nil {
		t.Fatal(err)
	}
	// As on the host: 128 + SIGTERM, and nothing runs afterwards.
	if res.Stdout != "before\n" || res.ExitCode != 143 {
		t.Fatalf("unexpected result %+v", res)
	}
}

func TestIntegrationTellsEngineErrorsFromResults(t *testing.T) {
	d := realDocker(t)
	env := prepare(t, d, alpine, nil)
	res, err := d.Run(context.Background(), Spec{Image: env.Image, Command: `echo "Error: boom" >&2; exit 125`})
	if err != nil {
		t.Fatalf("the command's own exit 125 is a result: %v", err)
	}
	if res.ExitCode != 125 || res.Stderr != "Error: boom\n" {
		t.Errorf("unexpected result %+v", res)
	}

	if _, err := d.Run(context.Background(), Spec{Image: "gostest-no-such-image", Command: "true"}); err == nil {
		t.Error("a missing image should be an error")
	}
	// A directory cannot be mounted below a file.
	mount := Mount{Source: t.TempDir(), Target: "/etc/passwd/x"}
	if res, err := d.Run(context.Background(), Spec{Image: env.Image, Command: "true", Mounts: []Mount{mount}}); err == nil {
		t.Errorf("a failing mount should be an error, got %+v", res)
	}
}

func TestIntegrationImageWithoutShell(t *testing.T) {
	d := realDocker(t)
	const image = "gostest-test-no-shell:latest"
	ctx := context.Background()
	_, stderr, code, err := OSExecutor{}.Exec(ctx, strings.NewReader("FROM scratch\nLABEL gostest.test=1\n"), "docker", "build", "-t", image, "-")
	if err != nil || code != 0 {
		t.Fatalf("building %s: %v %s", image, err, stderr)
	}
	t.Cleanup(func() { _, _, _, _ = OSExecutor{}.Exec(ctx, nil, "docker", "image", "rm", image) })
	_, err = d.Prepare(ctx, distro.Distro{Name: "empty", Image: image, PackageManager: distro.APK}, nil, false)
	if err == nil || !strings.Contains(err.Error(), "/bin/sh") {
		t.Fatalf("err = %v, want /bin/sh reported as not working", err)
	}
}

func TestIntegrationMountsDirReadOnly(t *testing.T) {
	d := realDocker(t)
	env := prepare(t, d, alpine, nil)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("hi from host\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := d.Run(context.Background(), Spec{Image: env.Image, Dir: dir, Command: "pwd; cat hello.txt; touch new.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stdout != dir+"\nhi from host\n" {
		t.Errorf("stdout = %q", res.Stdout)
	}
	if res.ExitCode == 0 || !strings.Contains(res.Stderr, "Read-only") {
		t.Errorf("writing into the mount should fail: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(dir, "new.txt")); err == nil {
		t.Error("container modified the host directory")
	}
}

func TestIntegrationTimeoutRemovesContainer(t *testing.T) {
	d := realDocker(t)
	env := prepare(t, d, alpine, nil)
	start := time.Now()
	res, err := d.Run(context.Background(), Spec{Image: env.Image, Command: "echo started; sleep 60", Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut || res.ExitCode != ExitTimeout {
		t.Fatalf("unexpected result %+v", res)
	}
	if time.Since(start) > 20*time.Second {
		t.Fatalf("timeout took %v", time.Since(start))
	}
	psOut, _, _, err := OSExecutor{}.Exec(context.Background(), nil, "docker", "ps", "-a", "--no-trunc", "--filter", "name=gostest-", "--format", "{{.Names}} {{.Command}}")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(psOut), "sleep 60") {
		t.Fatalf("timed out container still exists:\n%s", psOut)
	}
}

func TestIntegrationDashRejectsBashisms(t *testing.T) {
	d := realDocker(t)
	debian := distro.Distro{Name: "debian", Image: "debian:latest", PackageManager: distro.APT}
	env := prepare(t, d, debian, nil)
	if env.Shell != "dash" {
		t.Fatalf("debian shell = %q, want dash", env.Shell)
	}
	script := `name="ani-cli"; if [[ $name == ani* ]]; then echo "matched"; fi`
	res, err := d.Run(context.Background(), Spec{Image: env.Image, Command: script})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || res.Stdout != "" || !strings.Contains(res.Stderr, "[[: not found") {
		t.Fatalf("dash should print '[[: not found' and still exit 0, got %+v", res)
	}
}

func TestIntegrationInstallsPackages(t *testing.T) {
	d := realDocker(t)
	env := prepare(t, d, alpine, []string{"bash"})
	if !strings.HasPrefix(env.Image, "gostest/alpine:") {
		t.Fatalf("image = %q", env.Image)
	}
	res, err := d.Run(context.Background(), Spec{Image: env.Image, Command: `bash -c 'echo "${BASH_VERSION%%.*}"'`})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || strings.TrimSpace(res.Stdout) == "" {
		t.Fatalf("bash should be installed: %+v", res)
	}
}

// Every built-in distribution installs a missing command and skips one no
// package provides. The first run on Gentoo is slow: it syncs the repository
// and may compile jq.
func TestIntegrationProvideMissingCommands(t *testing.T) {
	reg, err := distro.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	for _, dist := range reg.All() {
		if dist.MacOS {
			continue // has no package manager
		}
		t.Run(dist.Name, func(t *testing.T) {
			t.Parallel()
			d := realDocker(t)
			env := prepare(t, d, dist, nil)
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
			defer cancel()
			got, err := d.Provide(ctx, env, []string{"jq", "gostest-no-such-command"}, false)
			if err != nil {
				t.Fatalf("Provide: %v", err)
			}
			if len(got.Provided) != 1 || got.Provided[0] != "jq" {
				t.Fatalf("Provided = %v, want [jq]", got.Provided)
			}
			res, err := d.Run(ctx, Spec{Image: got.Image, Command: "echo '{\"a\":1}' | jq -c .a"})
			if err != nil {
				t.Fatal(err)
			}
			if res.Stdout != "1\n" || res.ExitCode != 0 {
				t.Fatalf("jq did not run in the derived image: %+v", res)
			}
		})
	}
}

func TestIntegrationCleanupRemovesDerivedImages(t *testing.T) {
	d := realDocker(t)
	prepare(t, d, alpine, nil) // make sure the base image exists before
	fresh := NewDocker("docker")
	env := prepare(t, fresh, alpine, []string{"bash"})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := fresh.Cleanup(ctx); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, ok, err := d.imageID(ctx, env.Image); err != nil || ok {
		t.Fatalf("derived image %s still exists (err %v)", env.Image, err)
	}
	if _, ok, err := d.imageID(ctx, alpine.Image); err != nil || !ok {
		t.Fatalf("base image %s that existed before was removed (err %v)", alpine.Image, err)
	}
}

func TestIntegrationMountsHostTool(t *testing.T) {
	d := realDocker(t)
	script := writeFile(t, "gostest-probe", "#!/bin/sh\necho \"probe on $(uname -s)\"\n", 0o755)
	if kind, err := ClassifyHostTool(script); err != nil || kind != ToolScript {
		t.Fatalf("ClassifyHostTool = %v, %v; want a script", kind, err)
	}
	mount := Mount{Source: script, Target: HostToolTarget + "/gostest-probe"}
	debian := distro.Distro{Name: "debian", Image: "debian:latest", PackageManager: distro.APT}
	for _, dist := range []distro.Distro{alpine, debian} {
		t.Run(dist.Name, func(t *testing.T) {
			env := prepare(t, d, dist, nil)
			ctx := context.Background()

			res, err := d.Run(ctx, Spec{Image: env.Image, Command: "gostest-probe"})
			if err != nil {
				t.Fatal(err)
			}
			if res.ExitCode != 127 || !strings.Contains(res.Stderr, "not found") {
				t.Fatalf("without the mount the command should be missing: %+v", res)
			}

			res, err = d.Run(ctx, Spec{Image: env.Image, Command: "gostest-probe", Mounts: []Mount{mount}})
			if err != nil {
				t.Fatal(err)
			}
			if res.ExitCode != 0 || res.Stdout != "probe on Linux\n" {
				t.Fatalf("mounted script did not run: %+v", res)
			}

			res, err = d.Run(ctx, Spec{Image: env.Image, Command: "echo changed > /usr/local/bin/gostest-probe", Mounts: []Mount{mount}})
			if err != nil {
				t.Fatal(err)
			}
			if res.ExitCode == 0 {
				t.Errorf("the mount should be read-only: %+v", res)
			}
		})
	}
	if b, _ := os.ReadFile(script); !strings.Contains(string(b), "uname") {
		t.Errorf("container modified the host script: %q", b)
	}
}
