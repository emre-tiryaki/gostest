<p align="center">
  <img src="assets/hermit_crab_logo.png" alt="gostest mascot: a hermit crab in sunglasses, wearing a terminal as its shell" width="220">
</p>

<h1 align="center">gostest</h1>

<p align="center">
  <strong>Test how shell commands and scripts behave across Linux distributions with a single command — and see <em>why</em> they fail when they do.</strong>
</p>

<p align="center">
  <a href="https://github.com/emre-tiryaki/gostest/actions/workflows/ci.yml"><img src="https://github.com/emre-tiryaki/gostest/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/emre-tiryaki/gostest" alt="Go version"></a>
  <img src="https://img.shields.io/badge/platform-linux-informational" alt="Platform: Linux">
  <img src="https://img.shields.io/badge/runs%20on-docker%20%7C%20podman-blue" alt="Runs on Docker or Podman">
</p>

<p align="center">
  <a href="#installation">Installation</a> ·
  <a href="#usage">Usage</a> ·
  <a href="#flags">Flags</a> ·
  <a href="#configuration">Configuration</a> ·
  <a href="#what-gets-explained">What gets explained</a> ·
  <a href="#development">Development</a> ·
  <a href="CONTRIBUTING.md">Contributing</a>
</p>

> [!NOTE]
> Like its hermit crab mascot, gostest moves your command from shell to shell — `bash`, `dash`, `busybox ash` — and tells you which one it does not fit in.

## The problem

When building a portable shell tool, the most common sentence you hear is: *"It works on your machine, but it doesn't work on distro X."*

The cause is rarely the logic of the code. It is the environment differences between distributions:

- `/bin/sh` may be a different shell: `dash` on Debian/Ubuntu, `bash` on Arch, `busybox ash` on Alpine
- Core tools have different implementations: GNU `grep`/`sed` and BusyBox support different flags
- Package names, versions and availability differ
- File paths and directory layouts differ

Today, a developer tests this by setting up a virtual machine per distribution, or by waiting for someone to say "it doesn't work here". Both are slow, and neither shows **why** it doesn't work.

## The solution

`gostest` runs the given command on your own system and, **in parallel**, inside isolated environments of the selected Linux distributions. It then **compares** every result with your system and reports the differences.

```bash
gostest "ani-cli -S 1 -e 1 'Vinland Saga'"
```

```mermaid
flowchart TB
    U(["Developer"]) --> C["gostest 'command'"]
    C --> R["Reference: your system"]
    C --> UB["Ubuntu environment"] & F["Fedora environment"] & G["Gentoo environment"]
    R & UB & F & G --> K["Comparator"]
    K --> O["Report: works / doesn't work per distro + why"]
    O --> U
```

## Why "just running it" is not enough

Running a command in a few containers and looking at the exit code is misleading. The following script works correctly in bash:

```sh
name="ani-cli"
if [[ $name == ani* ]]; then echo "matched"; fi
```

| Environment | Output | Exit code |
|---|---|---|
| bash | `matched` | 0 |
| dash | `[[: not found` | **0** |

The script is broken under dash, yet the exit code is still 0. A tool that only checks exit codes calls both environments "successful". That is why `gostest` compares stdout, stderr **and** the exit code against the reference run.

## Workflow

1. The user provides a command: `gostest "command"`
2. The target distribution list is resolved (default list or configuration)
3. Required images are pulled and dependencies are installed with each distribution's own package manager (the result is cached)
4. The command is run on the user's own system. This run is the **reference**.
5. A container per distribution is started in parallel with goroutines (with a concurrency limit and a timeout)
6. The stdout, stderr and exit code of every environment are collected
7. The results are compared with the reference
8. Commands that are missing in a distribution but work on your system are installed automatically, and the command runs again there
9. PASS/FAIL and the differences are reported per distribution

## Use cases

- **Open source contributions:** check that a change doesn't break other distributions before sending a PR
- **Debugging:** reproduce an "it doesn't work on distro X" issue without installing that distribution
- **CI integration:** run the same tool in a CI environment such as GitHub Actions with the Docker backend

## Technical design

- **Language:** Go. It produces a single binary, and goroutines are a natural fit for parallel execution.
- **Isolation:** Docker/Podman containers. Containers share the host kernel, but their userland (shell, core tools, packages) really belongs to the given distribution — and that is the layer where most shell-script portability problems appear.
- **Backend abstraction:** the execution layer sits behind an interface. System container / VM backends such as Incus can be added later for scenarios that need systemd or a kernel.
- **Cache:** results are reused when nothing has changed. `--no-cache` re-runs everything.

## Scope and limits

- Only **Linux distributions** are targeted. macOS and Windows cannot be tested with containers; WSL2 and macOS are simulated ([WSL](#simulated-wsl), [macOS](#simulated-macos)).
- Actually opening GUI applications (e.g. video players), systemd/journald and kernel-dependent behaviour cannot be tested with the default Docker backend.
- The result of network-dependent commands may change with the current state of external services. This can cause result differences unrelated to environment differences.

## Installation

Requirements: Linux, Go 1.27+ to build, and Docker or Podman to run.

```bash
go install github.com/emre-tiryaki/gostest@latest
# or, from a checkout
make build        # produces ./gostest
```

## Usage

```bash
gostest [flags] [--] command [args...]
```

The command runs with `/bin/sh -c` on your machine (the reference) and in
every selected distribution. The working directory is mounted read-only into
the containers at the same path, so local scripts can be tested directly:

```bash
gostest ./install.sh                              # default distros
gostest -d alpine,ubuntu:22.04,fedora ./install.sh
gostest -p curl -p alpine=bash 'curl --version | head -1'
gostest --format json 'my-tool --version' > report.json
```

Example report:

```text
$ ./check.sh
reference: host, /bin/sh = bash, exit 0, 20ms

FAIL   alpine     /bin/sh = busybox ash  exit 2  268ms
       why:
         • `grep` here is the BusyBox implementation and does not support option `-P`
         • exit code 2, reference exited 0 (2 usually means a usage error or a misused shell builtin)
         • stdout differs from the reference
PASS   archlinux  /bin/sh = bash         exit 0  254ms
FAIL   debian     /bin/sh = dash         exit 0  296ms
       why:
         • `[[` is not available (here /bin/sh is dash, on the host it is bash): it is a bash/ksh feature, use [ ... ] or case instead
         • errors were printed but /bin/sh kept going and returned exit code 0 like the reference: checking the exit code alone would call this run a success
         • stdout differs from the reference
       stdout:
         - matched
           grep-ok
       stderr:
         + ./check.sh: 3: [[: not found
PASS   fedora     /bin/sh = bash         exit 0  400ms

2 passed, 2 failed, 0 errors
```

### Flags

| Flag | Description |
|---|---|
| `-d, --distros LIST` | Comma separated distributions. Default: `alpine,archlinux,debian,fedora,ubuntu`. Any distro except `macos` accepts a tag: `ubuntu:22.04`. |
| `-p, --pkg SPEC` | Packages to install: `curl` (everywhere) or `alpine=bash` (one distro). Repeatable, comma separated. |
| `-j, --concurrency N` | Distributions processed at once. Default: number of CPUs. |
| `-t, --timeout DURATION` | Timeout of every run, `0` disables it. Default: `2m`. A run that times out like the reference passes with a note, since only the output before the timeout is compared. |
| `--ignore-stderr` | Compare only stdout and exit codes. |
| `--strict-order` | Fail when output has the same lines in a different order (by default this passes with a note). |
| `--engine NAME` | `docker` or `podman`. Default: auto-detect: the first of `docker` and `podman` that runs, with a warning when Docker is installed but not available and Podman is used instead (the engines keep separate images, so they may be pulled again). A named engine is never replaced. |
| `--workdir DIR` | Working directory mounted into the containers. Default: current directory. |
| `--config FILE` | Configuration file. Default: nearest `.gostest.json`. |
| `--no-cache` | Ignore cached results and rebuild images. |
| `--pull` | Pull every base image again before testing, even when it exists locally (see below). |
| `--no-auto-install` | Do not mount host tools or install missing commands automatically (see below); test the images as they are. |
| `--cleanup` | When the run ends, remove the images it pulled or built (see below). |
| `--clear-cache` | Remove cached results. |
| `--clear-images` | Remove every image gostest ever built (see below). Without a command, nothing is run. |
| `--save-deps` | Do not run anything: scan the command for the commands it needs and add them to `dependencies` in the configuration file, creating it when missing (see below). |
| `--format FORMAT` | `text` or `json`. |
| `--color WHEN` | `auto`, `always` or `never`. `NO_COLOR` is honoured. |
| `--context N` | Unchanged lines shown around each change. Default: `3`. |
| `-v, --verbose` | Show the full output of every run. |
| `-q, --quiet` | Do not show progress (on a terminal it is one line per distro with a `[done/total]` counter at the bottom). |
| `--list` | List the known distributions. |

Exit codes: `0` everything matches, `1` at least one distribution differs or
could not run, `2` invalid usage or configuration, `3` the reference or the
container engine could not run, `130` interrupted.

### Distributions

| Name | Image | Package manager | Default |
|---|---|---|---|
| alpine | `alpine:latest` | apk | ✓ |
| archlinux (`arch`) | `archlinux:latest` | pacman | ✓ |
| debian | `debian:latest` | apt | ✓ |
| fedora | `fedora:latest` | dnf | ✓ |
| ubuntu | `ubuntu:latest` | apt | ✓ |
| almalinux | `almalinux:latest` | dnf | |
| gentoo | `gentoo/stage3:latest` | emerge | |
| macos | `ubuntu:26.04` + [simulated macOS](#simulated-macos) | none | |
| wsl | `ubuntu:latest` + [simulated WSL2](#simulated-wsl) | apt | |
| opensuse (`suse`) | `opensuse/tumbleweed:latest` | zypper | |

### Simulated WSL

`gostest -d wsl ./install.sh` tests a script against what makes WSL2
different from the Ubuntu it is based on (`wsl:22.04` selects the release):

- `uname -r` and `uname -a` report a WSL2 kernel release, and
  `WSL_DISTRO_NAME` and `WSL_INTEROP` are set, so scripts that detect WSL take
  that path;
- Windows directories are at the end of `PATH`, one of them with a space
  (`/mnt/c/Program Files/...`), which breaks scripts that do not quote `$PATH`;
- `wslpath` translates paths (`C:\Users` ↔ `/mnt/c/Users`);
- `cmd.exe`, `powershell.exe` and `explorer.exe` exist but print an error and
  exit 1, because Windows programs cannot run in a container.

It is a container, not WSL. These still show the host's kernel, so scripts
that detect WSL through them do **not** see it: `/proc/version`,
`/proc/sys/kernel/osrelease`, `/usr/bin/uname` called by its full path, and
programs that ask the kernel directly (Python's `platform.release()`). The
commands run as root, without systemd, and `/mnt/c` is an ordinary directory:
the permissions and CRLF line endings of Windows drives are not reproduced.

A custom distribution based on Ubuntu or Debian gets the same treatment with
`"wsl": true`. Its image must run as root, like the built-in ones.

### Simulated macOS

`gostest -d macos ./install.sh` tests a script against the shell and the tools
of macOS. They run in [Darling][darling], which runs macOS programs on Linux
without a virtual machine:

- `uname` prints `Darwin` and `sw_vers` macOS 26, so scripts take that path;
- `/bin/sh` and `/bin/bash` are bash 3.2: no `declare -A`, `mapfile`,
  `${x,,}` or `&>>`;
- `sed`, `date`, `stat`, `find` and others are the BSD ones: `sed -i` needs a
  suffix, `date -d`, `stat -c` and `grep -P` do not exist;
- commands macOS does not ship, such as `timeout`, `setsid`, `ldd` and `tac`,
  are missing, `/tmp` is a link to `/private/tmp`, and file names outside the
  working directory ignore case.

Missing commands are reported, never installed or mounted from the host, as
that would hide a real difference. Packages for every distribution (`-p curl`)
are not installed in it, and `-p macos=...` is an error.

The first run downloads the newest nightly build of Darling (about 300 MB) and
builds an image of about 4.7 GB, which takes a few minutes. Later runs reuse it;
`--pull` builds one with the then newest build. Nightly builds are
[untested snapshots][darling-install] that are deleted after 7 days, so gostest
cannot pin a version; on a different day you may get different behaviour.

A new image replaces the old one only if Ubuntu and gostest's own macOS files
are unchanged. Otherwise the old one stays, even with `--cleanup`: list them
with `docker images gostest/macos` and remove old ones with
`docker rmi gostest/macos:<tag>`, or remove all images gostest built with
`gostest --clear-images`.

It is a simulation, not a Mac. Known differences:

- `/proc` exists, and a few commands that macOS ships are missing, for example
  `jq`, `pgrep`, `osascript` and `dscl`;
- `nohup` always fails with `can't detach from console`;
- `grep` is GNU grep 2.5.1 made to refuse `-P`; other differences from the
  [BSD grep of macOS][apple-text-cmds] remain;
- in the working directory, file names are case-sensitive as on the host, and
  `pwd -P` starts with `/Volumes/SystemRoot`;
- commands run as your user ID, or as user 1000 if you are root. As root or
  with rootless Podman, files that only you can read are not readable in it.

Running real macOS in a virtual machine is not an option on other computers:
its [license][apple-sla] only allows that on Apple hardware.

Sources: [Darling][darling], its [installation][darling-install] and
[container][darling-docker] notes, and Apple's published
[`text_cmds`][apple-text-cmds], [`shell_cmds`][apple-shell-cmds],
[`file_cmds`][apple-file-cmds] and [`bash`][apple-bash]. gostest does not
distribute Darling (GPL-3.0); it is downloaded from the project when the image
is built.

[darling]: https://github.com/darlinghq/darling
[darling-install]: https://docs.darlinghq.org/build-instructions.html
[darling-docker]: https://github.com/darlinghq/darling/blob/master/ci/DOCKERHUB.md
[apple-text-cmds]: https://github.com/apple-oss-distributions/text_cmds
[apple-shell-cmds]: https://github.com/apple-oss-distributions/shell_cmds
[apple-file-cmds]: https://github.com/apple-oss-distributions/file_cmds
[apple-bash]: https://github.com/apple-oss-distributions/bash
[apple-sla]: https://www.apple.com/legal/sla/

### Configuration

A `.gostest.json` in the working directory or any parent directory sets
project defaults. Command line flags take precedence. Files owned by another
user (except root) are skipped; name one with `--config` to use it anyway.

```json
{
  "distros": ["alpine", "ubuntu:22.04", "fedora", "void"],
  "custom_distros": [
    {"name": "void", "image": "ghcr.io/void-linux/void-musl:latest", "package_manager": "apk"}
  ],
  "packages": ["curl", "alpine=bash", "fedora=which"],
  "concurrency": 4,
  "timeout": "90s",
  "engine": "docker",
  "ignore_stderr": false,
  "strict_order": false,
  "no_auto_install": false,
  "cleanup": false,
  "dependencies": ["bash", "jq"]
}
```

### Missing commands

Base images are minimal, so a command that works on your machine (`jq`,
`curl`, `git` …) is often simply not installed in a container. By default
gostest installs it for you: when a distribution reports a command as not
found while the reference run did not, gostest builds an image on top of the
distribution's one in which its package manager installs a package providing
that command, then runs your command there again. Up to three rounds are
made, because an installed tool may need further commands. The report notes
what was installed:

```text
PASS   alpine     /bin/sh = busybox ash  exit 0  230ms
       note: installed automatically because they were missing here: `jq`
```

How a package is found depends on the package manager: Alpine and the
dnf/zypper distributions look up the package that provides the command
(`apk add cmd:jq`, `dnf install /usr/bin/jq`), and zypper then falls back to the
package with the same name; apt, pacman and emerge try only the package with the
same name as the command. When several Gentoo categories share the name, the
ones that ship programs win (`app-misc/jq` over `dev-python/jq`). When no
package is found the
outcome says so and suggests `--pkg distro=<package>`, which is also the way
to install a package whose name differs from the command.

Shell keywords such as `[[`, paths and commands that are missing on the host
as well are never installed. The derived images are cached like the ones of
`--pkg`, keyed by the set of commands whatever their order; when the set grows
(a new dependency, say), the new image is built on the largest cached one whose
commands it includes, so only the new commands are installed.

#### Dependencies found before running

Waiting for "not found" errors has blind spots: a script stops at its first
missing command, branches that did not run report nothing, and checks such
as `command -v jq || echo "no jq"` print no error at all. So before the first
run gostest also reads the command without running it and collects the
commands it would run:

- command words after `;`, `|`, `&&`, `||`, `then`, `do` …, including those
  in `$(...)`, backticks, `<(...)`, heredocs and `sh -c '...'`;
- the commands run by `env`, `sudo`, `nice`, `timeout`, `xargs`,
  `find -exec` and similar wrappers;
- the arguments of `command -v`, `type`, `hash` and `which`;
- for scripts run by path (`./install.sh`), given to a shell
  (`bash build.sh`) or sourced (`. ./lib.sh`): the interpreter in their
  shebang line and, recursively, the commands in them. Relative paths are
  resolved against the working directory, as the shell does.

Builtins, functions and aliases the scripts define, and names only known at
run time (`$CC`, `"$(which cc)"`), are left out. The commands your machine
has are then looked up in every distribution with one `command -v` probe
(cached per image), and the missing ones are mounted or installed as above
in a single round, before the command runs for the first time. Whatever the
scan misses is still found through the error messages afterwards.

To keep that list in the project, where it can be reviewed and completed by
hand (for commands the scan cannot see, such as `$TOOL`), use `--save-deps`.
It runs nothing and needs no container engine:

```text
$ gostest --save-deps ./install.sh
gostest: created /home/me/project/.gostest.json with 3 dependencies: bash, curl, tar
$ gostest --save-deps
gostest: /home/me/project/.gostest.json is up to date
```

The commands are added to `"dependencies"` in the `--config` file, the nearest
`.gostest.json`, or a new one in the working directory; commands already
listed and the other settings are kept. Without a command it only creates
the file (`{"dependencies": []}`). Every test run installs the configured
dependencies first, together with the ones it scans, again keeping only those
your machine has.

#### Host tools

Before installing anything, gostest checks whether the missing command is a
tool on your machine that can run anywhere: a script (a text file starting
with `#!`) or a statically linked binary. If so, that file (with symlinks
followed) is mounted read-only at `/usr/local/bin/<command>` and the command
runs again. Every distribution then runs **your** version of the tool, and
only the environment around it (shell, core tools, versions) differs:

```text
$ gostest 'ani-cli -V'
FAIL   alpine     /bin/sh = busybox ash  exit 1  374ms
       note: mounted from the host because they were missing here: `ani-cli`
       ...
         + Program curl not found
```

Host tools are tried first because a packaged version would make the
comparison with your machine meaningless. If the script's interpreter is
missing (`#!/bin/bash` or `#!/usr/bin/env bash` on Alpine), it is installed
in the next round as described above. Dynamically linked binaries are never mounted: they are
built against your machine's libc and libraries, so they would fail on musl
(Alpine) and give misleading results elsewhere; they go through the package
manager instead. Editing a mounted file invalidates the cached results that
used it.

Limits: only the file itself is mounted, so a script that sources files next
to it, or loads them from a `lib/` directory, fails in the containers. The
dependencies the tool checks for itself (such as `Program curl not found`)
are not installed automatically; add them with `--pkg`. A host path
containing `:` cannot be mounted. Scripts your distribution ships as part of
a package (e.g. `zgrep`) are also mounted when a target lacks them.

To test the images exactly as they are, pass `--no-auto-install` or set
`"no_auto_install": true`; this disables mounting host tools as well.

### Refreshing base images

A base image is pulled only when it is missing, so a `debian:latest` pulled
months ago keeps being tested. `--pull` pulls each selected base image once
before preparing it. When the image changed, its ID changes too, so cached
results and the images built on it (`--pkg`, automatic installation) are
replaced without further work. If the pull fails, that distribution is
reported as an error even when an older copy exists locally. `--no-cache`
does not refresh base images.

### Cleaning up

Containers are always removed as soon as their command finishes or times
out (only killing gostest itself, as with `kill -9`, can leave one behind,
named `gostest-...`). The images stay, so the next run starts fast. With `--cleanup` (or
`"cleanup": true`), gostest removes them when the run ends, even after
Ctrl-C: every `gostest/...` image it built or reused (from `--pkg` and
automatic installation) and every base image it had to pull. Base images
that were already on your machine are kept, also when `--pull` refreshed
them. If an image cannot be removed,
for example because another container uses it, gostest prints a warning and
the exit code does not change.

`--cleanup` only covers the images of that run. To remove those left by all
earlier runs at once:

```bash
gostest --clear-images
```

This removes every `gostest/<distro>:<hash>` image from both Docker and Podman,
or only from the engine named by `--engine` or the configuration. Base images
such as `debian:latest` are kept, even if gostest pulled them, because your
other containers may use them. The next run builds what it needs again, which
for `macos` means a large download. If an image cannot be removed, the others
still are, and the exit code is `3`. Docker's build cache is not touched;
`docker builder prune` frees it, for all your projects.

### What gets explained

When a distribution differs from the reference, gostest looks at the new
stderr lines and the exit code and reports the likely cause:

- bash-only syntax and builtins under a POSIX `/bin/sh` (`[[`, `source`,
  `function`, `==` in `[`, `${var:0:3}`, arrays …), with POSIX alternatives
- missing commands (with a `--pkg` hint) and missing shebang interpreters
- options the local implementation of a tool does not support (GNU vs BusyBox)
- missing files, permission errors and writes to the read-only mount
- timeouts, signals and exit code meanings (126, 127, 128+n)
- *silent failures*: errors were printed but the exit code is still 0
- Windows programs and the kernel release in the simulated `wsl` target
- bash 4 features and GNU-only `sed` usage in the simulated `macos` target
- output that only differs in line order, with the host locale (see below)

### Locale and sort order

The environment of the host is not passed into the containers, so they run
with the `C` locale while your machine probably uses something like
`en_US.UTF-8`. Anything whose output depends on collation can then list the
same lines in a different order: `ls`, `sort`, glob expansion (`*`), `[a-z]`
ranges and so on. `en_US.UTF-8` sorts case insensitively, while `C` sorts by
byte value and puts uppercase names first.

By default a stream with the same lines (duplicates counted) in a different
order **matches**, and the outcome carries a note instead:

```text
$ gostest ls
PASS   debian  /bin/sh = dash  exit 0  241ms
       note: stdout has the same lines in a different order (host locale en_US.UTF-8, which the container does not inherit); --strict-order fails this
```

When the order is what you are testing (`sort` itself, scripts whose steps
must run in sequence), pass `--strict-order` or set `"strict_order": true`.
Reordered output then fails, and the report says that only the order differs
instead of a generic "stdout differs". To compare behaviour without the
locale, pin it in the command: `gostest 'LC_ALL=C ls'`.

### Caching

Images with installed packages are built once and tagged by a hash of the
base image and the package list. Results are cached in
`$XDG_CACHE_HOME/gostest` (override with `GOSTEST_CACHE_DIR`) and keyed by the
image ID, the command, the timeout and a fingerprint of the working directory,
so editing a script invalidates them. The reference always runs fresh.
`--no-cache` re-runs everything.

Working directories that would shadow system paths (`/`, `/usr/...`,
`/etc/...`, `/home` …) are mounted at `/work` instead of their host path.

## Development

```bash
make test          # all tests, including Docker integration tests
make test-short    # unit tests only, no container engine needed
GOSTEST_TEST_MACOS=1 go test -run IntegrationMacOS ./internal/backend  # simulated macOS (large download)
make e2e           # end-to-end check of host tool mounting with temporary scripts
make lint          # gofmt + go vet
```

Contributions are welcome: [CONTRIBUTING.md](CONTRIBUTING.md) explains how to
report a problem, set up the project and send a pull request.

## Status

The project is at an early stage.

- [x] Run the command in several images in parallel with goroutines
- [x] Collect stdout, stderr and exit code
- [x] Reference run and comparison
- [x] Per-distro dependency installation and image cache
- [x] Result cache and `--no-cache`
- [x] Automatic installation of missing commands and `--no-auto-install`
- [x] Mounting missing host tools (scripts, static binaries) into the containers
- [x] `--cleanup` to remove the images of a run, `--clear-images` for those of every run
- [x] `--pull` to refresh the base images
- [x] Concurrency limit and timeout configuration
- [x] Detailed reporting that shows the cause of a difference

## Similar tools

- **ShellSpec:** a BDD test framework for POSIX shells. It supports Docker and CI, but requires writing test files.
- **Test Kitchen:** tests infrastructure code on multiple platforms. Focused on the Chef ecosystem.
- **distrobox:** lets you enter different distributions, but doesn't compare or report.

What sets `gostest` apart: it runs any command instantly on multiple distributions without writing test files, and shows the difference by comparing the result with a reference.

## License

gostest is released under the [MIT License](LICENSE).
