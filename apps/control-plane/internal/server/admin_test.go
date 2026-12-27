package server

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"portcullis/control-plane/internal/admin"
	"portcullis/control-plane/internal/backups"
	"portcullis/control-plane/internal/provision"
)

func TestAdminPrivateProvisioning(t *testing.T) {
	f := newProvisioningFixture(t)
	for method, path := range map[string]string{"GET": "/v1/session", "POST": "/v1/command"} {
		w := httptest.NewRecorder()
		f.srv.Handler().ServeHTTP(w, httptest.NewRequest(method, path, nil))
		if w.Code == 200 || w.Header().Get("X-CSRF-Token") != "" {
			t.Fatal("public admin route")
		}
	}
	run := func(r admin.Request) admin.Reply { return f.srv.AdminCommand(t.Context(), r) }
	port := 8080
	r := admin.Request{Command: "service create", Domains: []string{"Example.COM."}, Target: "host", Port: &port, DryRun: true, ProvisionDB: true}
	got := run(r)
	if got.Error != "" || got.Service == nil || got.Service.ID != "" || !got.ProvisionDB || !strings.Contains(got.Caddyfile, "reverse_proxy host.docker.internal:8080") || got.Credential != nil || len(f.repo.calls)+len(f.op.calls)+f.prov.calls != 0 {
		t.Fatal("bad preview", got.Error)
	}
	r.DryRun = false
	got = run(r)
	if got.Error != "" || got.Credential == nil || got.Credential.Password == "" || got.Credential.Password != f.prov.specs[0].Password || got.Service.DBUser == "" {
		t.Fatal("provision failed", got.Error)
	}
	secret := got.Credential.Password
	safe, _ := json.Marshal(got.Result)
	if strings.Contains(string(safe), secret) {
		t.Fatal("secret in result")
	}
	port = 9000
	for _, req := range []admin.Request{
		{Command: "service edit", Selector: "example.com", Port: &port, DryRun: true},
		{Command: "service edit", Selector: "example.com", Port: &port},
		{Command: "service show", Selector: got.Service.ID},
		{Command: "service list"},
	} {
		out := run(req)
		data, _ := json.Marshal(out)
		if out.Error != "" || out.Credential != nil || strings.Contains(string(data), secret) || !strings.Contains(string(data), got.Service.DBUser) || !strings.Contains(string(data), "9000") {
			t.Fatal("edit or read", out.Error)
		}
	}
	for _, dry := range []bool{false, true} {
		if out := run(admin.Request{Command: "service delete", Selector: "example.com", DryRun: dry}); !strings.Contains(out.Error, "provisioned") {
			t.Fatal("unsafe delete", out.Error)
		}
	}
	if len(f.op.calls) != 4 || f.prov.calls != 1 {
		t.Fatal(f.op.calls)
	}
}

func TestAdminRejectsInvalidCombinationsAndTargets(t *testing.T) {
	f := newProvisioningFixture(t)
	port := 80
	for _, r := range []admin.Request{
		{Command: "service create", Target: "container", Address: "10.0.0.1", Port: &port},
		{Command: "service create", Target: "lan", Address: "8.8.8.8", Port: &port},
		{Command: "service create", Target: "host", Address: "example.com", Port: &port},
		{Command: "service create", Target: "static", Address: "/srv/sites/app", Port: &port},
		{Command: "service create", Target: "host"},
		{Command: "service create", Target: "container", Address: "control_plane", Port: &port},
		{Command: "service list", ProvisionDB: true},
		{Command: "service delete", Selector: "example.com", ProvisionDB: true},
		{Command: "service edit", Selector: "example.com", ProvisionDB: true},
		{Command: "caddy reload", DryRun: true, Port: &port},
		{Command: "backup delete"},
	} {
		if r.Command == "service create" {
			r.Domains = []string{"example.com"}
		}
		if got := f.srv.AdminCommand(t.Context(), r); got.Error == "" {
			t.Fatal("accepted", r)
		}
	}
	if len(f.repo.calls)+len(f.op.calls)+f.prov.calls != 0 {
		t.Fatal("unexpected side effect")
	}
}

func TestAdminProvisioningErrorSafe(t *testing.T) {
	f := newProvisioningFixture(t)
	f.prov.errFn = func(s provision.Spec) error { return errors.New(s.Password) }
	port := 80
	req := admin.Request{Command: "service create", Domains: []string{"example.com"}, Target: "lan", Address: "192.168.10.5", Port: &port, ProvisionDB: true}
	for i, want := range []string{"rolled back", "manual inspection"} {
		got := f.srv.AdminCommand(t.Context(), req)
		if !strings.Contains(got.Error, want) || got.Credential != nil || strings.Contains(got.Error, f.prov.specs[i].Password) {
			t.Fatal("unsafe error")
		}
		f.repo.deleteErr = errors.New("compensation failed")
	}
}

func TestAdminOperations(t *testing.T) {
	f := newServiceFixture(t)
	f.srv.pinger = fakePinger{}
	f.srv.backups, _ = backups.NewBrowser(t.TempDir())
	run := func(r admin.Request) admin.Reply {
		got := f.srv.AdminCommand(t.Context(), r)
		if got.Error != "" {
			t.Fatal(r.Command, got.Error)
		}
		return got
	}
	if run(admin.Request{Command: "status"}).Status != "ready" || run(admin.Request{Command: "backup list"}).Backups == nil {
		t.Fatal("missing status or inventory")
	}
	run(admin.Request{Command: "caddy validate"})
	run(admin.Request{Command: "caddy reload", DryRun: true})
	run(admin.Request{Command: "caddy reload"})
	if strings.Join(f.op.calls, ",") != "validate,validate,validate,reload" {
		t.Fatal(f.op.calls)
	}
	port := 8080
	run(admin.Request{Command: "service create", Domains: []string{"demo.example.com"}, Target: "container", Address: "demo", Port: &port})
	got := run(admin.Request{Command: "service edit", Selector: "demo.example.com", Target: "static", Address: "/srv/sites/demo"})
	if got.Service.Port != 0 || got.Service.Target != "static" {
		t.Fatal("stale proxy fields")
	}
	for _, dry := range []bool{true, false} {
		run(admin.Request{Command: "service delete", Selector: "demo.example.com", DryRun: dry})
		if dry != (len(f.repo.services) == 1) {
			t.Fatal("incorrect delete")
		}
	}
}
