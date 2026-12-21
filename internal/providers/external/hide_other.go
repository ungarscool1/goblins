//go:build !linux

package external

import "log/slog"

// hideProcess does nothing here: only Linux exposes a process through /proc.
func hideProcess(*slog.Logger) {}
