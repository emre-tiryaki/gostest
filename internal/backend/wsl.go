package backend

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
)

// wslFiles are the programs of the simulated WSL layer; they are the build
// context of its image.
//
//go:embed wsl
var wslFiles embed.FS

// wslSteps are the Dockerfile instructions that make an image look like a
// WSL2 distribution with the default settings. As they end up in the image,
// installing packages on top keeps them, and its ID, which is part of the
// cache key, differs from the base image's. The PATH entry with a space is
// typical for WSL and breaks scripts that do not quote $PATH. uname only
// shadows the real one, which a package upgrade would restore.
const wslSteps = `COPY uname /usr/local/bin/uname
COPY wslpath /usr/bin/wslpath
COPY interop /mnt/c/Windows/System32/cmd.exe
COPY interop /mnt/c/Windows/System32/WindowsPowerShell/v1.0/powershell.exe
COPY interop /mnt/c/Windows/explorer.exe
RUN chmod -R a+rX /mnt/c && chmod 755 /usr/local/bin/uname /usr/bin/wslpath /mnt/c/Windows/System32/cmd.exe /mnt/c/Windows/System32/WindowsPowerShell/v1.0/powershell.exe /mnt/c/Windows/explorer.exe && mkdir -p '/mnt/c/Program Files/PowerShell/7'
ENV WSL_DISTRO_NAME=Ubuntu WSL_INTEROP=/run/WSL/1_interop PATH="${PATH}:/mnt/c/Windows/System32:/mnt/c/Windows:/mnt/c/Windows/System32/WindowsPowerShell/v1.0:/mnt/c/Program Files/PowerShell/7"`

// wslContext returns the build context of wslSteps.
func wslContext() fs.FS {
	sub, err := fs.Sub(wslFiles, "wsl")
	if err != nil {
		panic(err) // the name is a valid constant
	}
	return sub
}

// layerVersion identifies a simulated layer: its steps and the contents of its files.
func layerVersion(steps string, files fs.FS) (string, error) {
	h := sha256.New()
	h.Write([]byte(steps))
	err := fs.WalkDir(files, ".", func(name string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		data, err := fs.ReadFile(files, name)
		h.Write([]byte("\n" + name + "\n"))
		h.Write(data)
		return err
	})
	return hex.EncodeToString(h.Sum(nil)), err
}
