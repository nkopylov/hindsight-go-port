package apiserver

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"github.com/nkopylov/hindsight-go-port/internal/config"
)

// envDaemonChild marks a server that is already in the background; hindsight-embed sets it for the one it starts.
const envDaemonChild = "_HINDSIGHT_DAEMON_CHILD"

// daemonize starts the same command in a session of its own, its output appended to the daemon log.
func daemonize(args, environ []string, st *config.StaticConfig) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	var path string
	if st.DaemonLog != nil {
		path = *st.DaemonLog
	} else {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		path = filepath.Join(home, ".hindsight", "daemon.log")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	log, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o666)
	if err != nil {
		return err
	}
	defer func() { _ = log.Close() }()
	cmd := exec.Command(exe, args...)
	cmd.Env = append(environ[:len(environ):len(environ)], envDaemonChild+"=1", "HINDSIGHT_API_DAEMON_LOG="+path)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd.Start()
}
