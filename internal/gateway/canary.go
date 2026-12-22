package gateway

import (
	"errors"
	"net"
	"time"
)

// ServeCanary accepts connections on the canary port and closes them. Network policies forbid
// workloads to reach that port, so one that can connect knows that its policy is not in
// force. It returns when the listener is closed or keeps failing.
func ServeCanary(ln net.Listener) error {
	failures := 0
	for {
		c, err := ln.Accept()
		if err == nil {
			failures = 0
			_ = c.Close()
			continue
		}
		// Running out of file descriptors, for one, passes.
		if failures++; errors.Is(err, net.ErrClosed) || failures > 100 {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
}
