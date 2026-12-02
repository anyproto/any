//go:build llamacpp && !android && !ios && unix

package indexer

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/hybridgroup/yzma/pkg/loader"
)

// orphanGrace is the test child's wait after its stdin ends, and
// orphanMargin how much longer a test gives it to be gone.
const orphanGrace, orphanMargin = 500 * time.Millisecond, 10 * time.Second

// wedgedChild is an embedder child on its real serve loop, inside a model
// load that never returns: its first llama.cpp library is a FIFO nobody
// writes, so the load blocks in the library's open.
type wedgedChild struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stderr bytes.Buffer // read once exited is closed
	exited chan struct{}
	err    error // set once exited is closed
}

func startWedgedChild(t *testing.T) *wedgedChild {
	t.Helper()
	dir := t.TempDir()
	if err := syscall.Mkfifo(loader.GetLibraryFilename(dir, "ggml"), 0o600); err != nil {
		t.Fatal(err)
	}
	model := filepath.Join(dir, "model.gguf")
	if err := os.WriteFile(model, []byte("gguf"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &wedgedChild{exited: make(chan struct{})}
	c.cmd = exec.Command(os.Args[0], "-test.run=TestEmbedWorkerHelper")
	c.cmd.Env = append(os.Environ(), "ANY_EMBED_WORKER_HELPER=real", "ANY_EVAL_LOCAL_MODEL="+model,
		"ANY_EVAL_LOCAL_LIBDIR="+dir, "ANY_EMBED_WORKER_ORPHAN_GRACE="+orphanGrace.String())
	c.cmd.Stderr = &c.stderr
	var err error
	if c.stdin, err = c.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := c.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		c.err = c.cmd.Wait()
		close(c.exited)
	}()
	t.Cleanup(func() {
		_ = c.cmd.Process.Kill()
		<-c.exited
	})
	return c
}

// endStdin closes the child's stdin and checks that it exits once the
// grace has passed, not before and not long after.
func (c *wedgedChild) endStdin(t *testing.T) {
	t.Helper()
	ended := time.Now()
	_ = c.stdin.Close()
	select {
	case <-c.exited:
	case <-time.After(orphanGrace + orphanMargin):
		t.Fatalf("the child is still there %s after its stdin ended", orphanGrace+orphanMargin)
	}
	if took := time.Since(ended); took < orphanGrace {
		t.Fatalf("the child exited %s after its stdin ended, inside the %s grace: %v\n%s", took, orphanGrace, c.err, c.stderr.String())
	}
}

// A child whose stdin ends as it starts, its server gone, exits once the
// grace has passed, although its model load never returns.
func TestEmbedWorkerChild_ExitsWhenStdinEndsBeforeAWedgedLoad(t *testing.T) {
	startWedgedChild(t).endStdin(t)
}

// A child inside a model load that never returns watches its stdin: it
// stays while the stdin is open, and exits a grace after it ends.
func TestEmbedWorkerChild_WatchesStdinThroughAWedgedLoad(t *testing.T) {
	c := startWedgedChild(t)
	select {
	case <-c.exited:
		t.Fatalf("the child ended with its stdin open: %v\n%s", c.err, c.stderr.String())
	case <-time.After(2 * orphanGrace):
	}
	c.endStdin(t)
}
