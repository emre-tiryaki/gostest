package distro

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func mustRegistry(t *testing.T, extra ...Distro) *Registry {
	t.Helper()
	r, err := NewRegistry(extra...)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	return r
}

func names(ds []Distro) []string {
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = d.Name
	}
	return out
}

func TestBuiltinDistros(t *testing.T) {
	r := mustRegistry(t)
	want := map[string]Distro{
		"almalinux": {Name: "almalinux", Image: "almalinux:latest", PackageManager: DNF},
		"alpine":    {Name: "alpine", Image: "alpine:latest", PackageManager: APK},
		"archlinux": {Name: "archlinux", Image: "archlinux:latest", PackageManager: Pacman},
		"debian":    {Name: "debian", Image: "debian:latest", PackageManager: APT},
		"fedora":    {Name: "fedora", Image: "fedora:latest", PackageManager: DNF},
		"gentoo":    {Name: "gentoo", Image: "gentoo/stage3:latest", PackageManager: Emerge},
		"macos":     {Name: "macos", Image: "ubuntu:26.04", MacOS: true},
		"opensuse":  {Name: "opensuse", Image: "opensuse/tumbleweed:latest", PackageManager: Zypper},
		"ubuntu":    {Name: "ubuntu", Image: "ubuntu:latest", PackageManager: APT},
		"wsl":       {Name: "wsl", Image: "ubuntu:latest", PackageManager: APT, WSL: true},
	}
	all := r.All()
	if len(all) != len(want) {
		t.Fatalf("All() returned %d distros %v, want %d", len(all), names(all), len(want))
	}
	for _, d := range all {
		if w, ok := want[d.Name]; !ok || w != d {
			t.Errorf("builtin %q = %+v, want %+v", d.Name, d, w)
		}
	}
}

func TestAllIsSortedByName(t *testing.T) {
	r := mustRegistry(t, Distro{Name: "aaa", Image: "x:1", PackageManager: APK})
	got := names(r.All())
	want := []string{"aaa", "almalinux", "alpine", "archlinux", "debian", "fedora", "gentoo", "macos", "opensuse", "ubuntu", "wsl"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("All() = %v, want %v", got, want)
	}
}

func TestDefaults(t *testing.T) {
	r := mustRegistry(t)
	got := names(r.Defaults())
	want := []string{"alpine", "archlinux", "debian", "fedora", "ubuntu"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Defaults() = %v, want %v", got, want)
	}
}

func TestDefaultsReflectOverrides(t *testing.T) {
	r := mustRegistry(t, Distro{Name: "ubuntu", Image: "ubuntu:22.04", PackageManager: APT})
	for _, d := range r.Defaults() {
		if d.Name == "ubuntu" && d.Image != "ubuntu:22.04" {
			t.Fatalf("default ubuntu image = %q, want override", d.Image)
		}
	}
}

func TestNewRegistryValidation(t *testing.T) {
	tests := []struct {
		name  string
		extra []Distro
	}{
		{"empty name", []Distro{{Name: "", Image: "x:1", PackageManager: APK}}},
		{"name with space", []Distro{{Name: "my distro", Image: "x:1", PackageManager: APK}}},
		{"name with colon", []Distro{{Name: "my:distro", Image: "x:1", PackageManager: APK}}},
		{"uppercase name", []Distro{{Name: "Mine", Image: "x:1", PackageManager: APK}}},
		{"name starting with dash", []Distro{{Name: "-x", Image: "x:1", PackageManager: APK}}},
		{"empty image", []Distro{{Name: "mine", Image: "", PackageManager: APK}}},
		{"image with space", []Distro{{Name: "mine", Image: "a b", PackageManager: APK}}},
		{"image starting with dash", []Distro{{Name: "mine", Image: "-x", PackageManager: APK}}},
		{"image with uppercase repository", []Distro{{Name: "mine", Image: "Alpine:3", PackageManager: APK}}},
		{"image with empty tag", []Distro{{Name: "mine", Image: "x:", PackageManager: APK}}},
		{"image with tag starting with dash", []Distro{{Name: "mine", Image: "x:-1", PackageManager: APK}}},
		{"image with empty path component", []Distro{{Name: "mine", Image: "team//img", PackageManager: APK}}},
		{"image ending with slash", []Distro{{Name: "mine", Image: "team/", PackageManager: APK}}},
		{"image with shell characters", []Distro{{Name: "mine", Image: "x;rm", PackageManager: APK}}},
		{"image with bad digest", []Distro{{Name: "mine", Image: "x@sha256:zz", PackageManager: APK}}},
		{"unknown package manager", []Distro{{Name: "mine", Image: "x:1", PackageManager: "brew"}}},
		{"empty package manager", []Distro{{Name: "mine", Image: "x:1"}}},
		{"wsl with apk", []Distro{{Name: "mine", Image: "x:1", PackageManager: APK, WSL: true}}},
		{"duplicate", []Distro{
			{Name: "mine", Image: "x:1", PackageManager: APK},
			{Name: "mine", Image: "x:2", PackageManager: APK},
		}},
		{"alias collision", []Distro{{Name: "arch", Image: "x:1", PackageManager: Pacman}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := NewRegistry(tt.extra...); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestNewRegistryAcceptsValidCustom(t *testing.T) {
	r := mustRegistry(t,
		Distro{Name: "void-musl", Image: "ghcr.io/void-linux/void-musl:latest", PackageManager: APK},
		Distro{Name: "rocky9", Image: "rockylinux:9", PackageManager: DNF},
		Distro{Name: "my.distro_1", Image: "registry.local:5000/team/img@sha256:abc", PackageManager: APT},
		Distro{Name: "local", Image: "localhost:5000/my_img__x/a-b.c:V1.0_rc-2", PackageManager: APK},
		Distro{Name: "wsl-debian", Image: "debian:12", PackageManager: APT, WSL: true},
		Distro{Name: "wsl-fedora", Image: "fedora:41", PackageManager: DNF, WSL: true},
	)
	for _, n := range []string{"void-musl", "rocky9", "my.distro_1", "local", "wsl-debian", "wsl-fedora"} {
		if _, err := r.Parse(n); err != nil {
			t.Errorf("Parse(%q): %v", n, err)
		}
	}
}

func TestRegistryDoesNotLeakInternalState(t *testing.T) {
	r := mustRegistry(t)
	all := r.All()
	all[0].Image = "mutated"
	if r.All()[0].Image == "mutated" {
		t.Fatal("All() must return a copy")
	}
}

func TestPackageManagerValid(t *testing.T) {
	for _, pm := range []PackageManager{APT, DNF, APK, Pacman, Zypper, Emerge} {
		if !pm.Valid() {
			t.Errorf("%q should be valid", pm)
		}
	}
	for _, pm := range []PackageManager{"", "brew", "APT", "yum"} {
		if pm.Valid() {
			t.Errorf("%q should be invalid", pm)
		}
	}
}

func TestDistroBase(t *testing.T) {
	tests := map[string]string{
		"ubuntu":         "ubuntu",
		"ubuntu:22.04":   "ubuntu",
		"archlinux:base": "archlinux",
	}
	for name, want := range tests {
		if got := (Distro{Name: name}).Base(); got != want {
			t.Errorf("Base(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestParse(t *testing.T) {
	r := mustRegistry(t,
		Distro{Name: "mine", Image: "registry.local:5000/team/img:1", PackageManager: APK},
		Distro{Name: "pinned", Image: "team/img@sha256:abcdef", PackageManager: APT},
		Distro{Name: "notag", Image: "team/img", PackageManager: DNF},
	)
	tests := []struct {
		spec string
		want Distro
	}{
		{"alpine", Distro{Name: "alpine", Image: "alpine:latest", PackageManager: APK}},
		{"  Alpine  ", Distro{Name: "alpine", Image: "alpine:latest", PackageManager: APK}},
		{"UBUNTU", Distro{Name: "ubuntu", Image: "ubuntu:latest", PackageManager: APT}},
		{"arch", Distro{Name: "archlinux", Image: "archlinux:latest", PackageManager: Pacman}},
		{"suse", Distro{Name: "opensuse", Image: "opensuse/tumbleweed:latest", PackageManager: Zypper}},
		{"ubuntu:22.04", Distro{Name: "ubuntu:22.04", Image: "ubuntu:22.04", PackageManager: APT}},
		{"Ubuntu:22.04", Distro{Name: "ubuntu:22.04", Image: "ubuntu:22.04", PackageManager: APT}},
		{"alpine:3.18", Distro{Name: "alpine:3.18", Image: "alpine:3.18", PackageManager: APK}},
		{"arch:base-devel", Distro{Name: "archlinux:base-devel", Image: "archlinux:base-devel", PackageManager: Pacman}},
		{"gentoo:amd64-openrc", Distro{Name: "gentoo:amd64-openrc", Image: "gentoo/stage3:amd64-openrc", PackageManager: Emerge}},
		{"opensuse:20240101", Distro{Name: "opensuse:20240101", Image: "opensuse/tumbleweed:20240101", PackageManager: Zypper}},
		{"mine", Distro{Name: "mine", Image: "registry.local:5000/team/img:1", PackageManager: APK}},
		{"mine:2", Distro{Name: "mine:2", Image: "registry.local:5000/team/img:2", PackageManager: APK}},
		{"pinned:v3", Distro{Name: "pinned:v3", Image: "team/img:v3", PackageManager: APT}},
		{"notag:7", Distro{Name: "notag:7", Image: "team/img:7", PackageManager: DNF}},
	}
	for _, tt := range tests {
		t.Run(tt.spec, func(t *testing.T) {
			got, err := r.Parse(tt.spec)
			if err != nil {
				t.Fatalf("Parse(%q): %v", tt.spec, err)
			}
			if got != tt.want {
				t.Fatalf("Parse(%q) = %+v, want %+v", tt.spec, got, tt.want)
			}
		})
	}
}

func TestParseWSLWithTag(t *testing.T) {
	d, err := mustRegistry(t).Parse("wsl:22.04")
	if err != nil {
		t.Fatal(err)
	}
	want := Distro{Name: "wsl:22.04", Image: "ubuntu:22.04", PackageManager: APT, WSL: true}
	if d != want {
		t.Fatalf("Parse(wsl:22.04) = %+v, want %+v", d, want)
	}
}

func TestParseErrors(t *testing.T) {
	r := mustRegistry(t)
	tests := []string{"", "   ", "nope", "ubuntu:", ":22.04", "ubuntu:a b", "ubuntu:-x", "ubuntu:1:2", "ubu ntu"}
	for _, spec := range tests {
		t.Run(spec, func(t *testing.T) {
			if _, err := r.Parse(spec); err == nil {
				t.Fatalf("Parse(%q) should fail", spec)
			}
		})
	}
}

func TestParseUnknownListsKnownNames(t *testing.T) {
	r := mustRegistry(t)
	_, err := r.Parse("nope")
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, n := range []string{"alpine", "ubuntu", "fedora"} {
		if !strings.Contains(err.Error(), n) {
			t.Errorf("error %q should mention known distro %q", err, n)
		}
	}
}

func TestParseList(t *testing.T) {
	r := mustRegistry(t)
	tests := []struct {
		list string
		want []string
	}{
		{"alpine", []string{"alpine"}},
		{"alpine,ubuntu", []string{"alpine", "ubuntu"}},
		{"ubuntu,alpine", []string{"ubuntu", "alpine"}},
		{" alpine , ubuntu ,", []string{"alpine", "ubuntu"}},
		{"alpine,alpine", []string{"alpine"}},
		{"arch,archlinux", []string{"archlinux"}},
		{"ubuntu,ubuntu:22.04", []string{"ubuntu", "ubuntu:22.04"}},
	}
	for _, tt := range tests {
		t.Run(tt.list, func(t *testing.T) {
			got, err := r.ParseList(tt.list)
			if err != nil {
				t.Fatalf("ParseList(%q): %v", tt.list, err)
			}
			if !reflect.DeepEqual(names(got), tt.want) {
				t.Fatalf("ParseList(%q) = %v, want %v", tt.list, names(got), tt.want)
			}
		})
	}
}

func TestParseListErrors(t *testing.T) {
	r := mustRegistry(t)
	for _, list := range []string{"", " , ,", "alpine,nope"} {
		t.Run(list, func(t *testing.T) {
			if _, err := r.ParseList(list); err == nil {
				t.Fatalf("ParseList(%q) should fail", list)
			}
		})
	}
}

func TestInstallScript(t *testing.T) {
	tests := []struct {
		pm   PackageManager
		pkgs []string
		want string
	}{
		{APK, []string{"curl", "bash"}, "apk add --no-cache 'curl' 'bash'"},
		{APT, []string{"curl"}, "apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends 'curl' && rm -rf /var/lib/apt/lists/*"},
		{DNF, []string{"curl", "git"}, "dnf install -y 'curl' 'git' && dnf clean all"},
		{Pacman, []string{"curl"}, "pacman -Syu --noconfirm --needed 'curl'"},
		{Zypper, []string{"curl"}, "zypper --non-interactive refresh && zypper --non-interactive install --no-recommends 'curl' && zypper clean --all"},
		{Emerge, []string{"app-shells/bash"}, "(emerge-webrsync --quiet || emerge --sync --quiet) && emerge --quiet --noreplace 'app-shells/bash'"},
	}
	for _, tt := range tests {
		t.Run(string(tt.pm), func(t *testing.T) {
			got, err := InstallScript(tt.pm, tt.pkgs)
			if err != nil {
				t.Fatalf("InstallScript: %v", err)
			}
			if got != tt.want {
				t.Fatalf("InstallScript(%s, %v)\n got: %s\nwant: %s", tt.pm, tt.pkgs, got, tt.want)
			}
		})
	}
}

func TestInstallScriptNoPackages(t *testing.T) {
	for _, pm := range []PackageManager{APT, DNF, APK, Pacman, Zypper, Emerge} {
		got, err := InstallScript(pm, nil)
		if err != nil || got != "" {
			t.Errorf("InstallScript(%s, nil) = %q, %v; want empty, nil", pm, got, err)
		}
	}
}

func TestInstallScriptErrors(t *testing.T) {
	if _, err := InstallScript("brew", []string{"curl"}); err == nil {
		t.Error("unknown package manager should fail")
	}
	bad := []string{"", "a b", "curl;rm -rf /", "$(id)", "`id`", "'q'", "\"q\"", "a|b", "a&b", "-rf", "a\nb", "a\\b"}
	for _, p := range bad {
		if _, err := InstallScript(APK, []string{"curl", p}); err == nil {
			t.Errorf("package %q should be rejected", p)
		}
	}
}

func TestValidPackageName(t *testing.T) {
	good := []string{"curl", "python3-pip", "g++", "libstdc++6", "app-shells/bash", "=dev-lang/go-1.22", ">=sys-apps/sed-4", "perl:5", "lib32-glibc", "ca_certificates", "node@20", "pkg~1"}
	for _, p := range good {
		if !ValidPackageName(p) {
			t.Errorf("%q should be valid", p)
		}
	}
}

func TestParsePackages(t *testing.T) {
	tests := []struct {
		name  string
		specs []string
		want  Packages
	}{
		{"empty", nil, Packages{}},
		{"common", []string{"curl"}, Packages{Common: []string{"curl"}}},
		{"per distro", []string{"alpine=bash"}, Packages{PerDistro: map[string][]string{"alpine": {"bash"}}}},
		{"mixed", []string{"curl", "alpine=bash"}, Packages{Common: []string{"curl"}, PerDistro: map[string][]string{"alpine": {"bash"}}}},
		{"comma separated", []string{"curl,git", "alpine=bash,coreutils"}, Packages{
			Common:    []string{"curl", "git", "coreutils"},
			PerDistro: map[string][]string{"alpine": {"bash"}},
		}},
		{"whitespace and empties", []string{" curl , ,git ", ""}, Packages{Common: []string{"curl", "git"}}},
		{"dedupe", []string{"curl,curl", "alpine=bash", "alpine=bash"}, Packages{
			Common:    []string{"curl"},
			PerDistro: map[string][]string{"alpine": {"bash"}},
		}},
		{"alias and case", []string{"Arch=base-devel", "ALPINE=bash"}, Packages{PerDistro: map[string][]string{
			"archlinux": {"base-devel"},
			"alpine":    {"bash"},
		}}},
		{"tagged distro", []string{"ubuntu:22.04=python3"}, Packages{PerDistro: map[string][]string{"ubuntu:22.04": {"python3"}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParsePackages(tt.specs)
			if err != nil {
				t.Fatalf("ParsePackages(%v): %v", tt.specs, err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("ParsePackages(%v) = %#v, want %#v", tt.specs, got, tt.want)
			}
		})
	}
}

func TestParsePackagesErrors(t *testing.T) {
	for _, spec := range []string{"alpine=", "=bash", "a=b=c", "curl;id", "alpine=$(id)", "bad distro=curl"} {
		t.Run(spec, func(t *testing.T) {
			if _, err := ParsePackages([]string{spec}); err == nil {
				t.Fatalf("ParsePackages(%q) should fail", spec)
			}
		})
	}
}

func TestPackagesFor(t *testing.T) {
	p := Packages{
		Common: []string{"curl"},
		PerDistro: map[string][]string{
			"ubuntu":       {"python3"},
			"ubuntu:22.04": {"python3-old", "curl"},
			"alpine":       {"bash"},
		},
	}
	tests := []struct {
		distro string
		want   []string
	}{
		{"ubuntu", []string{"curl", "python3"}},
		{"ubuntu:22.04", []string{"curl", "python3", "python3-old"}},
		{"alpine", []string{"curl", "bash"}},
		{"fedora", []string{"curl"}},
	}
	for _, tt := range tests {
		t.Run(tt.distro, func(t *testing.T) {
			got := p.For(Distro{Name: tt.distro})
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("For(%s) = %v, want %v", tt.distro, got, tt.want)
			}
		})
	}
}

func TestPackagesForMacOS(t *testing.T) {
	p := Packages{Common: []string{"curl"}, PerDistro: map[string][]string{"macos": {"jq"}}}
	if got := p.For(Distro{Name: "macos", MacOS: true}); !reflect.DeepEqual(got, []string{"jq"}) {
		t.Fatalf("For(macos) = %v, want only what was asked for macos", got)
	}
}

func TestMacOSHasNoVersions(t *testing.T) {
	if _, err := mustRegistry(t).Parse("macos:15"); err == nil || !strings.Contains(err.Error(), "version cannot be chosen") {
		t.Fatalf("err = %v", err)
	}
}

func TestPackagesForEmpty(t *testing.T) {
	if got := (Packages{}).For(Distro{Name: "alpine"}); len(got) != 0 {
		t.Fatalf("For on empty Packages = %v, want empty", got)
	}
}

func TestPackagesForReturnsCopy(t *testing.T) {
	p := Packages{Common: []string{"curl", "git"}}
	got := p.For(Distro{Name: "alpine"})
	got[0] = "mutated"
	if p.Common[0] != "curl" {
		t.Fatal("For must not alias the Common slice")
	}
}

func TestPackagesMerge(t *testing.T) {
	a := Packages{Common: []string{"curl"}, PerDistro: map[string][]string{"alpine": {"bash"}}}
	b := Packages{Common: []string{"git", "curl"}, PerDistro: map[string][]string{"alpine": {"coreutils"}, "fedora": {"which"}}}
	got := a.Merge(b)
	want := Packages{
		Common:    []string{"curl", "git"},
		PerDistro: map[string][]string{"alpine": {"bash", "coreutils"}, "fedora": {"which"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Merge = %#v, want %#v", got, want)
	}
	if len(a.PerDistro["alpine"]) != 1 {
		t.Fatal("Merge must not modify its receiver")
	}
}

func TestPackagesEmpty(t *testing.T) {
	if !(Packages{}).Empty() {
		t.Error("zero Packages should be empty")
	}
	if (Packages{Common: []string{"curl"}}).Empty() {
		t.Error("Packages with common entries is not empty")
	}
	if (Packages{PerDistro: map[string][]string{"alpine": {"bash"}}}).Empty() {
		t.Error("Packages with per-distro entries is not empty")
	}
}

func TestProvideScript(t *testing.T) {
	tests := []struct {
		pm   PackageManager
		want string
	}{
		{APK, `for c in 'jq' 'curl'; do apk add --no-cache "cmd:$c" || true; done`},
		{APT, `apt-get update && { for c in 'jq' 'curl'; do DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends "$c" || true; done; rm -rf /var/lib/apt/lists/*; }`},
		{DNF, `for c in 'jq' 'curl'; do dnf install -y "/usr/bin/$c" || true; done; dnf clean all`},
		{Pacman, `pacman -Syu --noconfirm && for c in 'jq' 'curl'; do pacman -S --noconfirm --needed "$c" || true; done`},
		{Zypper, `zypper --non-interactive refresh && { for c in 'jq' 'curl'; do zypper --non-interactive install --no-recommends "/usr/bin/$c" || zypper --non-interactive install --no-recommends "$c" || true; done; zypper clean --all; }`},
		{Emerge, `(emerge-webrsync --quiet || emerge --sync --quiet) && for c in 'jq' 'curl'; do p=$(cd /var/db/repos/gentoo && ls -d app-*/"$c" dev-build/"$c" dev-debug/"$c" dev-lang/"$c" dev-util/"$c" dev-vcs/"$c" net-*/"$c" sys-*/"$c" 2>/dev/null | grep -Ev '^app-(emacs|vim|xemacs)/|-libs/' | head -n 1); emerge --quiet --noreplace "${p:-$c}" || true; done`},
	}
	for _, tt := range tests {
		t.Run(string(tt.pm), func(t *testing.T) {
			got, err := ProvideScript(tt.pm, []string{"jq", "curl"})
			if err != nil {
				t.Fatalf("ProvideScript: %v", err)
			}
			if got != tt.want {
				t.Fatalf("ProvideScript(%s)\n got: %s\nwant: %s", tt.pm, got, tt.want)
			}
		})
	}
}

// runProvide runs the script of pm for cmds with fake package managers, given
// as name -> shell body, and returns the calls they logged. repo stands in for
// the Gentoo repository.
func runProvide(t *testing.T, pm PackageManager, repo string, fakes map[string]string, cmds ...string) []string {
	t.Helper()
	script, err := ProvideScript(pm, cmds)
	if err != nil {
		t.Fatalf("ProvideScript: %v", err)
	}
	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "log")
	for name, body := range fakes {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("/bin/sh", "-c", strings.ReplaceAll(script, "/var/db/repos/gentoo", repo))
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "LOG="+log)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func TestProvideScriptZypperFallsBackToPackageName(t *testing.T) {
	// Only the path of 7z and the package name jq resolve.
	fake := `for last; do :; done
[ "$2" = install ] || exit 0
echo "$last" >>"$LOG"
case $last in /usr/bin/7z | jq) ;; *) exit 104 ;; esac`
	got := runProvide(t, Zypper, "", map[string]string{"zypper": fake}, "7z", "nosuch", "jq")
	want := []string{"/usr/bin/7z", "/usr/bin/nosuch", "nosuch", "/usr/bin/jq", "jq"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("installs = %q, want %q", got, want)
	}
}

func TestProvideScriptEmergeResolvesAmbiguousNames(t *testing.T) {
	repo := t.TempDir()
	for _, p := range []string{
		"app-misc/jq", "dev-python/jq",
		"acct-group/git", "acct-user/git", "dev-ruby/git", "dev-vcs/git",
		"app-misc/screen", "app-vim/screen",
		"app-emacs/make", "dev-build/make",
		"licenses/curl", "net-misc/curl",
		"net-libs/foo", "sys-libs/foo", "sys-apps/foo",
		"media-sound/lame", "dev-python/onlylib",
	} {
		if err := os.MkdirAll(filepath.Join(repo, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fakes := map[string]string{
		"emerge-webrsync": "exit 0",
		// Failing every time also checks that the loop goes on.
		"emerge": `for last; do :; done; echo "$last" >>"$LOG"; exit 1`,
	}
	tests := []struct{ cmd, want string }{
		{"jq", "app-misc/jq"},
		{"git", "dev-vcs/git"},
		{"screen", "app-misc/screen"},
		{"make", "dev-build/make"},
		{"curl", "net-misc/curl"},
		{"foo", "sys-apps/foo"},
		// Without a category that ships programs, emerge gets the name.
		{"lame", "lame"},
		{"onlylib", "onlylib"},
		{"nosuch", "nosuch"},
	}
	var cmds, want []string
	for _, tt := range tests {
		cmds, want = append(cmds, tt.cmd), append(want, tt.want)
	}
	if got := runProvide(t, Emerge, repo, fakes, cmds...); !reflect.DeepEqual(got, want) {
		t.Fatalf("installs = %q, want %q", got, want)
	}
}

func TestProvideScriptNoCommands(t *testing.T) {
	for _, pm := range []PackageManager{APT, DNF, APK, Pacman, Zypper, Emerge} {
		got, err := ProvideScript(pm, nil)
		if err != nil || got != "" {
			t.Errorf("ProvideScript(%s, nil) = %q, %v; want empty, nil", pm, got, err)
		}
	}
}

func TestProvideScriptErrors(t *testing.T) {
	if _, err := ProvideScript("brew", []string{"jq"}); err == nil {
		t.Error("unknown package manager should fail")
	}
	bad := []string{"", "a b", "jq;id", "$(id)", "`id`", "'q'", "\"q\"", "a|b", "-rf", "a/b", "../x", "a\nb", "cmd:x", "=jq"}
	for _, c := range bad {
		if _, err := ProvideScript(APK, []string{"jq", c}); err == nil {
			t.Errorf("command %q should be rejected", c)
		}
	}
}

func TestValidCommandName(t *testing.T) {
	for _, c := range []string{"jq", "python3", "g++", "7z", "x86_64-linux-gnu-gcc", "pip3.12"} {
		if !ValidCommandName(c) {
			t.Errorf("%q should be valid", c)
		}
	}
	for _, c := range []string{"", ".hidden", "-x", "a/b", "a b", "a;b", "a:b", strings.Repeat("a", 129)} {
		if ValidCommandName(c) {
			t.Errorf("%q should be invalid", c)
		}
	}
}
