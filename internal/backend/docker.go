package backend

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/emre-tiryaki/gostest/internal/distro"
)

// Executor runs an external program. A non-zero exit status is returned as
// exitCode with a nil error; err reports failures to run the program and
// the end of ctx.
type Executor interface {
	Exec(ctx context.Context, stdin io.Reader, name string, args ...string) (stdout, stderr []byte, exitCode int, err error)
}

// OSExecutor runs programs with os/exec.
type OSExecutor struct{}

// Exec implements Executor. It keeps one byte more than MaxOutput of each
// stream, so that the caller can tell that output was cut.
func (OSExecutor) Exec(ctx context.Context, stdin io.Reader, name string, args ...string) ([]byte, []byte, int, error) {
	res, err := runCapped(ctx, MaxOutput+1, 0, "", stdin, name, args...)
	if err != nil {
		return []byte(res.Stdout), []byte(res.Stderr), -1, err
	}
	return []byte(res.Stdout), []byte(res.Stderr), res.ExitCode, nil
}

// Docker runs commands in containers through the docker CLI. Podman is
// supported through its docker-compatible CLI.
type Docker struct {
	// Binary is the CLI to call, "docker" or "podman".
	Binary string
	// Exec runs Binary; replaceable in tests.
	Exec Executor
	// Pull makes Prepare pull every base image, once per run, even when it
	// exists locally, so that a stale :latest is refreshed.
	Pull bool

	mu sync.Mutex
	// owned lists, in the order they were first used, the images Cleanup
	// removes: base images this Docker pulled and every gostest image it
	// built or reused.
	owned []string
	// pulls holds, per image reference, the pull this Docker started, so
	// that each image is pulled once even when several distributions use it.
	pulls map[string]*pull
}

// pull is a pull of one image; err is set before done is closed.
type pull struct {
	done chan struct{}
	err  error
}

// NewDocker returns a Docker backend using binary ("docker" or "podman").
func NewDocker(binary string) *Docker {
	return &Docker{Binary: binary, Exec: OSExecutor{}}
}

// Name returns the name of the container engine CLI.
func (d *Docker) Name() string { return d.Binary }

const (
	inspectTimeout = 15 * time.Second
	removeTimeout  = 15 * time.Second
	probeTimeout   = time.Minute
)

// engineExitCodes are what docker/podman run return for their own errors.
// Commands can exit with them too.
var engineExitCodes = []int{125, 126, 127}

// Available reports whether the container engine can be reached.
func (d *Docker) Available(ctx context.Context) error {
	_, stderr, code, err := d.Exec.Exec(ctx, nil, d.Binary, "version")
	if err != nil {
		return fmt.Errorf("%s is not available: %w", d.Binary, err)
	}
	if code != 0 {
		return fmt.Errorf("%s is not available: %s", d.Binary, strings.TrimSpace(string(stderr)))
	}
	return nil
}

// Run executes spec inside a new container and removes it. The
// working directory is bind-mounted read-only, at the same path as on the
// host when that is safe (see MountPoint), and so are spec.Mounts. A
// container that did not start is an error, whatever the engine printed.
func (d *Docker) Run(ctx context.Context, spec Spec) (Result, error) {
	if strings.Contains(spec.Dir, ":") {
		return Result{}, fmt.Errorf("cannot mount %q: paths containing ':' are not supported", spec.Dir)
	}
	for _, m := range spec.Mounts {
		if strings.Contains(m.Source, ":") || strings.Contains(m.Target, ":") {
			return Result{}, fmt.Errorf("cannot mount %q at %q: paths containing ':' are not supported", m.Source, m.Target)
		}
	}
	name := "gostest-" + randomHex(8)
	args := []string{"run", "--init", "--name", name, "--pull=never"}
	if spec.Dir != "" {
		target := MountPoint(spec.Dir)
		args = append(args, "-v", spec.Dir+":"+target+":ro", "-w", target)
	}
	for _, m := range spec.Mounts {
		args = append(args, "-v", m.Source+":"+m.Target+":ro")
	}
	args = append(args, "--entrypoint", "/bin/sh", spec.Image, "-c", spec.Command)

	runCtx, cancel := withTimeout(ctx, spec.Timeout)
	defer cancel()
	// Not --rm: started needs the finished container. This also stops a
	// container whose CLI client was killed.
	defer d.remove(name)
	start := time.Now()
	stdout, stderr, code, err := d.Exec.Exec(runCtx, nil, d.Binary, args...)
	res := Result{Duration: time.Since(start)}
	var t1, t2 bool
	res.Stdout, t1 = truncate(stdout)
	res.Stderr, t2 = truncate(stderr)
	res.Truncated = t1 || t2

	if runCtx.Err() != nil {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		res.TimedOut = true
		res.ExitCode = ExitTimeout
		return res, nil
	}
	if err != nil {
		return res, fmt.Errorf("%s run: %w", d.Binary, err)
	}
	if slices.Contains(engineExitCodes, code) && !d.started(ctx, name) {
		return res, fmt.Errorf("%s run %s: container did not start (exit code %d): %s", d.Binary, spec.Image, code, strings.TrimSpace(res.Stderr))
	}
	res.ExitCode = code
	return res, nil
}

// FallbackMountPoint is where working directories that cannot be mounted
// in place are mounted inside containers.
const FallbackMountPoint = "/work"

// systemTrees are directories whose whole subtree belongs to the
// distribution; mounting anything there would replace part of the
// userland under test.
var systemTrees = []string{"/bin", "/boot", "/dev", "/etc", "/lib", "/lib32", "/lib64", "/libx32", "/proc", "/run", "/sbin", "/sys", "/usr", "/var"}

// systemRoots are directories that must not be shadowed as a whole,
// although their subdirectories are fine to mount.
var systemRoots = []string{"/", "/home", "/media", "/mnt", "/opt", "/root", "/srv", "/tmp"}

// MountPoint returns where the host directory dir is mounted inside
// containers: at the same path, so paths in the output match the host,
// unless that would shadow part of the distribution's filesystem.
func MountPoint(dir string) string {
	clean := filepath.Clean(dir)
	if slices.Contains(systemRoots, clean) {
		return FallbackMountPoint
	}
	for _, tree := range systemTrees {
		if clean == tree || strings.HasPrefix(clean, tree+"/") {
			return FallbackMountPoint
		}
	}
	return clean
}

// Cleanup removes the images this Docker pulled, built or reused from an
// earlier run (gostest/...); base images that were already there are kept.
// Images built on top of others are removed first. An image that no longer
// exists is not an error; other failures are collected and returned after
// trying every image. Containers need no cleanup: Run removes them.
func (d *Docker) Cleanup(ctx context.Context) error {
	d.mu.Lock()
	owned := d.owned
	d.owned = nil
	d.mu.Unlock()

	slices.Reverse(owned)
	_, err := d.removeImages(ctx, owned)
	return err
}

// builtImage matches the images derivedTag names. Podman lists local images
// as localhost/<name>.
var builtImage = regexp.MustCompile(`^(?:localhost/)?(gostest/[^/:]+:[0-9a-f]{12})$`)

// ClearImages removes every image gostest built, whichever run built it, and
// returns how many. Base images are kept, even those gostest pulled, since
// nothing tells them from images the user pulled. Failures are handled as
// in Cleanup.
func (d *Docker) ClearImages(ctx context.Context) (int, error) {
	stdout, stderr, code, err := d.Exec.Exec(ctx, nil, d.Binary, "image", "ls", "--format", "{{.Repository}}:{{.Tag}}")
	if err != nil {
		return 0, fmt.Errorf("%s image ls: %w", d.Binary, err)
	}
	if code != 0 {
		return 0, fmt.Errorf("%s image ls: %s", d.Binary, tail(string(stderr), 3))
	}
	// Both engines list the newest images first, so those built on top of
	// others come before them.
	var refs []string
	for line := range strings.Lines(string(stdout)) {
		if m := builtImage.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			refs = append(refs, m[1])
		}
	}
	return d.removeImages(ctx, refs)
}

// removeImages removes refs in order and returns how many it removed. An
// image that no longer exists is not an error; other failures are collected
// and returned after trying every image, unless ctx ends first.
func (d *Docker) removeImages(ctx context.Context, refs []string) (int, error) {
	removed := 0
	var errs []error
	for _, ref := range refs {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			break
		}
		_, stderr, code, err := d.Exec.Exec(ctx, nil, d.Binary, "image", "rm", ref)
		if err != nil {
			errs = append(errs, fmt.Errorf("removing %s: %w", ref, err))
			continue
		}
		if code == 0 {
			removed++
			continue
		}
		if _, exists, ierr := d.imageID(ctx, ref); ierr == nil && !exists {
			continue
		}
		errs = append(errs, fmt.Errorf("removing %s: %s", ref, tail(string(stderr), 3)))
	}
	return removed, errors.Join(errs...)
}

// own records ref for Cleanup.
func (d *Docker) own(ref string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !slices.Contains(d.owned, ref) {
		d.owned = append(d.owned, ref)
	}
}

// started reports whether the process of the container name ever ran. It is
// false when the engine did not create the container or cannot tell.
func (d *Docker) started(ctx context.Context, name string) bool {
	ctx, cancel := context.WithTimeout(ctx, inspectTimeout)
	defer cancel()
	stdout, _, code, err := d.Exec.Exec(ctx, nil, d.Binary, "container", "inspect", "--format", "{{.State.StartedAt}}", name)
	// Docker and podman format the time differently, but both print the
	// zero time, in year 1, for a container that never started.
	return err == nil && code == 0 && !strings.HasPrefix(string(stdout), "0001-")
}

// remove force-removes the container name and its anonymous volumes.
func (d *Docker) remove(name string) {
	ctx, cancel := context.WithTimeout(context.Background(), removeTimeout)
	defer cancel()
	_, _, _, _ = d.Exec.Exec(ctx, nil, d.Binary, "rm", "-f", "-v", name)
}

func truncate(b []byte) (string, bool) {
	if len(b) > MaxOutput {
		return string(b[:MaxOutput]), true
	}
	return string(b), false
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Prepare makes sure the image for dist exists locally, pulling it when
// needed or, with Pull, once per Docker to refresh it. For a WSL or macOS
// distribution it then adds the simulated layer (see simulation) and, when pkgs is not
// empty, builds a derived image with the packages installed by the distribution's package manager. Derived images
// are tagged by a hash of the base image ID and the install script, so they
// are reused until either changes; rebuild forces a fresh build of the
// packages. Finally the image is probed for its /bin/sh, without which no
// command can run.
func (d *Docker) Prepare(ctx context.Context, dist distro.Distro, pkgs []string, rebuild bool) (Environment, error) {
	var script string
	var err error
	if !dist.MacOS {
		script, err = distro.InstallScript(dist.PackageManager, pkgs)
	} else if len(pkgs) > 0 {
		err = errors.New("packages cannot be installed in the simulated macOS")
	}
	if err != nil {
		return Environment{}, fmt.Errorf("%s: %w", dist.Name, err)
	}
	baseID, err := d.ensureImage(ctx, dist.Image)
	if err != nil {
		return Environment{}, err
	}
	env := Environment{Distro: dist, Image: dist.Image, ImageID: baseID, Packages: slices.Clone(pkgs)}

	if steps, files, what := simulation(dist); files != nil {
		version, err := layerVersion(steps, files)
		if err != nil {
			return Environment{}, fmt.Errorf("%s: %w", dist.Name, err)
		}
		// Not rebuilt for rebuild: the tag covers all that goes into the layer, and
		// a new ID would change the tags of the images built on it, leaving
		// the old ones behind. Nothing is built on macOS, whose layer
		// downloads Darling, so Pull refreshes it like a base image.
		tag := derivedTag(dist, baseID, version)
		id, err := d.derive(ctx, dist, env.Image, tag, steps, []string{what}, dist.MacOS && d.Pull)
		if err != nil {
			return Environment{}, err
		}
		env.Image, env.ImageID = tag, id
	}
	if script != "" {
		tag := derivedTag(dist, env.ImageID, script)
		id, err := d.derive(ctx, dist, env.Image, tag, "RUN "+script, pkgs, rebuild)
		if err != nil {
			return Environment{}, err
		}
		env.Image, env.ImageID = tag, id
	}
	if env.Shell, err = d.probe(ctx, env.Image); err != nil {
		return Environment{}, fmt.Errorf("%s: %w", dist.Name, err)
	}
	if dist.MacOS {
		// There, /bin/sh is not a link to bash.
		env.Shell = "bash 3.2"
	}
	return env, nil
}

// simulation returns the layer that makes dist's image look like another
// system: its Dockerfile instructions, their build context and what it is, for
// messages. files is nil when dist needs none.
func simulation(dist distro.Distro) (steps string, files fs.FS, what string) {
	switch {
	case dist.WSL:
		return wslSteps, wslContext(), "the WSL simulation"
	case dist.MacOS:
		return macosSteps(os.Getuid()), macosContext(), "the macOS simulation"
	}
	return "", nil, ""
}

// Labels of the images Provide builds: the ID of the environment image
// they were provided for, and the sorted, space separated commands they
// tried to install on it.
const (
	LabelBase     = "io.gostest.base"
	LabelCommands = "io.gostest.commands"
)

// Provide builds, on top of env, an image in which the distribution's
// package manager tried to install a package providing each of cmds, and
// returns the environment of that image. Its Provided field adds the
// commands of cmds that are available there; a command no package
// provides is left out rather than reported as an error. Like the images
// of Prepare, the image is reused until env or the set of cmds changes,
// whatever their order. When it does not exist yet, it is built on the
// earlier image of env whose commands are the largest subset of cmds, so
// that only the new commands are installed. rebuild forces a fresh build
// of every command on env.
func (d *Docker) Provide(ctx context.Context, env Environment, cmds []string, rebuild bool) (Environment, error) {
	var asked []string
	for _, c := range cmds {
		if !slices.Contains(asked, c) {
			asked = append(asked, c)
		}
	}
	set := slices.Sorted(slices.Values(asked))
	script, err := distro.ProvideScript(env.Distro.PackageManager, set)
	if err != nil {
		return Environment{}, fmt.Errorf("%s: %w", env.Distro.Name, err)
	}
	if script == "" {
		return env, nil
	}
	tag := derivedTag(env.Distro, env.ImageID, script)
	d.own(tag)
	id, ok, err := d.imageID(ctx, tag)
	if err != nil {
		return Environment{}, err
	}
	if !ok || rebuild {
		from, todo := env.Image, script
		if !rebuild {
			if base, have := d.closestProvided(ctx, env, set); base != "" {
				d.own(base)
				missing := slices.DeleteFunc(slices.Clone(set), func(c string) bool { return slices.Contains(have, c) })
				if todo, err = distro.ProvideScript(env.Distro.PackageManager, missing); err != nil {
					return Environment{}, fmt.Errorf("%s: %w", env.Distro.Name, err)
				}
				from = base
			}
		}
		labels := []string{LabelBase + "=" + env.ImageID, LabelCommands + `="` + strings.Join(set, " ") + `"`}
		if id, err = d.buildImage(ctx, env.Distro, from, tag, "RUN "+todo, asked, labels, rebuild); err != nil {
			return Environment{}, err
		}
	}
	found, err := d.available(ctx, tag, asked)
	if err != nil {
		return Environment{}, fmt.Errorf("%s: checking installed commands: %w", env.Distro.Name, err)
	}
	out := env
	out.Image, out.ImageID = tag, id
	out.Packages = slices.Clone(env.Packages)
	out.Mounts = slices.Clone(env.Mounts)
	out.Provided = append(slices.Clone(env.Provided), found...)
	return out, nil
}

// closestProvided returns, among the images Provide built for the image
// of env, the one whose commands are the largest strict subset of set
// (sorted), with those commands; it returns "" when there is none. Errors
// only mean that nothing is reused.
func (d *Docker) closestProvided(ctx context.Context, env Environment, set []string) (string, []string) {
	stdout, _, code, err := d.Exec.Exec(ctx, nil, d.Binary, "images", "--filter", "label="+LabelBase+"="+env.ImageID, "--format", "{{.Repository}}:{{.Tag}}")
	if err != nil || code != 0 {
		return "", nil
	}
	var best string
	var bestCmds []string
	for ref := range strings.SplitSeq(string(stdout), "\n") {
		// Podman lists local images as localhost/<name>.
		ref = strings.TrimPrefix(strings.TrimSpace(ref), "localhost/")
		if !strings.HasPrefix(ref, "gostest/") || strings.Contains(ref, "<none>") {
			continue
		}
		out, _, code, err := d.Exec.Exec(ctx, nil, d.Binary, "image", "inspect", "--format", `{{index .Config.Labels "`+LabelCommands+`"}}`, ref)
		if err != nil || code != 0 {
			continue
		}
		have := strings.Fields(string(out))
		if len(have) == 0 || len(have) >= len(set) || len(have) <= len(bestCmds) {
			continue
		}
		// An image built with another version of the script may lack
		// commands this one can install; its tag differs.
		script, err := distro.ProvideScript(env.Distro.PackageManager, have)
		if err != nil || ref != derivedTag(env.Distro, env.ImageID, script) {
			continue
		}
		if !slices.ContainsFunc(have, func(c string) bool { return !slices.Contains(set, c) }) {
			best, bestCmds = ref, have
		}
	}
	return best, bestCmds
}

// available returns the commands of cmds that image can run, in the
// order of cmds.
func (d *Docker) available(ctx context.Context, image string, cmds []string) ([]string, error) {
	quoted := make([]string, len(cmds))
	for i, c := range cmds {
		quoted[i] = "'" + c + "'"
	}
	check := "for c in " + strings.Join(quoted, " ") + `; do command -v "$c" >/dev/null 2>&1 && echo "$c"; done; true`
	res, err := d.Run(ctx, Spec{Image: image, Command: check, Timeout: probeTimeout})
	if err != nil {
		return nil, err
	}
	if res.TimedOut || res.ExitCode != 0 {
		return nil, fmt.Errorf("exit code %d: %s", res.ExitCode, tail(res.Stderr, 5))
	}
	var lines []string
	for l := range strings.SplitSeq(res.Stdout, "\n") {
		lines = append(lines, strings.TrimSpace(l))
	}
	var found []string
	for _, c := range cmds {
		if slices.Contains(lines, c) && !slices.Contains(found, c) {
			found = append(found, c)
		}
	}
	return found, nil
}

// derive returns the ID of tag, building it from the image from with the
// Dockerfile instructions steps when it does not exist yet or rebuild is set.
func (d *Docker) derive(ctx context.Context, dist distro.Distro, from, tag, steps string, what []string, rebuild bool) (string, error) {
	d.own(tag)
	id, ok, err := d.imageID(ctx, tag)
	if err != nil {
		return "", err
	}
	if ok && !rebuild {
		return id, nil
	}
	return d.buildImage(ctx, dist, from, tag, steps, what, nil, rebuild)
}

// buildImage builds tag with build and returns its ID. With noCache it removes
// the image that had the tag before, unless it has another one.
func (d *Docker) buildImage(ctx context.Context, dist distro.Distro, from, tag, steps string, what, labels []string, noCache bool) (string, error) {
	var old string
	if noCache {
		old, _ = d.inspectImage(ctx, tag)
	}
	if err := d.build(ctx, dist, from, tag, steps, what, labels, noCache); err != nil {
		return "", err
	}
	id, ok, err := d.imageID(ctx, tag)
	if err != nil {
		return "", err
	} else if !ok {
		return "", fmt.Errorf("%s: built image %s not found", dist.Name, tag)
	}
	if old != "" && old != id {
		d.removeUntagged(ctx, old)
	}
	return id, nil
}

// removeUntagged removes the image id if it has no tag. It is best effort: the
// engine may have removed the image already, or a container may still use it.
func (d *Docker) removeUntagged(ctx context.Context, id string) {
	// Removing by ID would also remove an image with a single tag.
	stdout, _, code, err := d.Exec.Exec(ctx, nil, d.Binary, "image", "inspect", "--format", "{{len .RepoTags}}", id)
	if err == nil && code == 0 && strings.TrimSpace(string(stdout)) == "0" {
		_, _, _, _ = d.Exec.Exec(ctx, nil, d.Binary, "image", "rm", id)
	}
}

func derivedTag(dist distro.Distro, baseID, script string) string {
	sum := sha256.Sum256([]byte(baseID + "\n" + script))
	// Repository names must be lowercase, but image tags such as "Jammy" are not.
	return "gostest/" + strings.ToLower(strings.ReplaceAll(dist.Name, ":", "-")) + ":" + hex.EncodeToString(sum[:])[:12]
}

// imageID returns the ID of a local image and whether it exists. inspect
// fails alike for a missing image and for an engine error, so a failure only
// means missing when the engine also lists no such image.
func (d *Docker) imageID(ctx context.Context, ref string) (string, bool, error) {
	id, inspectErr := d.inspectImage(ctx, ref)
	if inspectErr == nil {
		return id, true, nil
	}
	if ctx.Err() != nil {
		return "", false, inspectErr
	}
	// shortcut: docker lists nothing for name@digest, so for those only an
	// engine that does not answer is noticed; compare digests if it matters.
	listed := ref
	if !strings.Contains(path.Base(ref), ":") {
		listed += ":latest" // a bare name would list every tag
	}
	stdout, stderr, code, err := d.Exec.Exec(ctx, nil, d.Binary, "image", "ls", "--quiet", listed)
	if err != nil {
		return "", false, fmt.Errorf("%s image ls %s: %w", d.Binary, listed, err)
	}
	if code != 0 {
		return "", false, fmt.Errorf("%s image ls %s: %s", d.Binary, listed, tail(string(stderr), 3))
	}
	if strings.TrimSpace(string(stdout)) == "" {
		return "", false, nil
	}
	// Another target may have pulled it since the first inspect.
	id, err = d.inspectImage(ctx, ref)
	return id, err == nil, err
}

func (d *Docker) inspectImage(ctx context.Context, ref string) (string, error) {
	stdout, stderr, code, err := d.Exec.Exec(ctx, nil, d.Binary, "image", "inspect", "--format", "{{.Id}}", ref)
	if err != nil {
		return "", fmt.Errorf("%s image inspect %s: %w", d.Binary, ref, err)
	}
	if code != 0 {
		return "", fmt.Errorf("%s image inspect %s: %s", d.Binary, ref, tail(string(stderr), 3))
	}
	return strings.TrimSpace(string(stdout)), nil
}

// ensureImage returns the ID of the local image ref, pulling it when it is
// missing or, with Pull, once per Docker even when it exists. Only images
// that were missing are recorded for Cleanup.
func (d *Docker) ensureImage(ctx context.Context, ref string) (string, error) {
	id, ok, err := d.imageID(ctx, ref)
	if err != nil || (ok && !d.Pull) {
		return id, err
	}
	if !ok {
		// Owned before pulling, so an interrupted pull is cleaned up too.
		d.own(ref)
	}
	if err := d.pullOnce(ctx, ref); err != nil {
		return "", err
	}
	id, ok, err = d.imageID(ctx, ref)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("image %s not found after pulling it", ref)
	}
	return id, nil
}

// pullOnce pulls ref, or waits for the pull of ref already started, and
// returns its error. Waiting ends early when ctx does.
func (d *Docker) pullOnce(ctx context.Context, ref string) error {
	d.mu.Lock()
	p, started := d.pulls[ref]
	if !started {
		p = &pull{done: make(chan struct{})}
		if d.pulls == nil {
			d.pulls = map[string]*pull{}
		}
		d.pulls[ref] = p
	}
	d.mu.Unlock()

	if !started {
		p.err = d.pullImage(ctx, ref)
		close(p.done)
		return p.err
	}
	select {
	case <-p.done:
		return p.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (d *Docker) pullImage(ctx context.Context, ref string) error {
	stdout, stderr, code, err := d.Exec.Exec(ctx, nil, d.Binary, "pull", "--quiet", ref)
	if err != nil {
		return fmt.Errorf("pulling %s: %w", ref, err)
	}
	if code != 0 {
		return fmt.Errorf("pulling %s failed: %s", ref, tail(string(stderr)+string(stdout), 10))
	}
	return nil
}

// build builds tag from the image from with the Dockerfile instructions
// steps, which install what (packages or commands, for messages), and sets labels (key=value).
func (d *Docker) build(ctx context.Context, dist distro.Distro, from, tag, steps string, what, labels []string, noCache bool) error {
	dir, err := os.MkdirTemp("", "gostest-build-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if _, files, _ := simulation(dist); files != nil {
		if err := os.CopyFS(dir, files); err != nil {
			return fmt.Errorf("%s: %w", dist.Name, err)
		}
	}

	dockerfile := "FROM " + from + "\n" +
		"LABEL io.gostest.distro=" + dist.Name + "\n"
	for _, l := range labels {
		dockerfile += "LABEL " + l + "\n"
	}
	dockerfile += steps + "\n"
	args := []string{"build", "-t", tag, "-f", "-"}
	if noCache {
		args = append(args, "--no-cache")
	}
	args = append(args, dir)
	stdout, stderr, code, err := d.Exec.Exec(ctx, strings.NewReader(dockerfile), d.Binary, args...)
	if err != nil {
		return fmt.Errorf("%s: installing %s: %w", dist.Name, strings.Join(what, " "), err)
	}
	if code != 0 {
		return fmt.Errorf("%s: installing %s failed:\n%s", dist.Name, strings.Join(what, " "), tail(string(stdout)+string(stderr), 20))
	}
	return nil
}

// probe reports the image's /bin/sh, or "unknown" when it runs but cannot
// be identified. A shell that does not run is an error.
func (d *Docker) probe(ctx context.Context, image string) (string, error) {
	res, err := d.Run(ctx, Spec{Image: image, Command: ProbeCommand, Timeout: probeTimeout})
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("/bin/sh does not work in %s (exit code %d): %s", image, res.ExitCode, tail(res.Stderr, 3))
	}
	return ShellName(res.Stdout), nil
}

// tail returns the last n non-empty lines of s.
func tail(s string, n int) string {
	var lines []string
	for l := range strings.SplitSeq(s, "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
