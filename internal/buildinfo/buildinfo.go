// Package buildinfo carries the release version stamped at build time.
//
// Release builds set it with:
//
//	go build -ldflags "-X inpartner-lms/internal/buildinfo.Version=v1.0.1"
//
// deploy-release.sh also writes a VERSION file into the release directory
// and the server prefers APP_VERSION / APP_VERSION_FILE over this value, so
// the /healthz identity always matches the deployed release directory even
// when the artifact was built without ldflags.
package buildinfo

// Version is the build-time release version; "dev" for unstamped builds.
var Version = "dev"
