package admin

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"portcullis/control-plane/internal/session"
)

const cookieName = "portcullis_local"
const csrfHeader = "X-CSRF-Token"
const baseURL = "http://portcullis.local/v1/"

// NewServer is served exclusively on Listen's owner-only Unix socket.
// An ephemeral signing key keeps dashboard and CLI sessions independent.
func NewServer(execute func(context.Context, Request) Reply) (*http.Server, error) {
	sessions, err := session.NewManager(rand.Text()+rand.Text(), time.Minute)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/session", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		now := time.Now()
		token, expiry, err := sessions.Create(now)
		if err != nil {
			w.WriteHeader(500)
			return
		}
		csrf, err := sessions.CSRFToken(token, now)
		if err != nil {
			w.WriteHeader(500)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: cookieName, Value: token, Path: "/v1/", HttpOnly: true, SameSite: http.SameSiteStrictMode, Expires: expiry})
		w.Header().Set(csrfHeader, csrf)
	})
	mux.HandleFunc("POST /v1/command", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		cookie, err := r.Cookie(cookieName)
		if err != nil || sessions.VerifyCSRF(cookie.Value, r.Header.Get(csrfHeader), time.Now()) != nil {
			w.WriteHeader(403)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
		var req Request
		if err != nil || !decodeCommand(body, &req) {
			w.WriteHeader(400)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(execute(ctx, req))
	})
	return &http.Server{
		Handler:        mux,
		ReadTimeout:    10 * time.Second,
		WriteTimeout:   3 * time.Minute,
		IdleTimeout:    15 * time.Second,
		MaxHeaderBytes: 8192,
	}, nil
}

// The default JSON decoder silently merges duplicate keys and ignores
// null booleans. A mutation must have exactly one interpretation, especially
// for dry_run. The bounded request is flat except for the list of domains.
func decodeCommand(body []byte, req *Request) bool {
	d := json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()
	if d.Decode(req) != nil || d.Decode(new(any)) != io.EOF {
		return false
	}

	d = json.NewDecoder(bytes.NewReader(body))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool)
	for d.More() {
		tok, err := d.Token()
		key, ok := tok.(string)
		if err != nil || !ok || seen[key] || strings.Trim(key, "abcdefghijklmnopqrstuvwxyz_") != "" {
			return false
		}
		seen[key] = true
		var value json.RawMessage
		if d.Decode(&value) != nil || string(value) == "null" {
			return false
		}
	}
	return true
}

// Call establishes a short-lived session per invocation. Never follow
// redirects, consult HTTP proxy settings, or retry a mutation.
func Call(ctx context.Context, path string, req Request) (Reply, error) {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dialOwner(ctx, path)
	}}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Transport: tr, Timeout: 3 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	login, _ := http.NewRequestWithContext(ctx, "GET", baseURL+"session", nil)
	res, err := client.Do(login)
	if err != nil {
		return Reply{}, errors.New("cannot connect to the local admin socket, check the control plane and socket permissions")
	}
	res.Body.Close()
	cookies := res.Cookies()
	csrf := res.Header.Get(csrfHeader)
	if res.StatusCode != 200 || len(cookies) != 1 || cookies[0].Name != cookieName || csrf == "" {
		return Reply{}, errors.New("admin session unavailable")
	}
	body, err := json.Marshal(req)
	if err != nil || len(body) > 64<<10 {
		return Reply{}, errors.New("invalid or oversized command")
	}
	post, _ := http.NewRequestWithContext(ctx, "POST", baseURL+"command", bytes.NewReader(body))
	post.Header.Set("Content-Type", "application/json")
	post.AddCookie(cookies[0])
	post.Header.Set(csrfHeader, csrf)
	res, err = client.Do(post)
	uncertain := errors.New("command result unknown, inspect service state before retrying")
	if err != nil {
		return Reply{}, uncertain
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return Reply{}, errors.New("admin command rejected")
	}
	var reply Reply
	d := json.NewDecoder(res.Body)
	if d.Decode(&reply) != nil || d.Decode(new(any)) != io.EOF ||
		reply.Command != req.Command || reply.DryRun != req.DryRun || reply.ProvisionDB != req.ProvisionDB {
		return Reply{}, uncertain
	}
	return reply, nil
}
