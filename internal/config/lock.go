package config

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const lockPollInterval = 50 * time.Millisecond

// Lock takes a lock that all oodle processes with the same config file share.
// The lock is on a separate file, because Save replaces the config file. The
// operating system releases the lock when a process stops.
func Lock(ctx context.Context) (unlock func(), err error) {
	path, err := ConfigPath()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("creating config directory: %w", err)
	}
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening config lock: %w", err)
	}
	for {
		locked, err := tryLockFile(f)
		if err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("locking config: %w", err)
		}
		if locked {
			return func() { _ = f.Close() }, nil
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, fmt.Errorf("waiting for config lock: %w", ctx.Err())
		case <-time.After(lockPollInterval):
		}
	}
}
