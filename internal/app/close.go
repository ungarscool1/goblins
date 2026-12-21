package app

import (
	"io"
	"sync"

	"github.com/ungarscool1/goblins/internal/core"
)

// closers lists the providers holding something to release, such as a process.
func closers(built map[string]core.Provider) []io.Closer {
	var out []io.Closer
	for _, p := range built {
		if c, ok := p.(io.Closer); ok {
			out = append(out, c)
		}
	}
	return out
}

// Close stops what Build started. Call it once nothing uses the providers any more.
func (s *System) Close() {
	var wg sync.WaitGroup
	for _, c := range s.closers {
		wg.Go(func() { _ = c.Close() })
	}
	wg.Wait()
}
