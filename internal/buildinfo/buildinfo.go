// Package buildinfo holds the version this binary was built as. Release
// builds set it with
//
//	-ldflags "-X github.com/MichalOndrejka/conduit/internal/buildinfo.Version=1.2.3"
//
// (see the Dockerfile and .github/workflows/release.yml); any other build
// reports "dev".
package buildinfo

// Version is the release version without a leading "v", or "dev".
var Version = "dev"
