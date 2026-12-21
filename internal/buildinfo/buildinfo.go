// Package buildinfo carries the release version stamped at build time.
//
// Release builds set it with:
//
//	go build -ldflags "-X inpartner-lms/internal/buildinfo.Version=v1.0.1"
//
// The stamped value is the authoritative release identity: a VERSION file
// in the release directory can be stale or edited, so the server only falls
// back to it for unstamped ("dev") builds. APP_VERSION remains an explicit
// operator override (restore drill). deploy-release.sh refuses artifacts
// whose stamp disagrees with the version being deployed.
package buildinfo

// Version is the build-time release version; "dev" for unstamped builds.
var Version = "dev"
