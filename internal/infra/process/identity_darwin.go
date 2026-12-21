package process

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

func Identity(pid int) (string, error) {
	cmd := exec.Command("/bin/ps", "-p", strconv.Itoa(pid), "-o", "stat=", "-o", "lstart=", "-o", "command=")
	cmd.Env = []string{"LC_ALL=C"}
	raw, err := cmd.Output()
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 || strings.HasPrefix(fields[0], "Z") {
		return "", os.ErrNotExist
	}
	value := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(raw)), fields[0]))
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:]), nil
}
