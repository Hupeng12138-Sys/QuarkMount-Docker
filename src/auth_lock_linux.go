package main

import (
	"errors"
	"golang.org/x/sys/unix"
	"os"
	"time"
)

func lockAdminFile(folder string) (func(), error) {
	dir, e := os.OpenRoot(folder)
	if e != nil {
		return nil, e
	}
	defer dir.Close()
	f, e := dir.OpenFile(".admin-auth.lock", os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		e = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if e == nil {
			return func() { _ = unix.Flock(int(f.Fd()), unix.LOCK_UN); f.Close() }, nil
		}
		if !errors.Is(e, unix.EWOULDBLOCK) && !errors.Is(e, unix.EAGAIN) || time.Now().After(deadline) {
			f.Close()
			return nil, e
		}
		time.Sleep(20 * time.Millisecond)
	}
}
