package main

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"syscall"
	"time"
)

const defaultStdinWriteTimeout = 30 * time.Second

// deadlinePipe wraps the runner's non-blocking write end of the agent's stdin
// pipe so every write has a bounded deadline (12 Part 6 R1) and Stop can close
// the write end immediately without taking the append lock.
type deadlinePipe struct {
	w         *os.File
	closeOnce sync.Once
}

func newAgentStdinPipe() (readEnd *os.File, writeEnd *deadlinePipe, err error) {
	var fds [2]int
	if err := syscall.Pipe(fds[:]); err != nil {
		return nil, nil, fmt.Errorf("create stdin pipe: %w", err)
	}
	syscall.CloseOnExec(fds[0])
	syscall.CloseOnExec(fds[1])
	if err := syscall.SetNonblock(fds[1], true); err != nil {
		syscall.Close(fds[0])
		syscall.Close(fds[1])
		return nil, nil, fmt.Errorf("set stdin pipe nonblock: %w", err)
	}
	readEnd = os.NewFile(uintptr(fds[0]), "agent-stdin-r")
	writeEnd = &deadlinePipe{w: os.NewFile(uintptr(fds[1]), "agent-stdin-w")}
	return readEnd, writeEnd, nil
}

// WriteAll writes all of p within timeout, returning an error on timeout,
// short write, or closed pipe.
func (p *deadlinePipe) WriteAll(data []byte, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = defaultStdinWriteTimeout
	}
	if err := p.w.SetWriteDeadline(time.Now().Add(timeout)); err != nil {
		return err
	}
	total := 0
	for total < len(data) {
		n, err := p.w.Write(data[total:])
		total += n
		if err != nil {
			return err
		}
		if n == 0 {
			return errors.New("short write to agent stdin")
		}
	}
	return nil
}

// Close closes the runner's end of the agent's stdin pipe, immediately
// unblocking any in-flight WriteAll without taking any lock held by WriteAll.
func (p *deadlinePipe) Close() error {
	var err error
	p.closeOnce.Do(func() {
		err = p.w.Close()
	})
	return err
}
