package process

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func SignalManaged(value string) int {
	fields := strings.Split(value, ",")
	if len(fields) != 4 && len(fields) != 5 {
		return 5
	}
	pid, err := strconv.Atoi(fields[0])
	if err != nil || pid < 2 {
		return 5
	}
	signals := map[string]unix.Signal{"SIGTERM": unix.SIGTERM, "SIGKILL": unix.SIGKILL}
	signal, valid := signals[fields[3]]
	if !valid {
		return 5
	}
	fd, err := unix.PidfdOpen(pid, 0)
	if errors.Is(err, unix.ESRCH) {
		return 0
	}
	if err != nil {
		return 5
	}
	defer unix.Close(fd)
	dir := "/proc/" + strconv.Itoa(pid)
	stat, err := os.ReadFile(dir + "/stat")
	if err != nil {
		return 5
	}
	suffix := string(stat)[strings.LastIndexByte(string(stat), ')')+1:]
	identity := strings.Fields(suffix)
	boot, bootErr := os.ReadFile("/proc/sys/kernel/random/boot_id")
	cmd, cmdErr := os.ReadFile(dir + "/cmdline")
	hash := sha256.Sum256(cmd)
	if bootErr != nil || cmdErr != nil || len(identity) < 20 ||
		strings.TrimSpace(string(boot))+":"+identity[19] != fields[1] ||
		hex.EncodeToString(hash[:]) != fields[2] {
		return 5
	}
	if len(fields) == 5 && (fields[4] == "" ||
		!slices.ContainsFunc(bytes.Split(cmd, []byte{0}), func(arg []byte) bool { return string(arg) == fields[4] })) {
		return 5
	}
	if err := unix.PidfdSendSignal(fd, signal, nil, 0); err != nil && !errors.Is(err, unix.ESRCH) {
		return 5
	}
	return 0
}

func CheckPidfd() int {
	fd, err := unix.PidfdOpen(os.Getpid(), 0)
	if err != nil {
		return 3
	}
	defer unix.Close(fd)
	if unix.PidfdSendSignal(fd, 0, nil, 0) != nil {
		return 3
	}
	return 0
}
