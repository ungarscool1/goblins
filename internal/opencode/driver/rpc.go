package driver

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"strconv"

	"github.com/ungarscool1/goblins/internal/core"
)

// What OpenCode may print. A line can hold a whole file, before and after an edit.
const (
	maxLine  = 16 << 20
	maxTotal = 2 << 30
)

// message is any JSON-RPC message: a request has a method and an ID, a notification only a
// method, and a response only an ID.
type message struct {
	Version string         `json:"jsonrpc"`
	ID      jsontext.Value `json:"id,omitzero"`
	Method  string         `json:"method,omitzero"`
	Params  jsontext.Value `json:"params,omitzero"`
	Result  jsontext.Value `json:"result,omitzero"`
	Error   *rpcError      `json:"error,omitzero"`
}

type rpcError struct {
	Code    int            `json:"code"`
	Message string         `json:"message"`
	Data    jsontext.Value `json:"data,omitzero"`
}

// failure is the part of an error's data that says what went wrong.
type failure struct {
	Name         string  `json:"errorName"`
	Status       int     `json:"status"`
	RetryAfterMs float64 `json:"retryAfterMs"`
}

// JavaScript cuts text between the two halves of an emoji, which leaves invalid UTF-8. A name
// that appears twice stays an error, as only one of the two would be checked.
var lenient = json.JoinOptions(jsontext.AllowInvalidUTF8(true))

func decode(b jsontext.Value, into any) error {
	if len(b) == 0 {
		return errors.New("missing")
	}
	return json.Unmarshal(b, into, lenient)
}

func marshal(v any) (jsontext.Value, error) {
	b, err := json.Marshal(v, lenient)
	return b, core.Wrap(core.KindInternal, op, err)
}

// conn exchanges messages with OpenCode. Its goroutines end when ctx does and the pipes close.
type conn struct {
	in   chan message
	out  chan []byte
	last int
	// ended is closed when nothing more will come, and err says why.
	ended chan struct{}
	err   error
}

func newConn(ctx context.Context, from io.Reader, to io.Writer) *conn {
	c := &conn{in: make(chan message), out: make(chan []byte), ended: make(chan struct{})}
	go func() {
		defer close(c.ended)
		c.err = c.read(ctx, from)
	}()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case b := <-c.out:
				// If OpenCode is gone, reading fails too, and says more.
				_, _ = to.Write(b)
			}
		}
	}()
	return c
}

func (c *conn) read(ctx context.Context, from io.Reader) error {
	lines := bufio.NewScanner(io.LimitReader(from, maxTotal))
	lines.Buffer(nil, maxLine)
	for lines.Scan() {
		if len(lines.Bytes()) == 0 {
			continue
		}
		var m message
		if err := decode(lines.Bytes(), &m); err != nil || m.Version != "2.0" {
			return core.Errorf(core.KindInternal, op, "OpenCode printed a line that is not ACP")
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case c.in <- m:
		}
	}
	if errors.Is(lines.Err(), bufio.ErrTooLong) {
		return core.Errorf(core.KindInternal, op, "OpenCode printed a line above %d MiB",
			maxLine>>20)
	}
	return errStopped
}

// errStopped says that OpenCode's output ended, because it exited or printed too much.
var errStopped = errors.New("OpenCode stopped")

func (c *conn) receive(ctx context.Context) (message, error) {
	select {
	case <-ctx.Done():
		return message{}, context.Cause(ctx)
	case m := <-c.in:
		return m, nil
	case <-c.ended:
		return message{}, c.err
	}
}

func (c *conn) send(ctx context.Context, m message) error {
	m.Version = "2.0"
	b, err := marshal(m)
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case c.out <- append(b, '\n'):
		return nil
	}
}

func (c *conn) notify(ctx context.Context, method string, params any) error {
	b, err := marshal(params)
	if err != nil {
		return err
	}
	return c.send(ctx, message{Method: method, Params: b})
}

// request sends a request and returns the ID its response will have.
func (c *conn) request(ctx context.Context, method string, params any) (string, error) {
	c.last++
	id := strconv.Itoa(c.last)
	b, err := marshal(params)
	if err != nil {
		return "", err
	}
	return id, c.send(ctx, message{ID: jsontext.Value(id), Method: method, Params: b})
}
