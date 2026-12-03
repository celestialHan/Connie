package server

import (
	"errors"
	"fmt"
	"io"
	"os"

	"connie/internal/pkg/privatefs"
	"connie/internal/pkg/process"
	"connie/internal/pkg/sqlitecheck"
	"connie/internal/server/handler"
)

func managementUtility(args []string) (bool, int) {
	if len(args) != 2 {
		return false, 0
	}
	switch args[0] {
	case "--check-pidfd":
		return true, process.CheckPidfd()
	case "--signal-managed":
		return true, process.SignalManaged(args[1])
	case "--check-sqlite":
		err := sqlitecheck.Check(args[1])
		switch {
		case err == nil:
			return true, 0
		case errors.Is(err, sqlitecheck.ErrLocked):
			return true, 4
		case errors.Is(err, sqlitecheck.ErrDamaged):
			return true, 5
		default:
			return true, 3
		}
	case "--probe-sqlite-write":
		if sqlitecheck.ProbeWrite(args[1]) != nil {
			return true, 3
		}
		return true, 0
	case "--check-config":
		raw, err := os.ReadFile(args[1])
		if err == nil {
			_, err = handler.ParseConfig(raw)
		}
		if err != nil {
			return true, 3
		}
		return true, 0
	case "--hold-lock":
		lock, err := privatefs.Lock(args[1], true)
		if errors.Is(err, privatefs.ErrLocked) {
			return true, 4
		}
		if err != nil {
			return true, 3
		}
		defer lock.Close()
		fmt.Fprintln(os.Stdout, "locked")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return true, 0
	default:
		return false, 0
	}
}
