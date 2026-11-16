package server

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestClientIPHeaderFormRoundTripAndClear(t *testing.T) {
	f := newServiceFixture(t)
	token := sessionTokenFrom(t, login(t, f.srv, testPasscode))
	csrf, err := f.mgr.CSRFToken(token, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	form := proxyForm()
	form.Set("client_ip_header", " x-indienexus-client-ip ")
	rec := authedPost(t, f, token, csrf, "/services", form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create %d: %s", rec.Code, rec.Body.String())
	}
	id := f.repo.order[0]
	svc := f.repo.services[id]
	if svc.ClientIPHeader != "X-Indienexus-Client-Ip" {
		t.Fatalf("header lost: %q", svc.ClientIPHeader)
	}
	rec = authedGet(t, f, token, "/services/"+id+"/edit")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `name="client_ip_header"`) || !strings.Contains(rec.Body.String(), `value="X-Indienexus-Client-Ip"`) {
		t.Fatalf("edit did not render header: %d", rec.Code)
	}
	form.Set("proxy_port", "bad")
	form.Set("client_ip_header", "X-Retry-Ip")
	rec = authedPost(t, f, token, csrf, "/services/"+id, form)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `value="X-Retry-Ip"`) {
		t.Fatal("invalid submission did not preserve header")
	}
	form.Set("proxy_port", "3000")
	form.Set("client_ip_header", "")
	rec = authedPost(t, f, token, csrf, "/services/"+id, form)
	if rec.Code != http.StatusSeeOther || f.repo.services[id].ClientIPHeader != "" {
		t.Fatal("edit could not clear header")
	}
	generated, err := os.ReadFile(filepath.Join(f.genDir, id+".caddy"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(generated), "header_up") {
		t.Fatal("cleared header still present")
	}
}

func TestClientIPHeaderFormRejectsInvalidAndStaticBeforeEffects(t *testing.T) {
	for _, header := range []string{"+X-IP", "Host", "x-forwarded-for"} {
		f := newServiceFixture(t)
		token := sessionTokenFrom(t, login(t, f.srv, testPasscode))
		csrf, _ := f.mgr.CSRFToken(token, time.Now())
		form := proxyForm()
		form.Set("client_ip_header", header)
		rec := authedPost(t, f, token, csrf, "/services", form)
		if rec.Code != http.StatusBadRequest || len(f.repo.services) != 0 || len(f.op.calls) != 0 {
			t.Fatalf("unsafe %q: status %d, effects %v", header, rec.Code, f.op.calls)
		}
	}
	f := newServiceFixture(t)
	token := sessionTokenFrom(t, login(t, f.srv, testPasscode))
	csrf, _ := f.mgr.CSRFToken(token, time.Now())
	form := staticForm()
	form.Set("client_ip_header", "X-Client-IP")
	rec := authedPost(t, f, token, csrf, "/services", form)
	if rec.Code != http.StatusBadRequest || len(f.repo.services) != 0 || len(f.op.calls) != 0 {
		t.Fatalf("static header accepted: %d", rec.Code)
	}
}
