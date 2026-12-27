// Package buildinfo contains the identity embedded in each Portcullis
// executable. Plain go builds never claim to be a tagged release.
package buildinfo

// Set by the Go linker with -X. Revision is the full Git commit.
var (
	Version  = "dev"
	Revision = "unknown"
)
