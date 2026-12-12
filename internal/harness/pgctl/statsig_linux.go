package pgctl

import (
	"fmt"
	"io/fs"
	"syscall"
)

func statSig(info fs.FileInfo) (string, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", false
	}
	return fmt.Sprintf("%o %d %d %d %d.%d %d.%d", info.Mode(), st.Dev, st.Ino, st.Size,
		st.Mtim.Sec, st.Mtim.Nsec, st.Ctim.Sec, st.Ctim.Nsec), true
}
