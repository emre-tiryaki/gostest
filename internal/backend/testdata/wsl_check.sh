#!/bin/sh
# Checks what a script can observe in WSL2. It must pass both in the
# simulated wsl target and in a real WSL2 distribution based on Ubuntu, so
# it only asserts what the two have in common.
cd / || exit 1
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
translate() { # translate OPTION PATH WANT; echo would interpret backslashes
	got=$(wslpath "$1" "$2" 2>/dev/null) || got="exit $?"
	if [ "$got" = "$3" ]; then
		printf 'ok   wslpath %s %s\n' "$1" "$2"
	else
		printf "FAIL wslpath %s %s: got '%s', want '%s'\n" "$1" "$2" "$got" "$3"
		failed=1
	fi
}

check "/bin/sh" "$(readlink -f /bin/sh)" "*/dash"
check "uname -r" "$(uname -r)" "*microsoft*WSL2*"
check "uname -a" "$(uname -a)" "Linux *microsoft*WSL2*"
check "uname" "$(uname)" "Linux"
uname --no-such-option >/dev/null 2>&1
check "uname with a bad option" "$?" "1"
check "WSL_DISTRO_NAME" "$WSL_DISTRO_NAME" "Ubuntu*"
check "WSL_INTEROP" "$WSL_INTEROP" "/run/WSL/*_interop"
check "PATH" "$PATH" "*/usr/bin:*:/mnt/c/[Ww][Ii][Nn]*"
check "PATH with spaces" "$PATH" "*:/mnt/c/Program Files/*"
for program in cmd.exe powershell.exe explorer.exe; do
	check "$program" "$(command -v $program)" "/mnt/c/*/$program"
done

unc="\\\\wsl.localhost\\$WSL_DISTRO_NAME"
translate -u 'C:\' /mnt/c/
translate -u 'C:\Foo\bar' /mnt/c/Foo/bar
translate -u 'c:/Foo/bar\' /mnt/c/Foo/bar/
translate -u 'C:\Windows\..\Users' /mnt/c/Users
translate -u 'C:\Program Files (x86)\x' '/mnt/c/Program Files (x86)/x'
translate -au 'C:\Foo' /mnt/c/Foo
translate -u "$unc\\home" /home
translate -u "\\\\wsl\$\\$WSL_DISTRO_NAME\\home" /home
translate -u '\\server\share' 'exit 1'
translate -w /mnt/c 'C:\'
translate -w /mnt/c/no-such/file 'C:\no-such\file'
translate -m /mnt/c/no-such/file C:/no-such/file
translate -w /etc/passwd "$unc\\etc\\passwd"
translate -w etc/passwd "$unc\\etc\\passwd"
# Relative paths stay relative, except in the root directory.
translate -u 'foo\bar' /foo/bar
translate -w no-such/file "$unc\\no-such\\file"
cd /tmp || exit 1
translate -u 'foo\bar' foo/bar
translate -w no-such/file 'no-such\file'
translate -x /mnt/c 'exit 1'
exit $failed
