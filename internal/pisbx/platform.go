//go:build darwin || linux

package pisbx

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"
)

func isTerminal(file *os.File) bool {
	var state syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), terminalRequest, uintptr(unsafe.Pointer(&state)))
	return errno == 0
}

// Serialize state changes across CLI invocations while allowing stop and
// collect to run during an interactive pi session.
func (a *app) withLock(action func() error) error {
	file, err := os.OpenFile(filepath.Join(a.home, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	for {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return action()
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return fmt.Errorf("lock %s state: %w", a.template.cli(), err)
		}
		select {
		case <-a.ctx.Done():
			return a.ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// Hold this lock for the lifetime of an interactive pi process. Operations
// that need exclusive access to the sandbox also take this lock.
func (a *app) lockSession(name string) (*os.File, error) {
	file, err := os.OpenFile(filepath.Join(a.home, ".session-"+name), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("sandbox %s has an active %s session; exit the session first", name, a.template.displayName)
		}
		return nil, fmt.Errorf("lock sandbox %s session: %w", name, err)
	}
	return file, nil
}
