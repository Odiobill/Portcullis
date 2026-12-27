package admin

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestPrivateSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin.sock")
	os.WriteFile(path, []byte("existing"), 0600)
	if l, err := Listen(path); err == nil {
		l.Close()
		t.Fatal("overwrote a file")
	}
	if data, _ := os.ReadFile(path); string(data) != "existing" {
		t.Fatal("lost file")
	}
	os.Remove(path)
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	stale.Close()
	l, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0600 {
		t.Fatal(st, err)
	}
	if other, err := Listen(path); err == nil {
		other.Close()
		t.Fatal("replaced active listener")
	}
	handler := func(ctx context.Context, r Request) Reply { return Reply{Result: Result{Command: r.Command}} }
	srv, err := NewServer(handler)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	go srv.Serve(l)
	got, err := Call(t.Context(), path, Request{Command: "status"})
	if err != nil || got.Command != "status" {
		t.Fatal(got, err)
	}
	dir := t.TempDir()
	os.Chmod(dir, 0777)
	if l, err := Listen(filepath.Join(dir, "unsafe.sock")); err == nil {
		l.Close()
		t.Fatal("unsafe directory")
	}
}

func TestCommandRequiresPrivateSessionAndCSRF(t *testing.T) {
	count := 0
	srv, err := NewServer(func(_ context.Context, _ Request) Reply { count++; return Reply{} })
	if err != nil {
		t.Fatal(err)
	}
	login := httptest.NewRecorder()
	srv.Handler.ServeHTTP(login, httptest.NewRequest("GET", "/v1/session", nil))
	cookie := login.Result().Cookies()[0]
	csrf := login.Header().Get("X-CSRF-Token")
	if csrf == "" || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || login.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("insecure session")
	}
	for _, tc := range []struct {
		cookie      bool
		token, body string
		status      int
	}{
		{false, csrf, "{}", 403}, {true, "", "{}", 403}, {true, "bad", "{}", 403},
		{true, csrf, "{\"db_user\":\"arbitrary\"}", 400}, {true, csrf, "{}{}", 400},
		{true, csrf, `{"command":"service delete","selector":"svc-a","dry_run":true,"dry_run":false}`, 400},
		{true, csrf, `{"command":"caddy reload","dry_run":true,"DRY_RUN":false}`, 400},
		{true, csrf, `{"command":"caddy reload","dry_run":null}`, 400},
		{true, csrf, strings.Repeat(" ", 70000) + "{}", 400}, {true, csrf, "{}", 200},
	} {
		r := httptest.NewRequest("POST", "/v1/command", strings.NewReader(tc.body))
		if tc.cookie {
			r.AddCookie(cookie)
		}
		r.Header.Set("X-CSRF-Token", tc.token)
		w := httptest.NewRecorder()
		srv.Handler.ServeHTTP(w, r)
		if w.Code != tc.status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(w.Code)
		}
	}
	if count != 1 {
		t.Fatal(count)
	}
}

func TestClientRefusesNonPrivateSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin.sock")
	l, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	srv, err := NewServer(func(_ context.Context, r Request) Reply { return Reply{Result: Result{Command: r.Command}} })
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	go srv.Serve(l)
	if err := os.Chmod(path, 0666); err != nil {
		t.Fatal(err)
	}
	if _, err := Call(t.Context(), path, Request{Command: "status"}); err == nil {
		t.Fatal("accepted a non-private socket")
	}
}

func TestClientRefusesMismatchedPreview(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin.sock")
	l, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	srv, err := NewServer(func(_ context.Context, r Request) Reply {
		return Reply{Result: Result{Command: r.Command, DryRun: false}}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	go srv.Serve(l)
	if _, err := Call(t.Context(), path, Request{Command: "caddy reload", DryRun: true}); err == nil {
		t.Fatal("reported success despite dry-run mismatch")
	}
}

// Model another control plane between its stale check and bind. Two
// overlapping recoveries must not unlink one another's fresh sockets.
func TestSocketRecoveryRequiresExclusiveStartup(t *testing.T) {
	dir := t.TempDir()
	d, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := syscall.Flock(int(d.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if l, err := Listen(filepath.Join(dir, "admin.sock")); err == nil {
		l.Close()
		t.Fatal("overlapping socket startup")
	}
}
