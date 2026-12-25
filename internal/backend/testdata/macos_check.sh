#!/bin/sh
# Checks what a script can observe on macOS. It must pass both in the
# simulated macos target and on a real Mac, so it only asserts what the two
# have in common.
PATH=/usr/bin:/bin:/usr/sbin:/sbin # without Homebrew
failed=0
check() { # check NAME GOT WANT-PATTERN
	# shellcheck disable=SC2254 # the pattern is meant to match
	case $2 in
	$3) echo "ok   $1" ;;
	*)
		echo "FAIL $1: got '$2', want '$3'"
		failed=1
		;;
	esac
}
dir=$(mktemp -d /tmp/gostest.XXXXXX) || exit 1
trap 'rm -rf "$dir"' EXIT
cd "$dir" || exit 1
printf 'foo\nbar\n' >f

check "uname" "$(uname)" "Darwin"
check "sw_vers" "$(sw_vers -productVersion)" "26.*"
# shellcheck disable=SC2016 # expanded by the inner shell
check "/bin/sh" "$(/bin/sh -c 'echo "$BASH_VERSION"')" "3.2.57*"
# shellcheck disable=SC2016
check "/bin/bash" "$(/bin/bash -c 'echo "$BASH_VERSION"')" "3.2.57*"
check "declare -A" "$(/bin/bash -c 'declare -A x' 2>&1)" "*declare: -A: invalid option*"
check "mapfile" "$(/bin/bash -c 'mapfile x' 2>&1)" "*mapfile: command not found"
check "/tmp" "$(readlink /tmp)" "private/tmp"
check "case-insensitive files" "$(cat F 2>&1)" "foo*"
for c in timeout setsid ldd tac nproc; do
	check "no $c" "$(command -v $c)" ""
done

check "sed -i without a suffix" "$(sed -i s/foo/x/ f 2>&1)" "sed: 1: *invalid command code f*"
check "sed -i ''" "$(sed -i '' s/bar/baz/ f 2>&1 && cat f)" "foo*baz"
check "sed has no \\|" "$(printf 'foo\n' | sed 's/f\|x/Q/')" "foo"
check "sed has no \\+" "$(printf 'foo\n' | sed 's/fo\+/Q/')" "foo"
date -d yesterday >/dev/null 2>&1
check "date -d" "$?" "1"
check "date -r" "$(date -u -r 0 +%Y)" "1970"
stat -c %s f >/dev/null 2>&1
check "stat -c" "$?" "1"
check "stat -f" "$(stat -f %z f)" "8"
grep -P foo f >/dev/null 2>&1
check "grep -P" "$?" "2"
check "grep" "$(grep -c foo f)" "1"
check "grep -E" "$(echo b | grep -E 'a|b')" "b"
exit $failed
