// Package version is the Hindsight release the port answers as; clients gate features on it.
package version

// API is the version /version, /health/live and the user agent report.
const API = "1.4.1"

// Build is the port's own release, set at link time with -X; source builds report "dev".
var Build = "dev"
