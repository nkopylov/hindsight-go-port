package binding

import (
	"bytes"
	"io"
	"os"
	"syscall"
)

// spoolThreshold is Starlette's: a smaller body stays in memory.
const spoolThreshold = 1024 * 1024

// spool reads the body into memory, or past spoolThreshold into a temporary file that is mapped, so the pages of an
// upload are the kernel's to drop. The body is valid until the returned func runs.
func spool(r io.Reader) ([]byte, func(), error) {
	var head bytes.Buffer
	if _, err := io.CopyN(&head, r, spoolThreshold); err == io.EOF {
		return head.Bytes(), func() {}, nil
	} else if err != nil {
		return nil, nil, err
	}
	f, err := os.CreateTemp("", "hindsight-upload-*")
	if err != nil { // no place for files
		body, err := io.ReadAll(io.MultiReader(&head, r))
		return body, func() {}, err
	}
	defer func() { _ = f.Close() }()
	if err := os.Remove(f.Name()); err != nil {
		return nil, nil, err
	}
	n, err := io.Copy(f, io.MultiReader(&head, r))
	if err != nil {
		return nil, nil, err
	}
	body, err := syscall.Mmap(int(f.Fd()), 0, int(n), syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		return nil, nil, err
	}
	return body, func() { _ = syscall.Munmap(body) }, nil
}
