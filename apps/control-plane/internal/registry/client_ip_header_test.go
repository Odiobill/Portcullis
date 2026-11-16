package registry

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClientIPHeaderValidation(t *testing.T) {
	for _, name := range []string{"", "X-IndieNexus-Client-IP", "x-client-ip", "A" + strings.Repeat("b", 126)} {
		s := validProxyService()
		s.ClientIPHeader = name
		if err := s.Validate(); err != nil {
			t.Errorf("valid header %q: %v", name, err)
		}
	}
	for _, name := range []string{"+X-IP", "-X-IP", "X_IP", "X IP", "X\r\nIP", "X\x00IP", "X{IP}", "X\"IP", "X`IP", "X:IP", "X\\IP", "Ä-IP", strings.Repeat("A", 128), "Host", "connection", "CONTENT-LENGTH", "Transfer-Encoding", "TE", "Trailer", "Upgrade", "Keep-Alive", "Proxy-Connection", "Forwarded", "x-forwarded-for", "X-Forwarded-Custom", "x-indienexus-verified-ip"} {
		t.Run(name, func(t *testing.T) {
			s := validProxyService()
			s.ClientIPHeader = name
			if err := s.Validate(); err == nil {
				t.Fatalf("unsafe header accepted: %q", name)
			}
		})
	}
	s := validStaticService()
	s.ClientIPHeader = "X-Client-IP"
	if err := s.Validate(); err == nil {
		t.Fatal("static service accepted proxy identity header")
	}
}

func TestClientIPHeaderGeneratesFixedOverwrite(t *testing.T) {
	s := proxyService()
	s.ClientIPHeader = "X-IndieNexus-Client-IP"
	got, err := GenerateSiteBlock(s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "  reverse_proxy app_container:3000 {\n    header_up X-IndieNexus-Client-IP {http.request.remote.host}\n  }\n") {
		t.Fatalf("missing fixed overwrite: %s", got)
	}
	if strings.Contains(got, "header_up +") || strings.Count(got, "header_up") != 1 {
		t.Fatal("header must be set once, not appended")
	}
}

func TestClientIPHeaderLifecycleNormalizationAndRollback(t *testing.T) {
	f := newLifecycleFixture(t, counterID())
	s := lcProxyService("")
	s.ClientIPHeader = " x-indienexus-client-ip "
	created, err := f.lc.Create(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	if created.ClientIPHeader != "X-Indienexus-Client-Ip" {
		t.Fatalf("not normalized: %q", created.ClientIPHeader)
	}
	prior := f.repo.services[created.ID]
	prior.DBName = "project_db"
	prior.DBUser = "project_user"
	f.repo.services[created.ID] = prior
	path := filepath.Join(f.genDir, created.ID+".caddy")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := created
	changed.ClientIPHeader = "X-New-IP"
	f.op.validateErr = errValidate
	if _, err := f.lc.Edit(context.Background(), changed); err == nil {
		t.Fatal("edit should fail validation")
	}
	restored := f.repo.services[created.ID]
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if restored.ClientIPHeader != prior.ClientIPHeader || restored.DBName != "project_db" || restored.DBUser != "project_user" || string(after) != string(before) {
		t.Fatal("failed edit did not preserve header, database metadata and generated file")
	}
	f.op.validateErr = nil
	changed.ClientIPHeader = ""
	cleared, err := f.lc.Edit(context.Background(), changed)
	if err != nil {
		t.Fatal(err)
	}
	if cleared.ClientIPHeader != "" || cleared.DBName != "project_db" || cleared.DBUser != "project_user" {
		t.Fatal("clear lost database identifiers")
	}
	after, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(after), "header_up") {
		t.Fatal("cleared header still generated")
	}
}

func TestClientIPHeaderInvalidBeforeEffects(t *testing.T) {
	f := newLifecycleFixture(t, counterID())
	s := lcProxyService("")
	s.ClientIPHeader = "+X-IP"
	if _, err := f.lc.Create(context.Background(), s); err == nil {
		t.Fatal("invalid header accepted")
	}
	if len(f.repo.calls) != 0 || len(f.op.calls) != 0 {
		t.Fatal("invalid header caused effects")
	}
}

func TestClientIPHeaderRepositoryRoundTrip(t *testing.T) {
	s := repoService()
	s.ClientIPHeader = "X-Client-Ip"
	db := &fakeExecutor{rowRes: &fakeRow{service: s}, queryRes: &fakeRows{services: []Service{s}}}
	repo := NewPostgresRepository(db)
	if err := repo.Create(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if len(db.execArgs[0]) != 10 || db.execArgs[0][9] != "X-Client-Ip" || !strings.Contains(db.execSQL[0], "client_ip_header") {
		t.Fatal("header not persisted using a separate parameter")
	}
	got, err := repo.Get(context.Background(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ClientIPHeader != s.ClientIPHeader {
		t.Fatal("get lost header")
	}
	listed, err := repo.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].ClientIPHeader != s.ClientIPHeader {
		t.Fatal("list lost header")
	}
	s.ClientIPHeader = ""
	if err := repo.Update(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if len(db.execArgs[1]) != 10 || db.execArgs[1][9] != nil || !strings.Contains(db.execSQL[1], "client_ip_header = $10") {
		t.Fatal("clear did not persist SQL NULL")
	}
}

func TestClientIPHeaderBoundaryControlsRejectedBeforeEffects(t *testing.T) {
	for _, name := range []string{"\r\nX-Client-IP\v", "\tX-Client-IP", "X-Client-IP\n", "\n"} {
		f := newLifecycleFixture(t, counterID())
		s := lcProxyService("")
		s.ClientIPHeader = name
		if _, err := f.lc.Create(context.Background(), s); err == nil {
			t.Fatalf("create accepted boundary control: %q", name)
		}
		if len(f.repo.calls) != 0 || len(f.op.calls) != 0 {
			t.Fatal("invalid create caused effects")
		}
		s.ID = "svc-existing"
		if _, err := f.lc.Edit(context.Background(), s); err == nil {
			t.Fatalf("edit accepted boundary control: %q", name)
		}
		if len(f.repo.calls) != 0 || len(f.op.calls) != 0 {
			t.Fatal("invalid edit caused effects")
		}
	}
}

// A client identity cannot be verified until the QUIC handshake completes.
// The generated route must request a retry before forwarding to an IP-dependent app.
func TestClientIPHeaderRejectsEarlyDataBeforeProxying(t *testing.T) {
	s := proxyService()
	s.ClientIPHeader = "X-IndieNexus-Client-IP"
	got, err := GenerateSiteBlock(s)
	if err != nil {
		t.Fatal(err)
	}
	want := `# Generated by Portcullis. Do not edit manually.
# Service ID: svc-alpha
# Domains: app.example.com, alt.example.com

app.example.com alt.example.com {
  import acme
  @early_data tls early_data
  respond @early_data 425
  reverse_proxy app_container:3000 {
    header_up X-IndieNexus-Client-IP {http.request.remote.host}
  }
}
`
	if got != want {
		t.Fatalf("client-IP proxy must reject unverified early data before forwarding\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}
