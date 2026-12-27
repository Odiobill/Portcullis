package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"portcullis/control-plane/internal/admin"
)

type fakeClient struct {
	requests []admin.Request
	pass     string
	fail     bool
	check    func()
}

func (f *fakeClient) call(ctx context.Context, path string, r admin.Request) (admin.Reply, error) {
	f.requests = append(f.requests, r)
	if f.check != nil {
		f.check()
	}
	if f.fail {
		return admin.Reply{}, errors.New("connection failed")
	}
	out := admin.Reply{Result: admin.Result{Command: r.Command, DryRun: r.DryRun, ProvisionDB: r.ProvisionDB}}
	if r.ProvisionDB && !r.DryRun {
		out.Service = &admin.Service{DBName: "db", DBUser: "role"}
		out.Credential = &admin.Credential{DBName: "db", DBUser: "role", Password: f.pass}
	}
	return out, nil
}
func (f *fakeClient) run(tty bool, args ...string) (int, string, string) {
	var out, stderr bytes.Buffer
	code := run(args, &out, &stderr, tty, f.call)
	return code, out.String(), stderr.String()
}
func provisionArgs(extra ...string) []string {
	return append([]string{"service", "create", "--domain", "test.example", "--host", "--port", "8080", "--provision-db"}, extra...)
}

func TestSecureHandoff(t *testing.T) {
	f := fakeClient{pass: rand.Text()}
	path := filepath.Join(t.TempDir(), "db.json")
	f.check = func() {
		st, err := os.Lstat(path)
		if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 || st.Size() != 0 {
			t.Fatal("destination not safely reserved before RPC")
		}
	}
	code, out, stderr := f.run(false, provisionArgs("--json", "--credentials-file", path)...)
	if code != 0 || !json.Valid([]byte(out)) || strings.Contains(out, "password") || strings.Contains(out+stderr, f.pass) {
		t.Fatal("unsafe JSON output")
	}
	var c admin.Credential
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &c) != nil || c.DBName != "db" || c.DBUser != "role" || c.Password != f.pass {
		t.Fatal("missing credentials")
	}
	f.check = nil
	for _, tty := range []bool{true, false} {
		if code, _, _ := f.run(tty, provisionArgs("--json")...); code == 0 {
			t.Fatal("no file in json mode")
		}
	}
	if code, _, _ := f.run(false, provisionArgs()...); code == 0 || len(f.requests) != 1 {
		t.Fatal("provisioned without a secure sink")
	}
	code, out, stderr = f.run(true, provisionArgs()...)
	if code != 0 || strings.Count(out, f.pass) != 1 || strings.Contains(stderr, f.pass) {
		t.Fatal("bad one-time terminal output")
	}
}

func TestRefusesUnsafeFilesBeforeSending(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "exists")
	os.WriteFile(dest, []byte("original"), 0600)
	os.Symlink(dest, filepath.Join(dir, "link"))
	os.Symlink(filepath.Join(dir, "missing"), filepath.Join(dir, "dangling"))
	os.Symlink(dir, filepath.Join(dir, "parent"))
	unsafe := t.TempDir()
	os.Chmod(unsafe, 0777)
	f := fakeClient{}
	for _, p := range []string{dest, dir + "/link", dir + "/dangling", dir + "/parent/new", dir + "/absent/new", unsafe + "/new", ""} {
		code, out, _ := f.run(false, provisionArgs("--credentials-file", p, "--json")...)
		if code == 0 || !json.Valid([]byte(out)) {
			t.Fatal(p)
		}
	}
	if data, _ := os.ReadFile(dest); string(data) != "original" || len(f.requests) != 0 {
		t.Fatal("clobbered file or sent command")
	}
}
func TestNoFileOnPreviewOrFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials")
	f := fakeClient{}
	for _, dry := range []bool{true, false} {
		f.fail = !dry
		args := provisionArgs("--credentials-file", path, "--json")
		if dry {
			args = append(args, "--dry-run")
		}
		code, out, _ := f.run(false, args...)
		if (code == 0) != dry || !json.Valid([]byte(out)) {
			t.Fatal(code, out)
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("credential file left behind")
		}
	}
	if len(f.requests) != 2 || !f.requests[0].DryRun {
		t.Fatal("dry run did not reach server")
	}
}
func TestCommandParsing(t *testing.T) {
	f := fakeClient{}
	for _, s := range []string{
		"service create --container app --domain a.example --domain b.example --port 8080 --tls-mode internal",
		"service edit a.example --lan fd00::1 --port 8090 --client-ip-header=",
		"service create --domain a.example --static /srv/sites/a",
		"status", "service list", "service show svc-1", "service delete a.example --dry-run", "caddy validate", "caddy reload --dry-run", "backup list",
	} {
		code, out, _ := f.run(false, strings.Fields("--json "+s)...)
		if code != 0 || !json.Valid([]byte(out)) {
			t.Fatal(s, out)
		}
	}
	first, second := f.requests[0], f.requests[1]
	if first.Target != "container" || len(first.Domains) != 2 || first.TLSMode != "internal" || second.Target != "lan" || second.ClientIPHeader == nil || *second.ClientIPHeader != "" || *second.Port != 8090 {
		t.Fatal(first, second)
	}
	n := len(f.requests)
	for _, s := range []string{"service edit --port 80", "service list --host", "service edit x --host --lan 192.168.1.1", "service edit x --static /srv/sites/x --port 80", "service edit x --port 2019", "service create --domain a.example --host", "service delete x --provision-db", "service list --credentials-file x", "service show a.example stray", "status --unknown", "service delete", "service edit x --port 8080 --port 80"} {
		code, _, _ := f.run(false, strings.Fields(s)...)
		if code == 0 || len(f.requests) != n {
			t.Fatal(s)
		}
	}
}
func TestMissingFlagValueMustNotSwallowDryRun(t *testing.T) {
	f := fakeClient{pass: rand.Text()}
	t.Chdir(t.TempDir())
	for _, args := range [][]string{provisionArgs("--credentials-file", "--dry-run"), provisionArgs("--dry-run", "--dry-run=false"), provisionArgs("--json", "--json=false")} {
		code, _, _ := f.run(true, args...)
		if code == 0 || len(f.requests) != 0 {
			t.Fatal("unsafe flag combination", args)
		}
	}
}

func TestReplacedReservationCannotLoseCredentialsSilently(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db.json")
	f := fakeClient{pass: rand.Text(), check: func() {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
			t.Fatal(err)
		}
	}}
	code, out, stderr := f.run(false, provisionArgs("--credentials-file", path, "--json")...)
	if code == 0 || !strings.Contains(out, "manual inspection") || strings.Contains(out+stderr, f.pass) {
		t.Fatal("did not report lost handoff safely")
	}
	if b, _ := os.ReadFile(path); string(b) != "replacement" {
		t.Fatal("removed or wrote a replacement file")
	}
}

func TestCredentialFileWithStrictUmask(t *testing.T) {
	// Restore promptly. These tests run sequentially.
	path := filepath.Join(t.TempDir(), "db.json")
	old := syscall.Umask(0777)
	defer syscall.Umask(old)
	f := fakeClient{pass: rand.Text()}
	code, _, _ := f.run(false, provisionArgs("--credentials-file", path)...)
	if info, err := os.Stat(path); code != 0 || err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("failed to create private file")
	}
}

func TestFlagsCannotConsumeSafetyOptions(t *testing.T) {
	for _, args := range [][]string{
		{"service", "delete", "app.example", "--socket", "--dry-run", "--socket", "/tmp/admin.sock"},
		provisionArgs("--socket", "--json", "--socket", "/tmp/admin.sock"),
		provisionArgs("--domain", "--dry-run"),
		{"--socket", "/one", "service", "delete", "app.example", "--socket", "/two"},
	} {
		f := fakeClient{pass: rand.Text()}
		if code, _, _ := f.run(true, args...); code == 0 || len(f.requests) != 0 {
			t.Errorf("sent a command with invalid flags %q", args)
		}
	}
}

func TestJSONErrorsWithExtraArguments(t *testing.T) {
	f := fakeClient{}
	code, out, stderr := f.run(false, "service", "delete", "one.example", "two.example", "--json")
	if code == 0 || !json.Valid([]byte(out)) || stderr != "" {
		t.Fatal("expected JSON argument error")
	}
}

func TestPublicSiteDirectoryCannotReceiveCredentials(t *testing.T) {
	for _, path := range []string{"/srv/sites/app/db.json", "/srv/sites/other/../app/db.json", "/srv//sites/db.json"} {
		if _, err := parse(provisionArgs("--credentials-file", path)); err == nil {
			t.Errorf("allowed credential output under static root %q", path)
		}
	}
}

func TestModifiedReservationFailsSafely(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db.json")
	f := fakeClient{pass: rand.Text(), check: func() {
		if err := os.WriteFile(path, bytes.Repeat([]byte("x"), 512), 0600); err != nil {
			t.Fatal(err)
		}
	}}
	code, out, stderr := f.run(false, provisionArgs("--credentials-file", path, "--json")...)
	if code == 0 || !strings.Contains(out, "manual inspection") || strings.Contains(out+stderr, f.pass) {
		t.Fatal("accepted corrupt credential file")
	}
}

func TestRelativeCredentialFileUsesPhysicalDirectory(t *testing.T) {
	dir := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	t.Setenv("PWD", alias)
	opt, err := parse(provisionArgs("--credentials-file", "db.json"))
	if err != nil || opt.file != filepath.Join(dir, "db.json") {
		t.Fatal("the public directory check must use the physical destination", err)
	}
}

func TestLegacyStaticRootCannotControlTerminal(t *testing.T) {
	s := admin.Service{Domains: []string{"test.example"}, Target: "static", Address: "/srv/sites/app\x1b[2J"}
	got := format(admin.Result{Command: "service show", Service: &s})
	if strings.ContainsRune(got, '\x1b') || !strings.Contains(got, "test.example") {
		t.Fatal("unsafe legacy service output")
	}
}

func TestVersionIsLocal(t *testing.T) {
	t.Setenv(admin.SocketEnv, "bad-relative-path")
	for _, name := range []string{"version", "--version"} {
		f := fakeClient{}
		code, out, stderr := f.run(false, name)
		if code != 0 || len(f.requests) != 0 || out != "Portcullis dev\nCommit: unknown\n" || stderr != "" {
			t.Errorf("%s unexpected output %q, %q", name, out, stderr)
		}
		code, out, stderr = f.run(false, name, "--json")
		var fields map[string]string
		if code != 0 || len(f.requests) != 0 || stderr != "" || json.Unmarshal([]byte(out), &fields) != nil || fields["command"] != "version" || fields["version"] != "dev" || fields["commit"] != "unknown" {
			t.Errorf("%s unexpected JSON %q, %q", name, out, stderr)
		}
	}
}

func TestVersionRejectsUnrelatedOptions(t *testing.T) {
	for _, args := range [][]string{
		{"version", "--dry-run"}, {"version", "--host"}, {"version", "--provision-db"},
		{"--version", "service", "delete", "app.example"}, {"service", "delete", "app.example", "--version"},
		{"version", "--socket", "/tmp/unused"}, {"--socket", "/tmp/unused", "--version"},
	} {
		f := fakeClient{}
		if code, _, _ := f.run(true, args...); code == 0 || len(f.requests) > 0 {
			t.Errorf("accepted %v", args)
		}
	}
}
