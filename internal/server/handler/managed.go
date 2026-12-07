package handler

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"regexp"
)

var challengePattern = regexp.MustCompile("^[a-f0-9]{64}$")

func exactURI(uri string, next, fallback http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != uri {
			fallback(w, r)
			return
		}
		next(w, r)
	}
}

func managedShutdown(key string, stop func()) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		challenge := r.Header.Get("X-Connie-Challenge")
		mac := hmac.New(sha256.New, []byte(key))
		_, _ = mac.Write([]byte("stop:" + challenge))
		proof, _ := hex.DecodeString(r.Header.Get("X-Connie-Shutdown"))
		if r.Method != http.MethodPost || !ValidManagedChallenge(challenge) || !hmac.Equal(mac.Sum(nil), proof) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		mac.Reset()
		_, _ = mac.Write([]byte("stopping:" + challenge))
		w.Header().Set("X-Connie-Instance", hex.EncodeToString(mac.Sum(nil)))
		w.WriteHeader(http.StatusAccepted)
		stop()
	}
}

func managedHost(w http.ResponseWriter, r *http.Request) {
	mode := os.Getenv("CONNIE_HOST_MODE")
	if mode != "mock" && mode != "real" {
		mode = "unknown"
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]string{"host_mode": mode})
}

// The challenge proves ownership without sending the instance secret to a
// listener occupying the expected port.
func managedHealth(next http.HandlerFunc, key string) http.HandlerFunc {
	if key == "" {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		challenge := r.Header.Get("X-Connie-Challenge")
		if r.Method == http.MethodGet && r.URL.RequestURI() == "/healthz" && ValidManagedChallenge(challenge) {
			mac := hmac.New(sha256.New, []byte(key))
			_, _ = mac.Write([]byte(challenge))
			w.Header().Set("X-Connie-Instance", hex.EncodeToString(mac.Sum(nil)))
		}
		next(w, r)
	}
}

func ValidManagedChallenge(value string) bool { return challengePattern.MatchString(value) }
