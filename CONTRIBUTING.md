# Contributing to gostest

Thank you for helping! gostest gets better every time someone tells us about a shell, a tool or a distribution it does not understand yet, so you do not need to know the whole code base, or even Go, to be useful here.

This guide takes you from an idea to a merged pull request:

- [Ways to contribute](#ways-to-contribute)
- [Reporting a bug](#reporting-a-bug)
- [Suggesting a feature](#suggesting-a-feature)
- [Setting up](#setting-up)
- [Finding your way around](#finding-your-way-around)
- [Running the tests](#running-the-tests)
- [Common changes, step by step](#common-changes-step-by-step)
- [Code guidelines](#code-guidelines)
- [Commits](#commits)
- [Opening a pull request](#opening-a-pull-request)

## Ways to contribute

- **Report a wrong or missing explanation.** This is the most valuable report we can get. If gostest said `FAIL` without a useful reason, or gave the wrong one, [open an issue](#reporting-a-bug).
- **Pick an issue.** Those labelled [`good first issue`][good-first] are small and self-contained. [`bug`][bugs] and [`enhancement`][enhancements] list the rest.
- **Improve the documentation.** Fixes to unclear sentences, outdated examples and typos are welcome, however small.
- **Ask a question.** If the README does not answer it, open an issue. The README probably needs the answer too.

Send small fixes straight away as a pull request. For a new flag, a new built-in distribution or a change in behaviour, open an issue first so that we can agree on the design before you spend time on it. When you start on an existing issue, leave a comment so that nobody does the same work twice.

## Reporting a bug

Search the [existing issues][issues] first, then open a new one with:

1. **The smallest command that shows the problem.** `gostest -d debian 'nice --adj 5 jq .'` is much easier to work with than a 300-line script.
2. **What gostest printed**, as text rather than a screenshot. Add `-v` for the full output of every run.
3. **What you expected instead**, and why.
4. **Your environment**: `gostest --version`, your host distribution, what `/bin/sh` is there (`ls -l /bin/sh`), and Docker or Podman with its version.

If the result looks stale, check whether the problem remains with `--no-cache`. If a base image may be old, try `--pull`.

For a wrong explanation, the exact error message matters most, because gostest matches its text. You can get it without gostest:

```console
$ docker run --rm debian sh -c '[[ a == a ]]'
sh: 1: [[: not found
```

> [!IMPORTANT]
> Reports and logs can contain paths, host names and tokens. Remove anything private before you post them.
>
> If you found a security problem, do not put the details in a public issue. Open one that only asks for a private way to reach the maintainer.

## Suggesting a feature

Start with the problem: what were you testing, and what could gostest not tell you? Then show the command you would like to type and the output you would like to see. [#19][issue-19] is a good example of the format.

Two boundaries help to judge an idea:

- gostest compares **userland** differences: shells, core tools, packages. Containers share the host's kernel, so systemd, kernel features and GUI programs are [out of scope][scope] for the current backend.
- gostest must work on a command **as it is**. Features that need test files or changes to the user's script do not fit.

## Setting up

You need:

- Linux
- Go, at least the version in [`go.mod`](go.mod)
- `make` and `git`
- Docker, for the integration tests. The unit tests do not need it.

[Fork the repository][fork], then:

```bash
git clone https://github.com/<your-username>/gostest.git
cd gostest
git remote add upstream https://github.com/emre-tiryaki/gostest.git
make build
./gostest -d alpine,debian 'if [[ a == a ]]; then echo hi; fi'
```

The last command pulls two small images on its first run. If your `/bin/sh` is bash, Alpine passes and Debian fails, with an explanation that `[[` is not available in dash. You now have a working setup.

There are no dependencies to install: gostest uses only the Go standard library.

## Finding your way around

A run goes through the packages in this order:

```text
cli ──> engine ──> backend          run the command on the host and in every distribution
          │
          └─────> compare ──> explain ──> report
                  what differs  why       show it
```

| Package | Responsibility | Look here when… |
|---|---|---|
| `internal/cli` | Flags, configuration precedence, engine detection, exit codes | adding or changing a flag |
| `internal/engine` | Runs the reference and the targets in parallel, installs missing commands, uses the cache | the order or number of runs is wrong |
| `internal/backend` | Runs commands on the host and in containers, builds images, simulates WSL and macOS | something about Docker, Podman or mounts is wrong |
| `internal/distro` | Built-in distributions, package managers, install scripts | adding a distribution or fixing an installation |
| `internal/deps` | Finds the commands a script needs without running it | a command is not detected, or is detected wrongly |
| `internal/compare` | Compares stdout, stderr and exit codes | a difference is missed or invented |
| `internal/explain` | Turns error messages into reasons | an explanation is wrong or missing |
| `internal/report` | Text and JSON output | the output looks wrong |
| `internal/config` | Reads and updates `.gostest.json` | a setting is not read correctly |
| `internal/cache` | Stores results, fingerprints the working directory | a result is reused when it should not be |

[`CLAUDE.md`](CLAUDE.md) describes each package in much more detail. It is written for a coding assistant, but it is also the best architecture document we have.

## Running the tests

| Command | What it does | Needs Docker |
|---|---|---|
| `make lint` | Checks formatting with `gofmt` and runs `go vet` | no |
| `make test-short` | Unit tests with the race detector | no |
| `make test` | Unit **and** integration tests | yes |
| `make e2e` | Runs the real binary with temporary host scripts | yes, or Podman |

While you work, `make lint && make test-short` is usually enough. To run a single package or test:

```bash
go test ./internal/explain
go test -run TestMissingCommand ./internal/explain
go test -v -run Integration ./internal/backend
```

Some things to know about the integration tests:

- Without a reachable Docker they are **skipped, not failed**. Run them with `-v` to be sure that they ran.
- The first run is slow: it pulls the image of nearly every built-in distribution and installs a package in each, and Gentoo is large.
- The simulated macOS is tested only on request, because it downloads a lot:

  ```bash
  GOSTEST_TEST_MACOS=1 go test -v -run IntegrationMacOS ./internal/backend
  ```

If you cannot run Docker, send the pull request anyway and say so in the description. CI runs the integration tests for you.

## Common changes, step by step

### Explain a new error message

The rules are regular expressions in [`internal/explain/explain.go`](internal/explain/explain.go), applied to the stderr lines that the reference did not print.

1. Get the **real** message from a container, as shown in [Reporting a bug](#reporting-a-bug). Do not write it from memory: dash, BusyBox, bash and GNU tools all word the same error differently, and so do their versions.
2. Add the message to the matching test in `explain_test.go`. `TestMissingCommand`, for example, maps messages to the command they are about.
3. Extend an existing rule if you can. A bash-only builtin needs just one entry in `bashisms`.
4. If you need a new rule, place it carefully in `diagnose`. The first match wins, so specific rules go before general ones, and missing-command rules before missing-file ones.

A good explanation names the cause and, where there is one, the portable alternative.

### Teach the dependency scan about a wrapper

Commands such as `timeout` and `nice` run another command. The scan in [`internal/deps/deps.go`](internal/deps/deps.go) has to skip their options to find it.

1. Read the options in the tool's `--help` or manual page. Note which ones take a separate value, whether an operand comes before the command (`timeout 5 jq`), and which options mean that no command follows (`taskset -p`).
2. Add test cases for each of these forms to `deps_test.go`. `TestCommandsUtilLinuxWrappers` is a good model.
3. Add an entry to the `wrappers` map.
4. Check what the tool prints when the command does not exist. If gostest does not recognize it, add the tool to `wrapperError` in `internal/explain` as well.

### Add a distribution

A distribution that only you need does not have to be built in: define it under [`custom_distros`][configuration] in `.gostest.json`. For a built-in one, open an issue first, then:

1. Add it to `builtin` in [`internal/distro/distro.go`](internal/distro/distro.go), using an official image that is still maintained. Leave `defaultNames` alone, since every default makes each run slower for everyone.
2. If it has a new package manager, add that to the constants, `Valid`, `InstallScript`, `ProvideScript` and the error message in `validate`.
3. Update the lists in the `distro` and `cli` tests. `TestIntegrationProvideMissingCommands` covers every built-in distribution that has a package manager, so run it for yours:

   ```bash
   go test -v -run 'TestIntegrationProvideMissingCommands/<name>' ./internal/backend
   ```

4. Add it to the distribution table in the README.

### Add a flag

1. Define it in `internal/cli/cli.go` and describe it in the `usage` text there.
2. If it makes sense as a project default, add a setting to `internal/config`. Flags take precedence over the configuration file.
3. If it changes what a run produces, make it part of the cache key in `internal/engine`. Otherwise users get results from before they set it.
4. Document it in the README: the flag table and, for a setting, the configuration example.

## Code guidelines

- **Use the standard library only.** CI fails when `go.mod` changes unexpectedly, and pull requests that add a dependency are not accepted without a discussion first.
- **Write in English**: code, comments, documentation and commit messages.
- **Format with `gofmt`** and follow the style of the surrounding code. [Effective Go][effective-go] answers most other questions.
- **Let comments explain why**, not what. When a rule exists because of a tool's odd behaviour, quote the message or name the version.
- **Test behaviour with fakes.** `cli.App` and `backend.Docker` take their system dependencies from outside, so a unit test never needs a real container. Prefer adding a case to an existing table over writing a new test function.
- **Treat names as untrusted input.** Package and command names end up in shell scripts and Dockerfiles, so they must pass the validation in `internal/distro`.
- **Keep it building on macOS.** Only Linux is supported, but CI also compiles for darwin.
- **Update the documentation in the same pull request**: the README when users see the change, `CLAUDE.md` when the architecture changes.

## Commits

Work on a branch, not on `main`, and give it a name that says what it does, such as `feat/stdin-flag` or `fix/deps-sg`.

Commit messages follow [Conventional Commits][conventional-commits], and CI checks **every commit** as well as the pull request title:

```text
fix(deps): follow the commands run by sg
```

- The type is one of `feat`, `fix`, `docs`, `test`, `build`, `ci`, `refactor`, `perf`, `style`, `chore` or `revert`.
- The scope is optional and usually a package name. Use only one: `fix(deps,explain): …` is rejected. Leave the scope out when a change spans packages.
- Write the description as an instruction, starting in lower case and without a full stop: "add", not "added".

We commit tests separately from the code that makes them pass, so that a reviewer can check out the test commit and watch it fail:

| Change | Commits, in order |
|---|---|
| Bug fix | 1. `test`: a test that reproduces the bug<br>2. `fix`: the fix |
| Feature | 1. `feat`: the minimal code<br>2. `test`: the complete tests, which may still fail<br>3. `feat`: the full implementation, which makes them pass |

Documentation and other changes without tests need no special order. If CI rejects a message, reword it with `git commit --amend`, or `git rebase -i` for older commits, and force-push your branch.

## Opening a pull request

Before you push, bring your branch up to date and run the checks:

```bash
git fetch upstream
git rebase upstream/main
make lint
make test        # or make test-short without Docker
make e2e         # if you touched host tools, mounts or the engine
```

Then open the pull request against `main`. Keep it to one topic, because two small pull requests are reviewed faster than one large one. In the description, tell us:

- **What changed** and why, with `Closes #123` if there is an issue.
- **How you verified it**: the commands you ran and, for a change in the output, what it looks like before and after.
- **What you did not test or handle.** "Not tested with Podman" is useful information, not a weakness.

An unfinished idea is welcome as a draft pull request.

### What happens next

1. CI runs the linter, all tests, the end-to-end check, the builds and a vulnerability scan. Changes to the simulated WSL or macOS are also checked on the real systems.
2. A maintainer reviews the change. Every pull request needs one approval.
3. You answer the comments by pushing more commits to the same branch.
4. The pull request is squashed into a single commit on `main`, so its title should describe the whole change.

If a check fails and you cannot see why, ask in the pull request. If the failure has nothing to do with your change, say so and we will look into it.

## License

By contributing, you agree that your contribution is released under the [MIT License](LICENSE) that covers the project.

[bugs]: https://github.com/emre-tiryaki/gostest/labels/bug
[configuration]: README.md#configuration
[conventional-commits]: https://www.conventionalcommits.org
[effective-go]: https://go.dev/doc/effective_go
[enhancements]: https://github.com/emre-tiryaki/gostest/labels/enhancement
[fork]: https://github.com/emre-tiryaki/gostest/fork
[good-first]: https://github.com/emre-tiryaki/gostest/labels/good%20first%20issue
[issue-19]: https://github.com/emre-tiryaki/gostest/issues/19
[issues]: https://github.com/emre-tiryaki/gostest/issues?q=is%3Aissue
[scope]: README.md#scope-and-limits
