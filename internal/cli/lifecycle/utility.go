package lifecycle

import (
	"errors"
	"fmt"
	"io"
	"os"

	"connie/internal/infra/privatefs"
	"connie/internal/infra/process"
	"connie/internal/infra/sqlitecheck"
	"connie/internal/server"
)

// RunUtility handles both top-level and server-prefixed instance commands.
func RunUtility(args []string) (bool, int) {
	if len(args) == 0 {
		return false, 0
	}
	var run func(argument string) int
	switch args[0] {
	case "--check-pidfd":
		run = func(argument string) int { return process.CheckPidfd() }
	case "--signal-managed":
		run = process.SignalManaged
	case "--check-sqlite":
		run = checkSQLite
	case "--probe-sqlite-write":
		run = probeSQLiteWrite
	case "--check-config":
		run = checkServerConfig
	case "--hold-lock":
		run = holdLock
	default:
		return false, 0
	}
	if len(args) != 2 {
		return true, 1
	}
	return true, run(args[1])
}

func checkSQLite(path string) int {
	err := sqlitecheck.Check(path)
	switch {
	case err == nil:
		return 0
	case errors.Is(err, sqlitecheck.ErrLocked):
		return 4
	case errors.Is(err, sqlitecheck.ErrDamaged):
		return 5
	default:
		return 3
	}
}

func probeSQLiteWrite(path string) int {
	if sqlitecheck.ProbeWrite(path) != nil {
		return 3
	}
	return 0
}

func checkServerConfig(path string) int {
	raw, err := os.ReadFile(path)
	if err == nil {
		_, err = server.ParseConfig(raw)
	}
	if err != nil {
		return 3
	}
	return 0
}

func holdLock(path string) int {
	lock, err := privatefs.Lock(path, true)
	if errors.Is(err, privatefs.ErrLocked) {
		return 4
	}
	if err != nil {
		return 3
	}
	defer lock.Close()
	fmt.Fprintln(os.Stdout, "locked")
	_, _ = io.Copy(io.Discard, os.Stdin)
	return 0
}
