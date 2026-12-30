package backend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emre-tiryaki/gostest/internal/distro"
)

// fakeEngine simulates the docker CLI.
type fakeEngine struct {
	mu       sync.Mutex
	calls    [][]string
	stdins   []string
	binaries []string

	images   map[string]string            // local ref -> image ID
	labels   map[string]map[string]string // local ref -> labels set by builds
	remote   map[string]string            // pullable ref -> image ID
	probe    map[string]string            // image -> probe stdout
	buildErr string                       // non-empty: builds fail with this stderr
	rmErr    map[string]string            // ref -> stderr of a failing image rm
	inspErr  string                       // non-empty: image inspect fails with this stderr
	listErr  string                       // non-empty: image ls fails with this stderr
	onList   func()                       // non-nil: called by image ls before it answers
	listing  string                       // what image ls prints when it lists every image
	builds   int
	pullGate chan struct{} // non-nil: pulls wait for it to close

	// startedAt is what inspecting a container reports, "" when the
	// container does not exist.
	startedAt string

	// listPrefix is the registry "images" shows before local names.
	listPrefix string

	version func() ([]byte, []byte, int, error)
	run     func(ctx context.Context, image, command string) ([]byte, []byte, int, error)
}

func newFakeEngine() *fakeEngine {
	return &fakeEngine{
		images: map[string]string{},
		labels: map[string]map[string]string{},
		remote: map[string]string{},
		rmErr:  map[string]string{},
		probe:  map[string]string{},

		startedAt: "2026-12-25T10:50:48.627314157Z",
	}
}

func (f *fakeEngine) Exec(ctx context.Context, stdin io.Reader, name string, args ...string) ([]byte, []byte, int, error) {
	var in string
	if stdin != nil {
		b, _ := io.ReadAll(stdin)
		in = string(b)
	}
	f.mu.Lock()
	f.calls = append(f.calls, append([]string(nil), args...))
	f.stdins = append(f.stdins, in)
	f.binaries = append(f.binaries, name)
	f.mu.Unlock()

	switch args[0] {
	case "version":
		if f.version != nil {
			return f.version()
		}
		return []byte("29.0.0\n"), nil, 0, nil
	case "image":
		ref := args[len(args)-1]
		if args[1] == "rm" {
			f.mu.Lock()
			defer f.mu.Unlock()
			if msg := f.rmErr[ref]; msg != "" {
				return nil, []byte(msg), 1, nil
			}
			if _, ok := f.images[ref]; !ok {
				return nil, []byte("Error response from daemon: No such image: " + ref + "\n"), 1, nil
			}
			delete(f.images, ref)
			return []byte("Untagged: " + ref + "\n"), nil, 0, nil
		}
		f.mu.Lock()
		id, ok := f.images[ref]
		labels := f.labels[ref]
		f.mu.Unlock()
		if args[1] == "ls" {
			if f.onList != nil {
				f.onList()
			}
			if f.listErr != "" {
				return nil, []byte(f.listErr), 1, nil
			}
			if argAfter(args, "--format") != "" {
				return []byte(f.listing), nil, 0, nil
			}
			return []byte(id), nil, 0, nil
		}
		if f.inspErr != "" {
			return nil, []byte(f.inspErr), 1, nil
		}
		if !ok {
			return nil, []byte("Error: No such image: " + ref + "\n"), 1, nil
		}
		if argAfter(args, "--format") == "{{len .RepoTags}}" {
			f.mu.Lock()
			defer f.mu.Unlock()
			tags := 0
			for other, otherID := range f.images {
				if otherID == id && other != id {
					tags++
				}
			}
			return fmt.Appendln(nil, tags), nil, 0, nil
		}
		if format := argAfter(args, "--format"); strings.Contains(format, ".Config.Labels") {
			key := strings.Split(format, `"`)[1]
			return []byte(labels[key] + "\n"), nil, 0, nil
		}
		return []byte(id + "\n"), nil, 0, nil
	case "images":
		// images --filter label=<key>=<value> --format ...
		key, value, _ := strings.Cut(strings.TrimPrefix(argAfter(args, "--filter"), "label="), "=")
		f.mu.Lock()
		defer f.mu.Unlock()
		var out []string
		for ref, l := range f.labels {
			if _, ok := f.images[ref]; ok && l[key] == value {
				out = append(out, f.listPrefix+ref+"\n")
			}
		}
		slices.Sort(out)
		return []byte(strings.Join(out, "")), nil, 0, nil
	case "pull":
		ref := args[len(args)-1]
		if f.pullGate != nil {
			select {
			case <-f.pullGate:
			case <-ctx.Done():
				return nil, nil, -1, ctx.Err()
			}
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		id, ok := f.remote[ref]
		if !ok {
			return nil, []byte("Error response from daemon: pull access denied for " + ref + "\n"), 1, nil
		}
		f.images[ref] = id
		return []byte("Status: Downloaded newer image for " + ref + "\n"), nil, 0, nil
	case "build":
		f.mu.Lock()
		defer f.mu.Unlock()
		f.builds++
		if f.buildErr != "" {
			return []byte("step 1/2\n"), []byte(f.buildErr), 1, nil
		}
		tag := args[slices.Index(args, "-t")+1]
		if old, ok := f.images[tag]; ok {
			f.images[old] = old // still there, without the tag
		}
		f.images[tag] = fmt.Sprintf("sha256:built%d", f.builds)
		labels := map[string]string{}
		for l := range strings.SplitSeq(in, "\n") {
			if kv, ok := strings.CutPrefix(l, "LABEL "); ok {
				k, v, _ := strings.Cut(kv, "=")
				labels[k] = strings.Trim(v, `"`)
			}
		}
		f.labels[tag] = labels
		return nil, nil, 0, nil
	case "rm":
		return nil, nil, 0, nil
	case "container":
		if f.startedAt == "" {
			return []byte("\n"), []byte("Error response from daemon: No such container: " + args[len(args)-1] + "\n"), 1, nil
		}
		return []byte(f.startedAt + "\n"), nil, 0, nil
	case "run":
		image, command := args[len(args)-3], args[len(args)-1]
		if f.run != nil {
			return f.run(ctx, image, command)
		}
		if command == ProbeCommand {
			f.mu.Lock()
			out, ok := f.probe[image]
			f.mu.Unlock()
			if !ok {
				out = "/bin/busybox\n"
			}
			return []byte(out), nil, 0, nil
		}
		return nil, nil, 0, nil
	}
	return nil, []byte("unknown command " + args[0]), 1, nil
}

func (f *fakeEngine) callsTo(sub string) [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out [][]string
	for _, c := range f.calls {
		if c[0] == sub {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeEngine) stdinOf(sub string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, c := range f.calls {
		if c[0] == sub {
			return f.stdins[i]
		}
	}
	return ""
}

// dockerfiles returns the Dockerfile of every build, in order.
func (f *fakeEngine) dockerfiles() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for i, c := range f.calls {
		if c[0] == "build" {
			out = append(out, f.stdins[i])
		}
	}
	return out
}

func newTestDocker(f *fakeEngine) *Docker {
	d := NewDocker("docker")
	d.Exec = f
	return d
}

func argAfter(args []string, flag string) string {
	i := slices.Index(args, flag)
	if i < 0 || i+1 >= len(args) {
		return ""
	}
	return args[i+1]
}

func TestNewDockerDefaults(t *testing.T) {
	d := NewDocker("podman")
	if d.Binary != "podman" {
		t.Errorf("Binary = %q", d.Binary)
	}
	if _, ok := d.Exec.(OSExecutor); !ok {
		t.Errorf("Exec = %T, want OSExecutor", d.Exec)
	}
	if d.Name() != "podman" {
		t.Errorf("Name() = %q", d.Name())
	}
}

func TestDockerRunArguments(t *testing.T) {
	f := newFakeEngine()
	d := newTestDocker(f)
	if _, err := d.Run(context.Background(), Spec{Command: "echo hi", Image: "alpine:latest", Dir: "/home/u/proj"}); err != nil {
		t.Fatal(err)
	}
	runs := f.callsTo("run")
	if len(runs) != 1 {
		t.Fatalf("got %d run calls", len(runs))
	}
	args := runs[0]
	if !slices.Contains(args, "--pull=never") {
		t.Errorf("args %v missing --pull=never", args)
	}
	if name := argAfter(args, "--name"); !strings.HasPrefix(name, "gostest-") {
		t.Errorf("container name = %q, want gostest- prefix", name)
	}
	if got := argAfter(args, "-v"); got != "/home/u/proj:/home/u/proj:ro" {
		t.Errorf("mount = %q", got)
	}
	if got := argAfter(args, "-w"); got != "/home/u/proj" {
		t.Errorf("workdir = %q", got)
	}
	if got := argAfter(args, "--entrypoint"); got != "/bin/sh" {
		t.Errorf("entrypoint = %q", got)
	}
	tail := args[len(args)-3:]
	if !slices.Equal(tail, []string{"alpine:latest", "-c", "echo hi"}) {
		t.Errorf("args tail = %v", tail)
	}
	if f.binaries[0] != "docker" {
		t.Errorf("binary = %q", f.binaries[0])
	}
}

func TestDockerRunUsesAnInitProcess(t *testing.T) {
	f := newFakeEngine()
	d := newTestDocker(f)
	if _, err := d.Run(context.Background(), Spec{Command: "true", Image: "alpine"}); err != nil {
		t.Fatal(err)
	}
	args := f.callsTo("run")[0]
	// Without an init the shell is PID 1, which ignores signals it sends
	// to itself. The option has to precede the image to apply to docker.
	if i := slices.Index(args, "--init"); i < 0 || i > slices.Index(args, "alpine") {
		t.Errorf("args %v: want --init before the image", args)
	}
}

func TestDockerRunWithoutDirHasNoMount(t *testing.T) {
	f := newFakeEngine()
	d := newTestDocker(f)
	if _, err := d.Run(context.Background(), Spec{Command: "true", Image: "alpine"}); err != nil {
		t.Fatal(err)
	}
	args := f.callsTo("run")[0]
	if slices.Contains(args, "-v") || slices.Contains(args, "-w") {
		t.Fatalf("unexpected mount in %v", args)
	}
}

func TestDockerRunUsesConfiguredBinary(t *testing.T) {
	f := newFakeEngine()
	d := NewDocker("podman")
	d.Exec = f
	if _, err := d.Run(context.Background(), Spec{Command: "true", Image: "alpine"}); err != nil {
		t.Fatal(err)
	}
	if f.binaries[0] != "podman" {
		t.Fatalf("binary = %q, want podman", f.binaries[0])
	}
}

func TestDockerRunUniqueContainerNames(t *testing.T) {
	f := newFakeEngine()
	d := newTestDocker(f)
	for range 2 {
		if _, err := d.Run(context.Background(), Spec{Command: "true", Image: "alpine"}); err != nil {
			t.Fatal(err)
		}
	}
	runs := f.callsTo("run")
	if argAfter(runs[0], "--name") == argAfter(runs[1], "--name") {
		t.Fatal("container names must be unique")
	}
}

func TestDockerRunResult(t *testing.T) {
	f := newFakeEngine()
	f.run = func(context.Context, string, string) ([]byte, []byte, int, error) {
		return []byte("out\n"), []byte("err\n"), 3, nil
	}
	res, err := newTestDocker(f).Run(context.Background(), Spec{Command: "x", Image: "alpine"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stdout != "out\n" || res.Stderr != "err\n" || res.ExitCode != 3 || res.TimedOut {
		t.Fatalf("unexpected result %+v", res)
	}
}

func TestDockerRunContainerThatDidNotStartIsAnError(t *testing.T) {
	tests := []struct {
		name, startedAt, stderr string
		code                    int
	}{
		{"no container", "", "docker: Error response from daemon: No such image: alpine:latest", 125},
		{"mount failure", "0001-01-01T00:00:00Z", "docker: Error response from daemon: error mounting", 125},
		{"not executable", "0001-01-01T00:00:00Z", "docker: Error response from daemon: permission denied", 126},
		{"no entrypoint", "0001-01-01T00:00:00Z", "docker: Error response from daemon: stat /bin/sh: no such file or directory", 127},
		{"podman", "0001-01-01 00:00:00 +0000 UTC", "Error: crun: executable file not found", 127},
		{"unfamiliar message", "", "something new went wrong", 125},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeEngine()
			f.startedAt = tt.startedAt
			f.run = func(context.Context, string, string) ([]byte, []byte, int, error) {
				return nil, []byte(tt.stderr + "\n"), tt.code, nil
			}
			_, err := newTestDocker(f).Run(context.Background(), Spec{Command: "x", Image: "alpine:latest"})
			if err == nil || !strings.Contains(err.Error(), tt.stderr) {
				t.Fatalf("err = %v, want engine error", err)
			}
		})
	}
}

func TestDockerRunCommandLookingLikeAnEngineErrorIsAResult(t *testing.T) {
	for _, code := range []int{125, 126, 127} {
		for _, stderr := range []string{"", "my tool failed\n", "Error: boom\n", "docker: boom\n", "x: Error response from daemon: boom\n"} {
			f := newFakeEngine()
			f.run = func(context.Context, string, string) ([]byte, []byte, int, error) {
				return nil, []byte(stderr), code, nil
			}
			res, err := newTestDocker(f).Run(context.Background(), Spec{Command: "x", Image: "alpine"})
			if err != nil {
				t.Errorf("exit %d with %q is not an engine error: %v", code, stderr, err)
			} else if res.ExitCode != code || res.Stderr != stderr {
				t.Errorf("result = %+v, want exit %d with %q", res, code, stderr)
			}
		}
	}
}

func TestDockerRunInspectsOnlyEngineExitCodes(t *testing.T) {
	for _, code := range []int{0, 1, 124, 128, 137} {
		f := newFakeEngine()
		f.run = func(context.Context, string, string) ([]byte, []byte, int, error) {
			return nil, nil, code, nil
		}
		if _, err := newTestDocker(f).Run(context.Background(), Spec{Command: "x", Image: "alpine"}); err != nil {
			t.Fatal(err)
		}
		if c := f.callsTo("container"); len(c) != 0 {
			t.Errorf("exit %d: unneeded engine calls %v", code, c)
		}
	}
}

func TestDockerRunExecFailure(t *testing.T) {
	f := newFakeEngine()
	f.run = func(context.Context, string, string) ([]byte, []byte, int, error) {
		return nil, nil, -1, errors.New("exec: \"docker\": executable file not found in $PATH")
	}
	if _, err := newTestDocker(f).Run(context.Background(), Spec{Command: "x", Image: "alpine"}); err == nil {
		t.Fatal("expected an error")
	}
}

func blockingRun(ctx context.Context, _, _ string) ([]byte, []byte, int, error) {
	<-ctx.Done()
	return []byte("partial\n"), nil, -1, ctx.Err()
}

func TestDockerRunTimeoutRemovesContainer(t *testing.T) {
	f := newFakeEngine()
	f.run = blockingRun
	d := newTestDocker(f)
	res, err := d.Run(context.Background(), Spec{Command: "sleep 100", Image: "alpine", Timeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatalf("timeout is a result, not an error: %v", err)
	}
	if !res.TimedOut || res.ExitCode != ExitTimeout {
		t.Fatalf("unexpected result %+v", res)
	}
	if res.Stdout != "partial\n" {
		t.Errorf("stdout = %q, want partial output", res.Stdout)
	}
	name := argAfter(f.callsTo("run")[0], "--name")
	rms := f.callsTo("rm")
	if len(rms) != 1 || !slices.Equal(rms[0], []string{"rm", "-f", "-v", name}) {
		t.Fatalf("rm calls = %v, want rm -f -v %s", rms, name)
	}
}

func TestDockerRunCancellationRemovesContainer(t *testing.T) {
	f := newFakeEngine()
	f.run = blockingRun
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	_, err := newTestDocker(f).Run(ctx, Spec{Command: "sleep 100", Image: "alpine"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(f.callsTo("rm")) != 1 {
		t.Fatal("container should be removed after cancellation")
	}
}

func TestDockerRunRemovesContainer(t *testing.T) {
	for _, code := range []int{0, 1, 125} {
		for _, startedAt := range []string{"2026-12-25T10:50:48Z", "0001-01-01T00:00:00Z"} {
			f := newFakeEngine()
			f.startedAt = startedAt
			f.run = func(context.Context, string, string) ([]byte, []byte, int, error) {
				return nil, nil, code, nil
			}
			_, _ = newTestDocker(f).Run(context.Background(), Spec{Command: "x", Image: "alpine"})
			name := argAfter(f.callsTo("run")[0], "--name")
			// It is inspected before, and -v also removes its anonymous volumes.
			want := []string{"rm", "-f", "-v", name}
			if last := f.calls[len(f.calls)-1]; !slices.Equal(last, want) || len(f.callsTo("rm")) != 1 {
				t.Errorf("exit %d: calls = %v, want a single, last %v", code, f.calls, want)
			}
		}
	}
}

func TestDockerRunTruncatesHugeOutput(t *testing.T) {
	f := newFakeEngine()
	f.run = func(context.Context, string, string) ([]byte, []byte, int, error) {
		return []byte(strings.Repeat("a", MaxOutput+10)), []byte("e"), 0, nil
	}
	res, err := newTestDocker(f).Run(context.Background(), Spec{Command: "x", Image: "alpine"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || len(res.Stdout) != MaxOutput || res.Stderr != "e" {
		t.Fatalf("truncated=%v len=%d stderr=%q", res.Truncated, len(res.Stdout), res.Stderr)
	}
}

func TestDockerRunRecordsDuration(t *testing.T) {
	f := newFakeEngine()
	f.run = func(context.Context, string, string) ([]byte, []byte, int, error) {
		time.Sleep(20 * time.Millisecond)
		return nil, nil, 0, nil
	}
	res, err := newTestDocker(f).Run(context.Background(), Spec{Command: "x", Image: "alpine"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Duration < 20*time.Millisecond {
		t.Fatalf("duration = %v", res.Duration)
	}
}

func TestDockerAvailable(t *testing.T) {
	f := newFakeEngine()
	d := newTestDocker(f)
	if err := d.Available(context.Background()); err != nil {
		t.Fatalf("Available: %v", err)
	}
	if c := f.callsTo("version"); len(c) != 1 {
		t.Fatalf("version calls = %v", c)
	}
}

func TestDockerAvailableDaemonDown(t *testing.T) {
	f := newFakeEngine()
	f.version = func() ([]byte, []byte, int, error) {
		return nil, []byte("Cannot connect to the Docker daemon at unix:///var/run/docker.sock.\n"), 1, nil
	}
	err := newTestDocker(f).Available(context.Background())
	if err == nil || !strings.Contains(err.Error(), "Cannot connect") {
		t.Fatalf("err = %v, want daemon error", err)
	}
}

func TestDockerAvailableBinaryMissing(t *testing.T) {
	f := newFakeEngine()
	f.version = func() ([]byte, []byte, int, error) {
		return nil, nil, -1, errors.New("executable file not found")
	}
	err := newTestDocker(f).Available(context.Background())
	if err == nil || !strings.Contains(err.Error(), "docker") {
		t.Fatalf("err = %v, want an error naming the binary", err)
	}
}

var alpine = distro.Distro{Name: "alpine", Image: "alpine:latest", PackageManager: distro.APK}

func TestPrepareExistingImageWithoutPackages(t *testing.T) {
	f := newFakeEngine()
	f.images["alpine:latest"] = "sha256:aaa"
	env, err := newTestDocker(f).Prepare(context.Background(), alpine, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	want := Environment{Distro: alpine, Image: "alpine:latest", ImageID: "sha256:aaa", Shell: "busybox ash"}
	if env.Distro != want.Distro || env.Image != want.Image || env.ImageID != want.ImageID || env.Shell != want.Shell || len(env.Packages) != 0 {
		t.Fatalf("env = %+v, want %+v", env, want)
	}
	if len(f.callsTo("pull")) != 0 || len(f.callsTo("build")) != 0 {
		t.Fatal("nothing should be pulled or built")
	}
}

func TestPreparePullsMissingImage(t *testing.T) {
	f := newFakeEngine()
	f.remote["alpine:latest"] = "sha256:aaa"
	env, err := newTestDocker(f).Prepare(context.Background(), alpine, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	pulls := f.callsTo("pull")
	if len(pulls) != 1 || pulls[0][len(pulls[0])-1] != "alpine:latest" {
		t.Fatalf("pull calls = %v", pulls)
	}
	if env.ImageID != "sha256:aaa" {
		t.Fatalf("ImageID = %q", env.ImageID)
	}
}

func TestPreparePullFailure(t *testing.T) {
	f := newFakeEngine()
	_, err := newTestDocker(f).Prepare(context.Background(), alpine, nil, false)
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "alpine:latest") || !strings.Contains(err.Error(), "pull access denied") {
		t.Fatalf("err = %v, want image name and engine message", err)
	}
}

func pullingDocker(f *fakeEngine) *Docker {
	d := newTestDocker(f)
	d.Pull = true
	return d
}

func TestPrepareWithPullRefreshesExistingImage(t *testing.T) {
	f := newFakeEngine()
	f.images["alpine:latest"] = "sha256:old"
	f.remote["alpine:latest"] = "sha256:new"
	env, err := pullingDocker(f).Prepare(context.Background(), alpine, []string{"bash"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if pulls := f.callsTo("pull"); len(pulls) != 1 || pulls[0][len(pulls[0])-1] != "alpine:latest" {
		t.Fatalf("pull calls = %v, want one of alpine:latest", pulls)
	}
	if !strings.Contains(f.dockerfiles()[0], "FROM alpine:latest") {
		t.Fatalf("Dockerfile = %q", f.dockerfiles()[0])
	}
	// The derived image is tagged by the new base image ID, so the
	// packages are installed on the fresh image.
	script, err := distro.InstallScript(alpine.PackageManager, []string{"bash"})
	if err != nil {
		t.Fatal(err)
	}
	if stale := derivedTag(alpine, "sha256:old", script); env.Image == stale {
		t.Fatalf("derived image %s was built for the stale base image", env.Image)
	}
}

func TestPrepareWithPullReturnsTheNewImageID(t *testing.T) {
	f := newFakeEngine()
	f.images["alpine:latest"] = "sha256:old"
	f.remote["alpine:latest"] = "sha256:new"
	env, err := pullingDocker(f).Prepare(context.Background(), alpine, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if env.ImageID != "sha256:new" {
		t.Fatalf("ImageID = %q, want the pulled sha256:new", env.ImageID)
	}
}

func TestPrepareWithoutPullKeepsExistingImage(t *testing.T) {
	f := newFakeEngine()
	f.images["alpine:latest"] = "sha256:old"
	f.remote["alpine:latest"] = "sha256:new"
	env, err := newTestDocker(f).Prepare(context.Background(), alpine, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.callsTo("pull")) != 0 || env.ImageID != "sha256:old" {
		t.Fatalf("pulls = %v, ImageID = %q, want no pull and sha256:old", f.callsTo("pull"), env.ImageID)
	}
}

func TestPrepareWithPullPullsEachImageOnce(t *testing.T) {
	f := newFakeEngine()
	f.images["alpine:latest"] = "sha256:old"
	f.remote["alpine:latest"] = "sha256:new"
	f.remote["debian:latest"] = "sha256:deb"
	d := pullingDocker(f)
	ctx := context.Background()
	other := distro.Distro{Name: "alpine-edge", Image: "alpine:latest", PackageManager: distro.APK}
	debian := distro.Distro{Name: "debian", Image: "debian:latest", PackageManager: distro.APT}
	for _, dist := range []distro.Distro{alpine, other, alpine, debian} {
		env, err := d.Prepare(ctx, dist, nil, false)
		if err != nil {
			t.Fatalf("%s: %v", dist.Name, err)
		}
		if env.ImageID == "sha256:old" {
			t.Fatalf("%s: got the stale image", dist.Name)
		}
	}
	var refs []string
	for _, c := range f.callsTo("pull") {
		refs = append(refs, c[len(c)-1])
	}
	if want := []string{"alpine:latest", "debian:latest"}; !slices.Equal(refs, want) {
		t.Fatalf("pulled %v, want %v", refs, want)
	}
}

func TestPrepareWithPullConcurrentPreparesShareOnePull(t *testing.T) {
	f := newFakeEngine()
	f.images["alpine:latest"] = "sha256:old"
	f.remote["alpine:latest"] = "sha256:new"
	f.pullGate = make(chan struct{})
	d := pullingDocker(f)

	const n = 4
	ids := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			env, err := d.Prepare(context.Background(), alpine, nil, false)
			ids[i], errs[i] = env.ImageID, err
		})
	}
	// Let every goroutine reach the pull before it finishes.
	deadline := time.Now().Add(5 * time.Second)
	for len(f.callsTo("pull")) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	close(f.pullGate)
	wg.Wait()

	if got := len(f.callsTo("pull")); got != 1 {
		t.Fatalf("pull calls = %d, want 1", got)
	}
	for i := range n {
		if errs[i] != nil || ids[i] != "sha256:new" {
			t.Fatalf("Prepare %d = %q, %v; want sha256:new", i, ids[i], errs[i])
		}
	}
}

func TestPrepareWithPullWaitingIsCancelable(t *testing.T) {
	f := newFakeEngine()
	f.images["alpine:latest"] = "sha256:old"
	f.remote["alpine:latest"] = "sha256:new"
	f.pullGate = make(chan struct{})
	defer close(f.pullGate)
	d := pullingDocker(f)

	// The first Prepare blocks in the pull with a context that is never
	// canceled; the second waits for it and must give up on cancellation.
	go func() { _, _ = d.Prepare(context.Background(), alpine, nil, false) }()
	deadline := time.Now().Add(5 * time.Second)
	for len(f.callsTo("pull")) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := d.Prepare(ctx, alpine, nil, false)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Prepare kept waiting for another pull after its context ended")
	}
}

func TestPrepareWithPullFailureIsAnErrorEvenWithLocalImage(t *testing.T) {
	f := newFakeEngine()
	f.images["alpine:latest"] = "sha256:old"
	_, err := pullingDocker(f).Prepare(context.Background(), alpine, nil, false)
	if err == nil {
		t.Fatal("a failed pull must be an error, the user asked for a fresh image")
	}
	if !strings.Contains(err.Error(), "alpine:latest") || !strings.Contains(err.Error(), "pull access denied") {
		t.Fatalf("err = %v, want image name and engine message", err)
	}
}

func TestPrepareBuildsImageWithPackages(t *testing.T) {
	f := newFakeEngine()
	f.images["alpine:latest"] = "sha256:aaa"
	env, err := newTestDocker(f).Prepare(context.Background(), alpine, []string{"curl", "bash"}, false)
	if err != nil {
		t.Fatal(err)
	}
	builds := f.callsTo("build")
	if len(builds) != 1 {
		t.Fatalf("build calls = %v", builds)
	}
	tag := argAfter(builds[0], "-t")
	if !strings.HasPrefix(tag, "gostest/alpine:") {
		t.Errorf("tag = %q, want gostest/alpine:<hash>", tag)
	}
	if argAfter(builds[0], "-f") != "-" {
		t.Errorf("build should read the Dockerfile from stdin: %v", builds[0])
	}
	if slices.Contains(builds[0], "--no-cache") {
		t.Errorf("unexpected --no-cache: %v", builds[0])
	}
	dockerfile := f.stdinOf("build")
	if !strings.Contains(dockerfile, "FROM alpine:latest\n") || !strings.Contains(dockerfile, "RUN apk add --no-cache 'curl' 'bash'\n") {
		t.Errorf("Dockerfile = %q", dockerfile)
	}
	if env.Image != tag {
		t.Errorf("env.Image = %q, want built tag %q", env.Image, tag)
	}
	if env.ImageID != f.images[tag] {
		t.Errorf("env.ImageID = %q, want %q", env.ImageID, f.images[tag])
	}
	if !slices.Equal(env.Packages, []string{"curl", "bash"}) {
		t.Errorf("env.Packages = %v", env.Packages)
	}
}

func TestPrepareProbesPreparedImage(t *testing.T) {
	f := newFakeEngine()
	f.images["alpine:latest"] = "sha256:aaa"
	var probed []string
	f.run = func(_ context.Context, image, command string) ([]byte, []byte, int, error) {
		if command == ProbeCommand {
			probed = append(probed, image)
		}
		return []byte("/bin/busybox\n"), nil, 0, nil
	}
	env, err := newTestDocker(f).Prepare(context.Background(), alpine, []string{"bash"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(probed, []string{env.Image}) {
		t.Fatalf("probed %v, want the prepared image %q", probed, env.Image)
	}
}

func TestPrepareReusesBuiltImage(t *testing.T) {
	f := newFakeEngine()
	f.images["alpine:latest"] = "sha256:aaa"
	d := newTestDocker(f)
	first, err := d.Prepare(context.Background(), alpine, []string{"curl"}, false)
	if err != nil {
		t.Fatal(err)
	}
	second, err := d.Prepare(context.Background(), alpine, []string{"curl"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.callsTo("build")) != 1 {
		t.Fatalf("image should be built once, got %d builds", len(f.callsTo("build")))
	}
	if first.Image != second.Image || first.ImageID != second.ImageID {
		t.Fatalf("environments differ: %+v vs %+v", first, second)
	}
}

func TestPrepareRebuild(t *testing.T) {
	f := newFakeEngine()
	f.images["alpine:latest"] = "sha256:aaa"
	d := newTestDocker(f)
	if _, err := d.Prepare(context.Background(), alpine, []string{"curl"}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Prepare(context.Background(), alpine, []string{"curl"}, true); err != nil {
		t.Fatal(err)
	}
	builds := f.callsTo("build")
	if len(builds) != 2 {
		t.Fatalf("rebuild should build again, got %d builds", len(builds))
	}
	if !slices.Contains(builds[1], "--no-cache") {
		t.Fatalf("rebuild should pass --no-cache: %v", builds[1])
	}
}

// A rebuild takes the tag from the old image, which nothing would remove then.
func TestRebuildRemovesTheOldImage(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(f *fakeEngine, old string)
		want    []string
	}{
		{"untagged", func(*fakeEngine, string) {}, []string{"sha256:built1"}},
		{"tagged by the user", func(f *fakeEngine, old string) { f.images["mine:1"] = old }, nil},
		{"removal fails", func(f *fakeEngine, old string) { f.rmErr[old] = "image is being used by a container\n" }, []string{"sha256:built1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeEngine()
			f.images["alpine:latest"] = "sha256:aaa"
			d := newTestDocker(f)
			first, err := d.Prepare(context.Background(), alpine, []string{"curl"}, false)
			if err != nil {
				t.Fatal(err)
			}
			tt.prepare(f, first.ImageID)
			if _, err := d.Prepare(context.Background(), alpine, []string{"curl"}, true); err != nil {
				t.Fatal(err)
			}
			if got := f.removed(); !slices.Equal(got, tt.want) {
				t.Errorf("removed %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFailedRebuildKeepsTheOldImage(t *testing.T) {
	f := newFakeEngine()
	f.images["alpine:latest"] = "sha256:aaa"
	d := newTestDocker(f)
	if _, err := d.Prepare(context.Background(), alpine, []string{"curl"}, false); err != nil {
		t.Fatal(err)
	}
	f.buildErr = "no network\n"
	if _, err := d.Prepare(context.Background(), alpine, []string{"curl"}, true); err == nil {
		t.Fatal("want the build error")
	}
	if got := f.removed(); len(got) != 0 {
		t.Errorf("removed %v, want nothing", got)
	}
}

func TestPrepareTagDependsOnBaseAndPackages(t *testing.T) {
	tagFor := func(baseID string, pkgs []string) string {
		f := newFakeEngine()
		f.images["alpine:latest"] = baseID
		env, err := newTestDocker(f).Prepare(context.Background(), alpine, pkgs, false)
		if err != nil {
			t.Fatal(err)
		}
		return env.Image
	}
	a := tagFor("sha256:aaa", []string{"curl"})
	if a != tagFor("sha256:aaa", []string{"curl"}) {
		t.Error("tag must be deterministic")
	}
	if a == tagFor("sha256:aaa", []string{"git"}) {
		t.Error("tag must depend on the packages")
	}
	if a == tagFor("sha256:bbb", []string{"curl"}) {
		t.Error("tag must depend on the base image ID")
	}
}

func TestPrepareTagSanitizesTaggedNames(t *testing.T) {
	f := newFakeEngine()
	ubuntu := distro.Distro{Name: "ubuntu:22.04", Image: "ubuntu:22.04", PackageManager: distro.APT}
	f.images["ubuntu:22.04"] = "sha256:uuu"
	env, err := newTestDocker(f).Prepare(context.Background(), ubuntu, []string{"curl"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(env.Image, "gostest/ubuntu-22.04:") {
		t.Fatalf("image = %q, want gostest/ubuntu-22.04:<hash>", env.Image)
	}
}

func TestPrepareBuildFailure(t *testing.T) {
	f := newFakeEngine()
	f.images["alpine:latest"] = "sha256:aaa"
	f.buildErr = "ERROR: unable to select packages:\n  nosuchpkg (no such package)\n"
	_, err := newTestDocker(f).Prepare(context.Background(), alpine, []string{"nosuchpkg"}, false)
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "nosuchpkg (no such package)") {
		t.Fatalf("err = %v, want the package manager output", err)
	}
}

func TestPrepareInvalidPackage(t *testing.T) {
	f := newFakeEngine()
	f.images["alpine:latest"] = "sha256:aaa"
	if _, err := newTestDocker(f).Prepare(context.Background(), alpine, []string{"curl;id"}, false); err == nil {
		t.Fatal("expected an error")
	}
	if len(f.callsTo("build")) != 0 {
		t.Fatal("nothing should be built for an invalid package")
	}
}

func TestPrepareImageWithoutAWorkingShell(t *testing.T) {
	tests := []struct {
		name, stderr string
		code         int
		err          error
	}{
		{"missing", "[FATAL tini (7)] exec /bin/sh failed: No such file or directory", 127, nil},
		{"wrong architecture", "[FATAL tini (7)] exec /bin/sh failed: Exec format error", 126, nil},
		{"engine failure", "exec: docker: killed", -1, errors.New("exec: docker: killed")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeEngine()
			f.images["alpine:latest"] = "sha256:aaa"
			f.run = func(context.Context, string, string) ([]byte, []byte, int, error) {
				return nil, []byte(tt.stderr + "\n"), tt.code, tt.err
			}
			_, err := newTestDocker(f).Prepare(context.Background(), alpine, nil, false)
			if err == nil || !strings.Contains(err.Error(), tt.stderr) || !strings.Contains(err.Error(), "alpine") {
				t.Fatalf("err = %v, want the image and %q", err, tt.stderr)
			}
		})
	}
}

func TestPrepareUnidentifiedShellIsNotFatal(t *testing.T) {
	f := newFakeEngine()
	f.images["alpine:latest"] = "sha256:aaa"
	f.probe["alpine:latest"] = ""
	env, err := newTestDocker(f).Prepare(context.Background(), alpine, nil, false)
	if err != nil {
		t.Fatalf("the shell runs, so Prepare must not fail: %v", err)
	}
	if env.Shell != "unknown" {
		t.Fatalf("Shell = %q, want unknown", env.Shell)
	}
}

func TestPrepareDetectsShell(t *testing.T) {
	f := newFakeEngine()
	debian := distro.Distro{Name: "debian", Image: "debian:latest", PackageManager: distro.APT}
	f.images["debian:latest"] = "sha256:ddd"
	f.probe["debian:latest"] = "/usr/bin/dash\n"
	env, err := newTestDocker(f).Prepare(context.Background(), debian, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if env.Shell != "dash" {
		t.Fatalf("Shell = %q, want dash", env.Shell)
	}
}

func TestDockerRunNeverMountsOverSystemDirectories(t *testing.T) {
	unsafe := []string{"/", "/tmp", "/home", "/usr", "/usr/local/src", "/etc", "/etc/nginx", "/bin", "/sbin",
		"/lib", "/lib64", "/var", "/var/lib/x", "/proc", "/sys", "/dev", "/run", "/boot", "/root", "/opt"}
	for _, dir := range unsafe {
		t.Run(dir, func(t *testing.T) {
			f := newFakeEngine()
			if _, err := newTestDocker(f).Run(context.Background(), Spec{Command: "true", Image: "alpine", Dir: dir}); err != nil {
				t.Fatal(err)
			}
			args := f.callsTo("run")[0]
			if got := argAfter(args, "-v"); got != dir+":"+FallbackMountPoint+":ro" {
				t.Errorf("mount = %q, want %s mounted at %s", got, dir, FallbackMountPoint)
			}
			if got := argAfter(args, "-w"); got != FallbackMountPoint {
				t.Errorf("workdir = %q, want %s", got, FallbackMountPoint)
			}
		})
	}
}

func TestDockerRunMountsProjectDirectoriesInPlace(t *testing.T) {
	for _, dir := range []string{"/home/u/proj", "/tmp/build", "/srv/app", "/opt/tool/src", "/root/proj", "/mnt/data/x", "/usrlocal"} {
		t.Run(dir, func(t *testing.T) {
			f := newFakeEngine()
			if _, err := newTestDocker(f).Run(context.Background(), Spec{Command: "true", Image: "alpine", Dir: dir}); err != nil {
				t.Fatal(err)
			}
			if got := argAfter(f.callsTo("run")[0], "-v"); got != dir+":"+dir+":ro" {
				t.Errorf("mount = %q, want in place", got)
			}
		})
	}
}

func TestMountPoint(t *testing.T) {
	if MountPoint("/home/u/proj") != "/home/u/proj" || MountPoint("/etc") != FallbackMountPoint || MountPoint("/usr/x/") != FallbackMountPoint {
		t.Fatal("MountPoint does not match Run's behaviour")
	}
}

func alpineEnv(f *fakeEngine) Environment {
	f.images["alpine:latest"] = "sha256:aaa"
	return Environment{Distro: alpine, Image: "alpine:latest", ImageID: "sha256:aaa", Shell: "busybox ash", Packages: []string{"bash"}}
}

// availableRun reports the given commands as installed by the
// availability check and behaves like the default fake otherwise.
func availableRun(f *fakeEngine, cmds ...string) func(context.Context, string, string) ([]byte, []byte, int, error) {
	return func(_ context.Context, image, command string) ([]byte, []byte, int, error) {
		if command == ProbeCommand {
			return []byte("/bin/busybox\n"), nil, 0, nil
		}
		var out strings.Builder
		for _, c := range cmds {
			if strings.Contains(command, "'"+c+"'") {
				out.WriteString(c + "\n")
			}
		}
		return []byte(out.String()), nil, 0, nil
	}
}

func TestProvideBuildsOnTopOfEnvironment(t *testing.T) {
	f := newFakeEngine()
	env := alpineEnv(f)
	f.run = availableRun(f, "jq", "curl")
	got, err := newTestDocker(f).Provide(context.Background(), env, []string{"jq", "curl"}, false)
	if err != nil {
		t.Fatal(err)
	}
	builds := f.callsTo("build")
	if len(builds) != 1 {
		t.Fatalf("build calls = %v", builds)
	}
	tag := argAfter(builds[0], "-t")
	if !strings.HasPrefix(tag, "gostest/alpine:") {
		t.Errorf("tag = %q, want gostest/alpine:<hash>", tag)
	}
	// The script installs the sorted command set, so the order the
	// commands were found in does not change the image.
	script, _ := distro.ProvideScript(distro.APK, []string{"curl", "jq"})
	dockerfile := f.stdinOf("build")
	if !strings.Contains(dockerfile, "FROM alpine:latest\n") || !strings.Contains(dockerfile, "RUN "+script+"\n") {
		t.Errorf("Dockerfile = %q", dockerfile)
	}
	if got.Image != tag || got.ImageID != f.images[tag] {
		t.Errorf("env = %+v, want image %s (%s)", got, tag, f.images[tag])
	}
	if !slices.Equal(got.Provided, []string{"jq", "curl"}) {
		t.Errorf("Provided = %v", got.Provided)
	}
	if got.Shell != env.Shell || !slices.Equal(got.Packages, env.Packages) || got.Distro != env.Distro {
		t.Errorf("env = %+v, want the rest of %+v kept", got, env)
	}
	if env.Provided != nil {
		t.Errorf("input environment was modified: %+v", env)
	}
}

func TestProvideReportsOnlyAvailableCommands(t *testing.T) {
	f := newFakeEngine()
	env := alpineEnv(f)
	var checked []string
	inner := availableRun(f, "jq")
	f.run = func(ctx context.Context, image, command string) ([]byte, []byte, int, error) {
		if command != ProbeCommand {
			checked = append(checked, image)
		}
		return inner(ctx, image, command)
	}
	got, err := newTestDocker(f).Provide(context.Background(), env, []string{"jq", "nopkg"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Provided, []string{"jq"}) {
		t.Errorf("Provided = %v, want only jq", got.Provided)
	}
	if !slices.Equal(checked, []string{got.Image}) {
		t.Errorf("availability checked in %v, want the derived image %s", checked, got.Image)
	}
}

func TestProvideIgnoresUnrequestedOutput(t *testing.T) {
	f := newFakeEngine()
	env := alpineEnv(f)
	f.run = func(_ context.Context, _, command string) ([]byte, []byte, int, error) {
		return []byte("jq\nmotd banner\n"), nil, 0, nil
	}
	got, err := newTestDocker(f).Provide(context.Background(), env, []string{"jq"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Provided, []string{"jq"}) {
		t.Errorf("Provided = %v", got.Provided)
	}
}

func TestProvideAccumulatesProvided(t *testing.T) {
	f := newFakeEngine()
	env := alpineEnv(f)
	env.Provided = []string{"git"}
	f.run = availableRun(f, "jq")
	got, err := newTestDocker(f).Provide(context.Background(), env, []string{"jq"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Provided, []string{"git", "jq"}) {
		t.Errorf("Provided = %v", got.Provided)
	}
}

func TestProvideNothing(t *testing.T) {
	f := newFakeEngine()
	env := alpineEnv(f)
	got, err := newTestDocker(f).Provide(context.Background(), env, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if got.Image != env.Image || len(f.callsTo("build")) != 0 {
		t.Errorf("env = %+v, builds = %v; want nothing done", got, f.callsTo("build"))
	}
}

func TestProvideReusesAndRebuilds(t *testing.T) {
	f := newFakeEngine()
	env := alpineEnv(f)
	f.run = availableRun(f, "jq")
	d := newTestDocker(f)
	first, err := d.Provide(context.Background(), env, []string{"jq"}, false)
	if err != nil {
		t.Fatal(err)
	}
	second, err := d.Provide(context.Background(), env, []string{"jq"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if f.builds != 1 || first.Image != second.Image {
		t.Errorf("builds = %d, images %s / %s; want the image reused", f.builds, first.Image, second.Image)
	}
	if _, err := d.Provide(context.Background(), env, []string{"jq"}, true); err != nil {
		t.Fatal(err)
	}
	builds := f.callsTo("build")
	if len(builds) != 2 || !slices.Contains(builds[1], "--no-cache") {
		t.Errorf("build calls = %v, want a --no-cache rebuild", builds)
	}
}

func TestProvideTagDependsOnBaseImage(t *testing.T) {
	f := newFakeEngine()
	env := alpineEnv(f)
	f.run = availableRun(f, "jq")
	d := newTestDocker(f)
	a, err := d.Provide(context.Background(), env, []string{"jq"}, false)
	if err != nil {
		t.Fatal(err)
	}
	env.ImageID = "sha256:other"
	b, err := d.Provide(context.Background(), env, []string{"jq"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if a.Image == b.Image {
		t.Errorf("same tag %s for different base images", a.Image)
	}
}

func TestProvideTagIgnoresCommandOrder(t *testing.T) {
	f := newFakeEngine()
	env := alpineEnv(f)
	f.run = availableRun(f, "jq", "curl")
	d := newTestDocker(f)
	a, err := d.Provide(context.Background(), env, []string{"jq", "curl"}, false)
	if err != nil {
		t.Fatal(err)
	}
	b, err := d.Provide(context.Background(), env, []string{"curl", "jq", "curl"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if f.builds != 1 || a.Image != b.Image {
		t.Errorf("builds = %d, images %s / %s; want one image for the same commands", f.builds, a.Image, b.Image)
	}
	if !slices.Equal(b.Provided, []string{"curl", "jq"}) {
		t.Errorf("Provided = %v, want each command once, in the order asked", b.Provided)
	}
}

func TestProvideAddsOnlyNewCommandsToClosestImage(t *testing.T) {
	f := newFakeEngine()
	env := alpineEnv(f)
	f.run = availableRun(f, "jq", "curl", "git", "wget")
	d := newTestDocker(f)
	small, err := d.Provide(context.Background(), env, []string{"jq"}, false)
	if err != nil {
		t.Fatal(err)
	}
	closest, err := d.Provide(context.Background(), env, []string{"jq", "curl"}, false)
	if err != nil {
		t.Fatal(err)
	}
	// Not a subset of what is asked next: never a starting point.
	if _, err := d.Provide(context.Background(), env, []string{"jq", "wget"}, false); err != nil {
		t.Fatal(err)
	}
	got, err := d.Provide(context.Background(), env, []string{"git", "curl", "jq"}, false)
	if err != nil {
		t.Fatal(err)
	}

	builds := f.callsTo("build")
	if len(builds) != 4 {
		t.Fatalf("build calls = %v", builds)
	}
	dockerfiles := f.dockerfiles()
	curl, _ := distro.ProvideScript(distro.APK, []string{"curl"})
	if !strings.Contains(dockerfiles[1], "FROM "+small.Image+"\n") || !strings.Contains(dockerfiles[1], "RUN "+curl+"\n") {
		t.Errorf("second Dockerfile = %q, want only curl installed on %s", dockerfiles[1], small.Image)
	}
	git, _ := distro.ProvideScript(distro.APK, []string{"git"})
	if !strings.Contains(dockerfiles[3], "FROM "+closest.Image+"\n") || !strings.Contains(dockerfiles[3], "RUN "+git+"\n") {
		t.Errorf("last Dockerfile = %q, want only git installed on %s", dockerfiles[3], closest.Image)
	}
	if l := f.labels[got.Image]; l["io.gostest.base"] != env.ImageID || l["io.gostest.commands"] != "curl git jq" {
		t.Errorf("labels = %v, want base %s and every command", l, env.ImageID)
	}
	if !slices.Equal(got.Provided, []string{"git", "curl", "jq"}) {
		t.Errorf("Provided = %v", got.Provided)
	}

	// The image a derived image starts from is cleaned up after it.
	if err := d.Cleanup(context.Background()); err != nil {
		t.Fatal(err)
	}
	removed := f.removed()
	if i, j := slices.Index(removed, got.Image), slices.Index(removed, closest.Image); i < 0 || j < 0 || i > j {
		t.Errorf("removed %v, want %s before %s", removed, got.Image, closest.Image)
	}
}

// Podman lists images built without a registry as localhost/<name>.
func TestProvideReusesImagesListedUnderLocalhost(t *testing.T) {
	f := newFakeEngine()
	f.listPrefix = "localhost/"
	env := alpineEnv(f)
	f.run = availableRun(f, "jq", "curl")
	d := newTestDocker(f)
	first, err := d.Provide(context.Background(), env, []string{"jq"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Provide(context.Background(), env, []string{"jq", "curl"}, false); err != nil {
		t.Fatal(err)
	}
	if df := f.dockerfiles()[1]; !strings.Contains(df, "FROM "+first.Image+"\n") {
		t.Errorf("Dockerfile = %q, want a build on %s", df, first.Image)
	}
}

func TestProvideReusesOnlyImagesOfSameBase(t *testing.T) {
	f := newFakeEngine()
	env := alpineEnv(f)
	f.run = availableRun(f, "jq", "curl")
	d := newTestDocker(f)
	if _, err := d.Provide(context.Background(), env, []string{"jq"}, false); err != nil {
		t.Fatal(err)
	}
	other := env
	other.Image, other.ImageID = "alpine:edge", "sha256:edge"
	f.images[other.Image] = other.ImageID
	if _, err := d.Provide(context.Background(), other, []string{"jq", "curl"}, false); err != nil {
		t.Fatal(err)
	}
	if df := f.dockerfiles()[1]; !strings.Contains(df, "FROM alpine:edge\n") {
		t.Errorf("Dockerfile = %q, want a build on alpine:edge", df)
	}
}

// An image an earlier version built with another script may lack a command it
// is labelled with, because that script could not install it.
func TestProvideDoesNotReuseImagesOfAnotherScript(t *testing.T) {
	f := newFakeEngine()
	env := alpineEnv(f)
	f.run = availableRun(f, "jq", "curl")
	d := newTestDocker(f)
	first, err := d.Provide(context.Background(), env, []string{"jq"}, false)
	if err != nil {
		t.Fatal(err)
	}
	const old = "gostest/alpine:000000000000"
	f.images[old], f.labels[old] = f.images[first.Image], f.labels[first.Image]
	delete(f.images, first.Image)
	delete(f.labels, first.Image)
	if _, err := d.Provide(context.Background(), env, []string{"jq", "curl"}, false); err != nil {
		t.Fatal(err)
	}
	if df := f.dockerfiles()[1]; !strings.Contains(df, "FROM alpine:latest\n") {
		t.Errorf("Dockerfile = %q, want a build on the environment", df)
	}
}

func TestProvideRebuildStartsFromEnvironment(t *testing.T) {
	f := newFakeEngine()
	env := alpineEnv(f)
	f.run = availableRun(f, "jq", "curl")
	d := newTestDocker(f)
	if _, err := d.Provide(context.Background(), env, []string{"jq"}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Provide(context.Background(), env, []string{"jq", "curl"}, true); err != nil {
		t.Fatal(err)
	}
	builds := f.callsTo("build")
	script, _ := distro.ProvideScript(distro.APK, []string{"curl", "jq"})
	df := f.dockerfiles()[len(builds)-1]
	if len(builds) != 2 || !slices.Contains(builds[1], "--no-cache") ||
		!strings.Contains(df, "FROM alpine:latest\n") || !strings.Contains(df, "RUN "+script+"\n") {
		t.Errorf("builds = %v, Dockerfile = %q; want a full --no-cache build on the environment", builds, df)
	}
}

func TestProvideBuildFailure(t *testing.T) {
	f := newFakeEngine()
	env := alpineEnv(f)
	f.buildErr = "ERROR: unable to select packages"
	_, err := newTestDocker(f).Provide(context.Background(), env, []string{"jq"}, false)
	if err == nil || !strings.Contains(err.Error(), "unable to select packages") || !strings.Contains(err.Error(), "jq") {
		t.Fatalf("err = %v, want the build output and the command", err)
	}
}

func TestProvideInvalidCommand(t *testing.T) {
	f := newFakeEngine()
	env := alpineEnv(f)
	if _, err := newTestDocker(f).Provide(context.Background(), env, []string{"jq;id"}, false); err == nil {
		t.Fatal("expected an error")
	}
	if len(f.callsTo("build")) != 0 {
		t.Error("nothing should be built for an invalid command")
	}
}

func TestProvideAvailabilityCheckFailure(t *testing.T) {
	f := newFakeEngine()
	env := alpineEnv(f)
	f.run = func(context.Context, string, string) ([]byte, []byte, int, error) {
		return nil, nil, -1, errors.New("exec: docker: killed")
	}
	if _, err := newTestDocker(f).Provide(context.Background(), env, []string{"jq"}, false); err == nil {
		t.Fatal("expected an error")
	}
}

func TestDerivedTagIsValidImageReference(t *testing.T) {
	dist := distro.Distro{Name: "ubuntu:Jammy", Image: "ubuntu:Jammy", PackageManager: distro.APT}
	tag := derivedTag(dist, "sha256:abc", "apt-get install -y curl")
	repo, _, _ := strings.Cut(tag, ":")
	if repo != strings.ToLower(repo) {
		t.Errorf("derivedTag(%q) = %q: repository names must be lowercase", dist.Name, tag)
	}
}

// removed returns the images removed with "image rm", in order.
func (f *fakeEngine) removed() []string {
	var out []string
	for _, c := range f.callsTo("image") {
		if c[1] == "rm" {
			out = append(out, c[len(c)-1])
		}
	}
	return out
}

func TestCleanupRemovesPulledAndBuiltImages(t *testing.T) {
	f := newFakeEngine()
	f.remote["alpine:latest"] = "sha256:aaa"
	f.run = availableRun(f, "jq")
	d := newTestDocker(f)
	ctx := context.Background()
	env, err := d.Prepare(ctx, alpine, []string{"bash"}, false)
	if err != nil {
		t.Fatal(err)
	}
	provided, err := d.Provide(ctx, env, []string{"jq"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Cleanup(ctx); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	// Images built on top of others go first, or removing the base
	// would fail because of its children.
	want := []string{provided.Image, env.Image, "alpine:latest"}
	if got := f.removed(); !slices.Equal(got, want) {
		t.Fatalf("removed %v, want %v", got, want)
	}
	if len(f.images) != 0 {
		t.Fatalf("images left: %v", f.images)
	}
}

func TestCleanupKeepsImagesThatExistedBefore(t *testing.T) {
	f := newFakeEngine()
	f.images["alpine:latest"] = "sha256:aaa"
	d := newTestDocker(f)
	env, err := d.Prepare(context.Background(), alpine, []string{"bash"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if got := f.removed(); !slices.Equal(got, []string{env.Image}) {
		t.Fatalf("removed %v, want only the derived image %s", got, env.Image)
	}
	if _, ok := f.images["alpine:latest"]; !ok {
		t.Fatal("a base image that was already there must be kept")
	}
}

func TestPrepareDoesNotTakeAnEngineErrorForAMissingImage(t *testing.T) {
	const down = "failed to connect to the docker API\n"
	tests := []struct{ name, image, inspErr, listErr string }{
		{"engine down", "alpine:latest", down, down},
		{"only inspect failed", "alpine:latest", down, ""},
		{"image without a tag", "alpine", down, ""},
		{"registry with a port and no tag", "localhost:5000/alpine", down, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeEngine()
			dist := alpine
			dist.Image = tt.image
			for _, ref := range []string{"alpine:latest", "localhost:5000/alpine:latest"} {
				f.images[ref] = "sha256:aaa"
			}
			f.remote[tt.image] = "sha256:new"
			f.inspErr, f.listErr = tt.inspErr, tt.listErr
			d := newTestDocker(f)
			if _, err := d.Prepare(context.Background(), dist, nil, false); err == nil || !strings.Contains(err.Error(), "failed to connect") {
				t.Errorf("err = %v, want the engine's error", err)
			}
			if c := f.callsTo("pull"); len(c) != 0 {
				t.Errorf("pulled %v, but the image may be there", c)
			}
			if err := d.Cleanup(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := f.removed(); len(got) != 0 {
				t.Errorf("Cleanup removed %v, which was there before the run", got)
			}
		})
	}
}

func TestPrepareImagePulledWhileLookingForIt(t *testing.T) {
	// ubuntu and wsl share an image: the pull of one can end between the
	// inspect and the ls of the other.
	f := newFakeEngine()
	f.images["alpine:latest"] = "sha256:aaa"
	f.inspErr = "Error: No such image: alpine:latest\n"
	f.onList = func() { f.inspErr = "" }
	env, err := newTestDocker(f).Prepare(context.Background(), alpine, nil, false)
	if err != nil || env.ImageID != "sha256:aaa" {
		t.Fatalf("env = %+v, err = %v; want the image that just arrived", env, err)
	}
}

func TestCleanupWithPullKeepsImagesThatExistedBefore(t *testing.T) {
	f := newFakeEngine()
	f.images["alpine:latest"] = "sha256:old"
	f.remote["alpine:latest"] = "sha256:new"
	d := pullingDocker(f)
	if _, err := d.Prepare(context.Background(), alpine, nil, false); err != nil {
		t.Fatal(err)
	}
	if err := d.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if got := f.removed(); len(got) != 0 {
		t.Fatalf("removed %v, want nothing: alpine:latest was there before the run", got)
	}
}

func TestCleanupWithPullRemovesImagesThatWereMissing(t *testing.T) {
	f := newFakeEngine()
	f.remote["alpine:latest"] = "sha256:new"
	d := pullingDocker(f)
	if _, err := d.Prepare(context.Background(), alpine, nil, false); err != nil {
		t.Fatal(err)
	}
	if err := d.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if got := f.removed(); !slices.Equal(got, []string{"alpine:latest"}) {
		t.Fatalf("removed %v, want [alpine:latest]", got)
	}
}

func TestCleanupRemovesReusedDerivedImages(t *testing.T) {
	f := newFakeEngine()
	f.images["alpine:latest"] = "sha256:aaa"
	first := newTestDocker(f)
	env, err := first.Prepare(context.Background(), alpine, []string{"bash"}, false)
	if err != nil {
		t.Fatal(err)
	}
	// A later run reuses the image built by an earlier one.
	second := newTestDocker(f)
	if _, err := second.Prepare(context.Background(), alpine, []string{"bash"}, false); err != nil {
		t.Fatal(err)
	}
	if err := second.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if got := f.removed(); !slices.Equal(got, []string{env.Image}) {
		t.Fatalf("removed %v, want the reused gostest image %s", got, env.Image)
	}
}

func TestCleanupWithoutImages(t *testing.T) {
	f := newFakeEngine()
	f.images["alpine:latest"] = "sha256:aaa"
	d := newTestDocker(f)
	if _, err := d.Prepare(context.Background(), alpine, nil, false); err != nil {
		t.Fatal(err)
	}
	if err := d.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if got := f.removed(); len(got) != 0 {
		t.Fatalf("removed %v, want nothing", got)
	}
}

func TestCleanupRemovesEachImageOnce(t *testing.T) {
	f := newFakeEngine()
	f.remote["alpine:latest"] = "sha256:aaa"
	d := newTestDocker(f)
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if _, err := d.Prepare(context.Background(), alpine, []string{"bash"}, false); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if err := d.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	got := f.removed()
	if len(got) != 2 || got[1] != "alpine:latest" {
		t.Fatalf("removed %v, want the derived image, then alpine:latest", got)
	}
	if err := d.Cleanup(context.Background()); err != nil {
		t.Fatalf("second Cleanup: %v", err)
	}
	if again := f.removed(); len(again) != 2 {
		t.Fatalf("a second Cleanup removed again: %v", again[2:])
	}
}

func TestCleanupIgnoresImagesThatAreGone(t *testing.T) {
	f := newFakeEngine()
	f.remote["alpine:latest"] = "sha256:aaa"
	d := newTestDocker(f)
	if _, err := d.Prepare(context.Background(), alpine, nil, false); err != nil {
		t.Fatal(err)
	}
	delete(f.images, "alpine:latest")
	if err := d.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup of an image removed meanwhile: %v", err)
	}
}

func TestCleanupAfterFailedPull(t *testing.T) {
	f := newFakeEngine()
	d := newTestDocker(f)
	if _, err := d.Prepare(context.Background(), alpine, nil, false); err == nil {
		t.Fatal("expected a pull error")
	}
	if err := d.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
}

func TestCleanupReportsFailuresAndContinues(t *testing.T) {
	f := newFakeEngine()
	f.remote["alpine:latest"] = "sha256:aaa"
	d := newTestDocker(f)
	env, err := d.Prepare(context.Background(), alpine, []string{"bash"}, false)
	if err != nil {
		t.Fatal(err)
	}
	f.rmErr[env.Image] = "Error response from daemon: conflict: image is being used by running container 1234\n"
	err = d.Cleanup(context.Background())
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), env.Image) || !strings.Contains(err.Error(), "being used") {
		t.Fatalf("err = %v, want image name and engine message", err)
	}
	if got := f.removed(); !slices.Contains(got, "alpine:latest") {
		t.Fatalf("removed %v: the other images should still be removed", got)
	}
}

// listImages makes refs the local images, listed in that order.
func (f *fakeEngine) listImages(refs ...string) {
	for _, ref := range refs {
		f.images[strings.TrimPrefix(ref, "localhost/")] = "sha256:" + ref
	}
	f.listing = strings.Join(refs, "\n") + "\n"
}

func TestClearImagesRemovesOnlyGostestImages(t *testing.T) {
	f := newFakeEngine()
	f.listImages(
		"gostest/alpine:0123456789ab",
		"gostest/wsl-22.04:ba9876543210",
		"alpine:latest",
		"<none>:<none>",
		"gostest/alpine:<none>",
		"gostest/alpine:latest",
		"gostest/tools/x:0123456789ab",
		"gostest-other/alpine:0123456789ab",
		"registry.example.com/gostest/alpine:0123456789ab",
	)
	n, err := newTestDocker(f).ClearImages(context.Background())
	if err != nil {
		t.Fatalf("ClearImages: %v", err)
	}
	// In the order listed, newest first: images are built on older ones.
	want := []string{"gostest/alpine:0123456789ab", "gostest/wsl-22.04:ba9876543210"}
	if got := f.removed(); !slices.Equal(got, want) || n != len(want) {
		t.Fatalf("removed %d: %v, want %v", n, got, want)
	}
}

// Podman lists local images as localhost/<name>.
func TestClearImagesListedUnderLocalhost(t *testing.T) {
	f := newFakeEngine()
	f.listImages("localhost/gostest/alpine:0123456789ab", "docker.io/library/alpine:latest")
	n, err := newTestDocker(f).ClearImages(context.Background())
	if got := f.removed(); err != nil || n != 1 || !slices.Equal(got, []string{"gostest/alpine:0123456789ab"}) {
		t.Fatalf("removed %d: %v, err = %v; want only the gostest image", n, got, err)
	}
}

func TestClearImagesWithoutImages(t *testing.T) {
	f := newFakeEngine()
	n, err := newTestDocker(f).ClearImages(context.Background())
	if got := f.removed(); err != nil || n != 0 || len(got) != 0 {
		t.Fatalf("removed %d: %v, err = %v; want nothing", n, got, err)
	}
}

func TestClearImagesListFailure(t *testing.T) {
	f := newFakeEngine()
	f.listErr = "failed to connect to the docker API\n"
	if _, err := newTestDocker(f).ClearImages(context.Background()); err == nil || !strings.Contains(err.Error(), "failed to connect") {
		t.Fatalf("err = %v, want the engine's error", err)
	}
}

func TestClearImagesReportsFailuresAndContinues(t *testing.T) {
	const used, gone, free = "gostest/a:000000000001", "gostest/b:000000000002", "gostest/c:000000000003"
	f := newFakeEngine()
	f.listImages(used, gone, free)
	f.rmErr[used] = "Error response from daemon: conflict: image is being used by running container 1234\n"
	delete(f.images, gone) // removed by someone else meanwhile
	n, err := newTestDocker(f).ClearImages(context.Background())
	if err == nil || !strings.Contains(err.Error(), used) || !strings.Contains(err.Error(), "being used") {
		t.Errorf("err = %v, want image name and engine message", err)
	}
	if err != nil && strings.Contains(err.Error(), gone) {
		t.Errorf("err = %v: an image that is gone is not a failure", err)
	}
	if _, left := f.images[free]; left || n != 1 {
		t.Errorf("removed %d, images left: %v; want only %s removed", n, f.images, free)
	}
}

func TestClearImagesStopsWhenInterrupted(t *testing.T) {
	f := newFakeEngine()
	f.listImages("gostest/a:000000000001", "gostest/b:000000000002")
	ctx, cancel := context.WithCancel(context.Background())
	f.onList = cancel
	if _, err := newTestDocker(f).ClearImages(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if got := f.removed(); len(got) != 0 {
		t.Errorf("removed %v after the interruption", got)
	}
}

func TestDockerRunMountsHostTools(t *testing.T) {
	f := newFakeEngine()
	d := newTestDocker(f)
	spec := Spec{Command: "a; b", Image: "alpine", Dir: "/home/u/proj", Mounts: []Mount{
		{Source: "/home/u/.local/bin/a", Target: "/usr/local/bin/a", Hash: "1"},
		{Source: "/opt/b/b.sh", Target: "/usr/local/bin/b", Hash: "2"},
	}}
	if _, err := d.Run(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	args := f.callsTo("run")[0]
	var volumes []string
	for i, a := range args {
		if a == "-v" && i+1 < len(args) {
			volumes = append(volumes, args[i+1])
		}
	}
	want := []string{
		"/home/u/proj:/home/u/proj:ro",
		"/home/u/.local/bin/a:/usr/local/bin/a:ro",
		"/opt/b/b.sh:/usr/local/bin/b:ro",
	}
	if !slices.Equal(volumes, want) {
		t.Errorf("volumes = %v, want %v", volumes, want)
	}
	if i, j := slices.Index(args, "--entrypoint"), slices.Index(args, want[2]); j < 0 || j > i {
		t.Errorf("mounts must come before the image: %v", args)
	}
}

func TestDockerRunRejectsMountSourcesWithColon(t *testing.T) {
	f := newFakeEngine()
	d := newTestDocker(f)
	spec := Spec{Command: "a", Image: "alpine", Mounts: []Mount{{Source: "/home/u/a:b/a", Target: "/usr/local/bin/a"}}}
	if _, err := d.Run(context.Background(), spec); err == nil || !strings.Contains(err.Error(), ":") {
		t.Fatalf("err = %v, want an error about ':'", err)
	}
	if len(f.callsTo("run")) != 0 {
		t.Error("docker run must not be called")
	}
}

func TestProvideKeepsMounts(t *testing.T) {
	f := newFakeEngine()
	f.run = availableRun(f, "jq")
	d := newTestDocker(f)
	env := alpineEnv(f)
	env.Mounts = []Mount{{Source: "/h/tool", Target: "/usr/local/bin/tool", Hash: "x"}}
	got, err := d.Provide(context.Background(), env, []string{"jq"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Mounts, env.Mounts) {
		t.Errorf("Mounts = %v, want %v", got.Mounts, env.Mounts)
	}
}

func TestRunMarksOutputCappedByTheOSExecutor(t *testing.T) {
	// A stand-in engine that writes more than MaxOutput to stdout.
	engine := filepath.Join(t.TempDir(), "docker")
	script := fmt.Sprintf("#!/bin/sh\nhead -c %d /dev/zero\n", MaxOutput+10)
	if err := os.WriteFile(engine, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	res, err := NewDocker(engine).Run(context.Background(), Spec{Image: "alpine", Command: "true"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Stdout) != MaxOutput || !res.Truncated {
		t.Fatalf("len(Stdout) = %d, Truncated = %v, want %d and true", len(res.Stdout), res.Truncated, MaxOutput)
	}
}
