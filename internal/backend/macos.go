package backend

import (
	"embed"
	"fmt"
	"io/fs"
)

// macosFiles build and make up the simulated macOS; they are the build
// context of its image.
//
//go:embed macos
var macosFiles embed.FS

// macosSteps returns the Dockerfile instructions that install Darling
// (https://github.com/darlinghq/darling), which runs the userland of macOS
// without a virtual machine, and make its shell the /bin/sh of the image, so
// that commands run as in any other image. DARLING_NONROOT needs a user other
// than root and no added capability
// (https://github.com/darlinghq/darling/blob/master/ci/DOCKERHUB.md).
//
// Commands run as uid, the user's own, to be able to read the working
// directory. shortcut: rootless podman maps it to another user, who cannot
// read files without permissions for others; pass --userns=keep-id then.
func macosSteps(uid int) string {
	if uid <= 0 {
		uid = 1000
	}
	return fmt.Sprintf(`ENV DARLING_NONROOT=1 DPREFIX=/home/gostest/.darling
COPY . /tmp/gostest/
RUN bash /tmp/gostest/install %d && rm -rf /tmp/gostest
USER gostest
WORKDIR /`, uid)
}

// macosContext returns the build context of macosSteps.
func macosContext() fs.FS {
	sub, err := fs.Sub(macosFiles, "macos")
	if err != nil {
		panic(err) // the name is a valid constant
	}
	return sub
}
