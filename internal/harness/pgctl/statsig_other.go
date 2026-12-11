//go:build !darwin && !linux

package pgctl

import "io/fs"

// statSig is unsupported here, so TemplateKey hashes contents on every call.
func statSig(fs.FileInfo) (string, bool) { return "", false }
