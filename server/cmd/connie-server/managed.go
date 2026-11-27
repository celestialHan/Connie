package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"syscall"

	"connie/server"
)

var challengePattern = regexp.MustCompile("^[a-f0-9]{64}$")

// The challenge proves ownership without sending the instance secret to a
// listener occupying the expected port.
func managedHandler(next http.Handler, key string, controls ...func()) http.Handler {
	if key == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		challenge := r.Header.Get("X-Connie-Challenge")
		if r.URL.RequestURI() == "/_connie/shutdown" && len(controls) == 1 {
			mac := hmac.New(sha256.New, []byte(key))
			_, _ = mac.Write([]byte("stop:" + challenge))
			proof, _ := hex.DecodeString(r.Header.Get("X-Connie-Shutdown"))
			if r.Method != http.MethodPost || !challengePattern.MatchString(challenge) || !hmac.Equal(mac.Sum(nil), proof) {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			mac.Reset()
			_, _ = mac.Write([]byte("stopping:" + challenge))
			w.Header().Set("X-Connie-Instance", hex.EncodeToString(mac.Sum(nil)))
			w.WriteHeader(http.StatusAccepted)
			controls[0]()
			return
		}
		if r.Method == http.MethodGet && r.URL.RequestURI() == "/workbench/host.json" {
			mode := os.Getenv("CONNIE_HOST_MODE")
			if mode != "mock" && mode != "real" {
				mode = "unknown"
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_ = json.NewEncoder(w).Encode(map[string]string{"host_mode": mode})
			return
		}
		if r.Method == http.MethodGet && r.URL.RequestURI() == "/healthz" && challengePattern.MatchString(challenge) {
			mac := hmac.New(sha256.New, []byte(key))
			_, _ = mac.Write([]byte(challenge))
			w.Header().Set("X-Connie-Instance", hex.EncodeToString(mac.Sum(nil)))
		}
		next.ServeHTTP(w, r)
	})
}

func managementUtility(args []string) (bool, int) {
	if len(args) != 2 {
		return false, 0
	}
	switch args[0] {
	case "--check-pidfd":
		return true, checkPidfd()
	case "--signal-managed":
		return true, signalManaged(args[1])
	case "--check-config":
		raw, err := os.ReadFile(args[1])
		if err == nil {
			_, err = server.ParseConfig(raw)
		}
		if err != nil {
			return true, 3
		}
		return true, 0
	case "--hold-lock":
		fd, err := syscall.Open(args[1], syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK|syscall.O_WRONLY, 0600)
		if err != nil {
			return true, 3
		}
		defer syscall.Close(fd)
		var info syscall.Stat_t
		if syscall.Fstat(fd, &info) != nil || info.Mode&syscall.S_IFMT != syscall.S_IFREG ||
			info.Uid != uint32(os.Getuid()) || info.Nlink != 1 || syscall.Fchmod(fd, 0600) != nil {
			return true, 3
		}
		if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			return true, 4
		}
		fmt.Fprintln(os.Stdout, "locked")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return true, 0
	default:
		return false, 0
	}
}
