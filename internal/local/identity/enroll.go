package identity

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"connie/internal/pkg/privatefs"
)

//go:embed enroll.html
var enrollmentPage []byte

// Enroll runs in the user's terminal. No long-lived HTTP or IPC route can enroll
// a key. The browser keeps the random URL fragment out of HTTP request paths.
func Enroll(ctx context.Context, home string, terminal io.Writer) error {
	if err := privatefs.CheckDirectory(filepath.Join(home, "config")); err != nil {
		return errors.New("run connie up before binding a passkey")
	}
	if _, err := os.Lstat(passkeyPath(home)); !errors.Is(err, os.ErrNotExist) {
		return errors.New("approval passkey already configured or inaccessible")
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()
	origin := "http://localhost:" + strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	token := ID()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	done := make(chan struct{}, 1)
	handler, err := enrollmentHandler(ctx, home, origin, token, done)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: handler, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 5 * time.Second}
	defer srv.Close()
	stopped := make(chan error, 1)
	go func() { stopped <- srv.Serve(ln) }()
	fmt.Fprintf(terminal, "Open this private link within two minutes. Do not share it.\n%s/#%s\n", origin, token)
	select {
	case <-done:
		shutdown, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		return srv.Shutdown(shutdown)
	case <-ctx.Done():
		return ctx.Err()
	case err := <-stopped:
		return err
	}
}

func enrollmentHandler(ctx context.Context, home, origin, token string, done chan<- struct{}) (http.Handler, error) {
	rp, err := relyingParty(origin)
	if err != nil {
		return nil, err
	}
	user := approver{Handle: []byte(ID())}
	options, session, err := rp.BeginRegistration(user)
	if err != nil {
		return nil, err
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		if ctx.Err() != nil || "http://"+r.Host != origin {
			w.WriteHeader(403)
			return
		}
		if r.Method == "GET" && r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(enrollmentPage)
			return
		}
		if r.Method != "POST" || r.Header.Get("Origin") != origin || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			w.WriteHeader(403)
			return
		}
		switch r.URL.Path {
		case "/begin":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(options)
		case "/finish":
			r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
			cred, err := rp.FinishRegistration(user, *session, r)
			if err != nil || !cred.Flags.UserVerified || ctx.Err() != nil {
				w.WriteHeader(403)
				return
			}
			enrolled := user
			enrolled.Credential = *cred
			if saveApprover(home, enrolled) != nil {
				w.WriteHeader(409)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			done <- struct{}{}
		default:
			w.WriteHeader(404)
		}
	}), nil
}
