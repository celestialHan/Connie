package process

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"strconv"
	"strings"
)

func Identity(pid int) (string, error) {
	dir := "/proc/" + strconv.Itoa(pid)
	stat, err := os.ReadFile(dir + "/stat")
	if err != nil {
		return "", err
	}
	end := strings.LastIndexByte(string(stat), ')')
	fields := strings.Fields(string(stat[end+1:]))
	if end < 0 || len(fields) < 20 || fields[0] == "Z" {
		return "", os.ErrNotExist
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	command, err := os.ReadFile(dir + "/cmdline")
	if err != nil {
		return "", err
	}
	if len(command) == 0 {
		return "", errors.New("missing command identity")
	}
	sum := sha256.Sum256(command)
	return strings.TrimSpace(string(boot)) + ":" + fields[19] + ":" + hex.EncodeToString(sum[:]), nil
}
