package external

import (
	"log/slog"
	"sync"
	"syscall"
)

// hideProcess stops other processes of this user, such as a provider, from reading the
// orchestrator's environment and memory through /proc. It lasts as long as the orchestrator, and
// a program it starts is not affected.
func hideProcess(log *slog.Logger) {
	hideOnce.Do(func() {
		_, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_SET_DUMPABLE, 0, 0)
		if errno != 0 {
			log.Warn("cannot hide the orchestrator's environment from providers", "err", errno)
		}
	})
}

var hideOnce sync.Once
