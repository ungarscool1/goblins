package external

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/sdk/protocol"
)

const maxMessage = protocol.MaxMessageBytes

// answer is how a call ended, with every item it streamed.
type answer struct {
	result json.RawMessage
	items  []json.RawMessage
	err    *protocol.Error
}

type pending struct {
	done  chan answer
	items []json.RawMessage
	size  int
	// overdue kills the process if an abandoned call never ends.
	overdue *time.Timer
}

// conn is one running process. It ends once, for one reason, and is never reused.
type conn struct {
	name string
	cmd  *exec.Cmd
	lim  limits

	stdin  io.WriteCloser
	stdout io.ReadCloser
	out    chan []byte

	mu     sync.Mutex
	next   int64
	calls  map[int64]*pending
	reaped bool
	cause  error

	// dead is closed when the process is gone; err then says why, and died when.
	dead chan struct{}
	err  error
	died time.Time
}

func (c *conn) failure(kind core.ErrorKind, format string, args ...any) error {
	return core.Errorf(kind, "external.process", "provider %q %s", c.name,
		fmt.Sprintf(format, args...))
}

// run takes over a started process.
func (c *conn) run() {
	go c.write()
	go c.read()
}

func (c *conn) write() {
	for {
		select {
		case <-c.dead:
			return
		case line := <-c.out:
			// A failed write means the process is going, which read finds out and explains.
			if _, err := c.stdin.Write(line); err != nil {
				return
			}
		}
	}
}

// read receives until the process ends or breaks the protocol, then buries it.
func (c *conn) read() {
	r := bufio.NewReaderSize(c.stdout, 64<<10)
	var err error
	for err == nil {
		var line []byte
		if line, err = readLine(r, c.lim.maxMessage); err == nil {
			err = c.receive(line)
		}
	}
	if errors.Is(err, errTooLong) {
		c.abort(c.failure(core.KindInternal, "sent a message over %d bytes, and was stopped",
			c.lim.maxMessage))
	}
	var broken *core.Error
	if errors.As(err, &broken) {
		c.abort(broken)
	}
	c.kill()
	c.mu.Lock()
	c.reaped = true
	c.mu.Unlock()
	werr := c.cmd.Wait()

	c.mu.Lock()
	defer c.mu.Unlock()
	c.died = time.Now()
	c.err = c.cause
	if c.err == nil {
		status := "with status 0"
		if werr != nil {
			status = "with " + werr.Error()
		}
		c.err = c.failure(core.KindTransient, "stopped unexpectedly, %s; its log says more",
			status)
	}
	for _, p := range c.calls {
		if p.overdue != nil {
			p.overdue.Stop()
		}
	}
	close(c.dead)
}

var errTooLong = errors.New("line too long")

// readLine returns one line without its end, never holding more than limit bytes.
func readLine(r *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(line)+len(part) > limit {
			return nil, errTooLong
		}
		line = append(line, part...)
		if err == nil {
			return bytes.TrimSpace(line), nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
	}
}

func (c *conn) violation(format string, args ...any) error {
	return c.failure(core.KindInternal, "broke the protocol, and was stopped: "+format, args...)
}

func (c *conn) receive(line []byte) error {
	if len(line) == 0 {
		return nil
	}
	var m protocol.Message
	if err := json.Unmarshal(line, &m); err != nil || m.JSONRPC != "2.0" {
		return c.violation("its output is not JSON-RPC, one message per line " +
			"(anything else belongs on standard error)")
	}
	switch {
	case m.Method == protocol.MethodPartial && m.ID == nil:
		return c.partial(m.Params)
	case m.Method != "" && m.ID != nil:
		return c.violation("it called %s, and a provider only answers", clean(m.Method, 60))
	case m.Method != "":
		return nil // a notification from a later protocol
	case m.ID == nil || (m.Error == nil) == (m.Result == nil):
		return c.violation("an answer needs an id, and either a result or an error")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.calls[*m.ID]
	if !ok {
		return c.violation("it answered call %d, which is not running", *m.ID)
	}
	delete(c.calls, *m.ID)
	if p.overdue != nil {
		p.overdue.Stop()
		return nil
	}
	p.done <- answer{result: m.Result, items: p.items, err: m.Error}
	return nil
}

func (c *conn) partial(raw json.RawMessage) error {
	var in protocol.PartialParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return c.violation("unreadable partial answer")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.calls[in.ID]
	if !ok {
		return c.violation("a partial answer to call %d, which is not running", in.ID)
	}
	p.size += len(raw)
	if len(p.items)+len(in.Items) > protocol.MaxItems || p.size > protocol.MaxStreamBytes {
		return c.violation("an answer has over %d items or %d bytes", protocol.MaxItems,
			protocol.MaxStreamBytes)
	}
	if p.overdue == nil {
		p.items = append(p.items, in.Items...)
	}
	return nil
}

// call sends one request and waits for its answer, for as long as ctx allows.
func (c *conn) call(ctx context.Context, method string, params any) (answer, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return answer{}, core.Wrap(core.KindInternal, "external.call", err)
	}
	p := &pending{done: make(chan answer, 1)}
	c.mu.Lock()
	c.next++
	id := c.next
	c.calls[id] = p
	c.mu.Unlock()
	line, err := encode(protocol.Message{ID: &id, Method: method, Params: raw})
	if err != nil || len(line) > protocol.MaxRequestBytes {
		c.forget(id)
		return answer{}, core.Errorf(core.KindInvalid, "external.call",
			"%s for provider %q is too large to send", method, c.name)
	}
	select {
	case c.out <- line:
	case <-c.dead:
		return answer{}, c.err
	case <-ctx.Done():
		c.forget(id)
		return answer{}, ctx.Err()
	}
	select {
	case a := <-p.done:
		return a, nil
	case <-c.dead:
		// The answer may have come just before the end.
		select {
		case a := <-p.done:
			return a, nil
		default:
			return answer{}, c.err
		}
	case <-ctx.Done():
		c.abandon(id, method)
		return answer{}, ctx.Err()
	}
}

func (c *conn) forget(id int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.calls, id)
}

// abandon tells the provider to stop a call. One that does not is stuck, and gets replaced.
func (c *conn) abandon(id int64, method string) {
	c.mu.Lock()
	p, ok := c.calls[id]
	if ok {
		p.items = nil
		p.overdue = time.AfterFunc(c.lim.cancelGrace, func() {
			c.abort(c.failure(core.KindTimeout, "did not stop %s when asked, and was killed",
				method))
		})
	}
	c.mu.Unlock()
	if !ok {
		return
	}
	raw, _ := json.Marshal(protocol.CancelParams{ID: id})
	line, err := encode(protocol.Message{Method: protocol.MethodCancel, Params: raw})
	if err != nil {
		return
	}
	select {
	case c.out <- line:
	default: // it is not even reading, so the timer settles it
	}
}

// heartbeat finds a process that hangs while nobody is waiting for it. While a call runs, the
// call's own deadline does.
func (c *conn) heartbeat() {
	t := time.NewTicker(c.lim.pingEvery)
	defer t.Stop()
	for {
		select {
		case <-c.dead:
			return
		case <-t.C:
		}
		c.mu.Lock()
		busy := len(c.calls) > 0
		c.mu.Unlock()
		if busy {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), c.lim.pingWait)
		_, err := c.call(ctx, protocol.MethodPing, struct{}{})
		cancel()
		if errors.Is(err, context.DeadlineExceeded) {
			c.abort(c.failure(core.KindTimeout, "did not answer a ping within %s, and was killed",
				c.lim.pingWait))
		}
	}
}

// close asks the process to stop, by ending its input, and insists after a while.
func (c *conn) close() {
	c.mu.Lock()
	if c.cause == nil {
		c.cause = c.failure(core.KindTransient, "is stopped")
	}
	c.mu.Unlock()
	_ = c.stdin.Close()
	t := time.NewTimer(c.lim.stopGrace)
	defer t.Stop()
	select {
	case <-c.dead:
		return
	case <-t.C:
	}
	c.kill()
	_ = c.stdout.Close()
	<-c.dead
}

// abort ends the process for a reason, of which the first is kept.
func (c *conn) abort(cause error) {
	c.mu.Lock()
	if c.cause == nil {
		c.cause = cause
	}
	c.mu.Unlock()
	c.kill()
	// A descendant that left the process group could keep the pipe open.
	_ = c.stdout.Close()
}

// kill ends the process group. Once the process is reaped its number can belong to another.
func (c *conn) kill() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.reaped {
		_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
	}
}

func encode(m protocol.Message) ([]byte, error) {
	m.JSONRPC = "2.0"
	line, err := json.Marshal(m)
	return append(line, '\n'), err
}
