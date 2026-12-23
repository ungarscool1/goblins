package driver

import (
	"bytes"
	"io"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
)

type process struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr *tail
	end    sync.Once
}

func start(command []string, dir string, env []string) (*process, error) {
	if len(command) == 0 {
		return nil, core.Errorf(core.KindInvalid, op, "no command to run")
	}
	p := &process{cmd: exec.Command(command[0], command[1:]...), stderr: &tail{}}
	p.cmd.Dir, p.cmd.Env, p.cmd.Stderr = dir, env, p.stderr
	// OpenCode starts a server of its own, which must not outlive it.
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	p.cmd.WaitDelay = time.Second
	var err error
	if p.stdin, err = p.cmd.StdinPipe(); err != nil {
		return nil, core.Wrap(core.KindInternal, op, err)
	}
	if p.stdout, err = p.cmd.StdoutPipe(); err != nil {
		return nil, core.Wrap(core.KindInternal, op, err)
	}
	if err = p.cmd.Start(); err != nil {
		return nil, core.Errorf(core.KindUnsupported, op, "OpenCode cannot be started: %v", err)
	}
	return p, nil
}

func (p *process) kill() {
	p.end.Do(func() {
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		_ = p.cmd.Wait()
	})
}

// explain says why OpenCode stopped by itself. Its own words are quoted, never printed as they
// are: the driver's output is read as events, and they could imitate one.
func (p *process) explain(token core.Secret) error {
	p.kill()
	said := scrub(p.stderr.String(), token)
	return core.Errorf(core.KindInternal, op, "OpenCode stopped (%s), after printing %q",
		p.cmd.ProcessState, said[max(0, len(said)-maxSaid):])
}

// tail keeps the end of what OpenCode writes to its standard error.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

const (
	// maxTail is far more than what is shown, so that a token cut in two at its start, which
	// scrub would miss, is never in the part shown.
	maxTail = 256 << 10
	maxSaid = 2000
)

func (t *tail) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, b[max(0, len(b)-maxTail):]...)
	t.buf = t.buf[max(0, len(t.buf)-maxTail):]
	return len(b), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(bytes.ToValidUTF8(t.buf, []byte("?")))
}
