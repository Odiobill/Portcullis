package server

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProxyTargetCreateSwitchAndEdit(t *testing.T) {
	f := newServiceFixture(t)
	token := sessionTokenFrom(t, login(t, f.srv, testPasscode))
	csrf, err := f.mgr.CSRFToken(token, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	path := "/services"
	for _, tc := range []struct{ kind, host, addr string }{
		{"host", "", "host.docker.internal:3000"},
		{"lan", "192.168.10.20", "192.168.10.20:3000"},
		{"lan", "fd12::5", "[fd12::5]:3000"},
		{"container", "my_app", "my_app:3000"},
	} {
		form := proxyForm()
		form.Set("proxy_target", tc.kind)
		form.Set("proxy_container", tc.host)
		form.Set("client_ip_header", "X-Client-IP")
		rec := authedPost(t, f, token, csrf, path, form)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("%s returned %d", tc.kind, rec.Code)
		}
		id := f.repo.order[0]
		path = "/services/" + id
		generated, err := os.ReadFile(filepath.Join(f.genDir, id+".caddy"))
		if err != nil || !strings.Contains(string(generated), "reverse_proxy "+tc.addr+" {") || !strings.Contains(string(generated), "header_up X-Client-Ip ") {
			t.Fatalf("%s generated %s, %v", tc.kind, generated, err)
		}
		edit := authedGet(t, f, token, path+"/edit").Body.String()
		if !strings.Contains(edit, `value="`+tc.kind+`" selected`) || !strings.Contains(edit, `name="proxy_container" value="`+tc.host+`"`) {
			t.Errorf("edit lost %s target", tc.kind)
		}
		dash := authedGet(t, f, token, "/dashboard").Body.String()
		if !strings.Contains(dash, tc.addr) {
			t.Errorf("dashboard lost %s", tc.addr)
		}
	}
}

func TestProxyTargetRejectsMismatchAndPreservesRetry(t *testing.T) {
	f := newServiceFixture(t)
	token := sessionTokenFrom(t, login(t, f.srv, testPasscode))
	csrf, err := f.mgr.CSRFToken(token, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ kind, host string }{
		{"bogus", "app"}, {"lan", "app"}, {"lan", "8.8.8.8"}, {"lan", "127.0.0.1"},
		{"lan", "192.168.0.1:99"}, {"lan", "fd12::5%eth0"}, {"container", "host.docker.internal"},
		{"container", "10.0.0.2"}, {"container", "control_plane"},
	} {
		form := proxyForm()
		form.Set("proxy_target", tc.kind)
		form.Set("proxy_container", tc.host)
		rec := authedPost(t, f, token, csrf, "/services", form)
		if rec.Code != http.StatusBadRequest || len(f.repo.calls) != 0 || len(f.op.calls) != 0 {
			t.Fatalf("%+v accepted, status %d", tc, rec.Code)
		}
		if tc.kind == "lan" && !strings.Contains(rec.Body.String(), `value="lan" selected`) {
			t.Fatal("LAN selection lost on retry")
		}
	}
}

func TestHostRetryKeepsProvisioningChoice(t *testing.T) {
	f := newProvisioningFixture(t)
	token := sessionTokenFrom(t, login(t, f.srv, testPasscode))
	csrf, err := f.srv.sessions.CSRFToken(token, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	form := provisionForm()
	form.Set("proxy_target", "host")
	form.Set("proxy_port", "2019")
	rec := authedPost(t, &serviceFixture{srv: f.srv}, token, csrf, "/services", form)
	if rec.Code != http.StatusBadRequest || f.prov.calls != 0 || len(f.repo.calls) != 0 {
		t.Fatal("reserved target was not rejected before effects")
	}
	body := rec.Body.String()
	if !strings.Contains(body, `value="host" selected`) || !strings.Contains(body, `name="provision_db" value="on" checked`) {
		t.Fatal("validation lost host or provisioning choice")
	}
}
