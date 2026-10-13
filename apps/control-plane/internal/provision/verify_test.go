package provision

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// verifyConn is a fake fresh verifier connection.
type verifyConn struct {
	user            string
	db              string
	identityErr     error
	connectivityErr error
	closeErr        error
	closed          bool
	queries         []string
	events          *[]string
	closeDeadline   time.Time
}

func (c *verifyConn) QueryRow(ctx context.Context, sql string, _ ...any) pgx.Row {
	c.queries = append(c.queries, sql)
	if c.events != nil {
		*c.events = append(*c.events, "verify-query")
	}
	return &verifyRow{conn: c, sql: sql}
}

func (c *verifyConn) Close(ctx context.Context) error {
	c.closed = true
	c.closeDeadline, _ = ctx.Deadline()
	if c.events != nil {
		*c.events = append(*c.events, "verify-close")
	}
	return c.closeErr
}

type verifyRow struct {
	conn *verifyConn
	sql  string
}

func (r *verifyRow) Scan(dest ...any) error {
	switch r.sql {
	case identityQuery:
		if r.conn.identityErr != nil {
			return r.conn.identityErr
		}
		if len(dest) != 2 {
			return fmt.Errorf("identity scan: want 2 destinations, got %d", len(dest))
		}
		*dest[0].(*string) = r.conn.user
		*dest[1].(*string) = r.conn.db
	case connectivityQuery:
		if r.conn.connectivityErr != nil {
			return r.conn.connectivityErr
		}
		if len(dest) != 1 {
			return fmt.Errorf("connectivity scan: want 1 destination, got %d", len(dest))
		}
		*dest[0].(*int) = 1
	default:
		return fmt.Errorf("unexpected query %q", r.sql)
	}
	return nil
}

// verifyDialer records dialed specs and can fail, block or time out.
type verifyDialer struct {
	conn     Conn
	err      error
	block    bool
	specs    []Spec
	deadline time.Time
	events   *[]string
}

func (d *verifyDialer) Dial(ctx context.Context, spec Spec) (Conn, error) {
	d.specs = append(d.specs, spec)
	d.deadline, _ = ctx.Deadline()
	if d.events != nil {
		*d.events = append(*d.events, "dial")
	}
	if d.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if d.err != nil {
		return d.conn, d.err
	}
	return d.conn, nil
}

// okDialer returns a dialer whose connection reports exactly the identity of
// validSpec, so verification succeeds.
func okDialer() *verifyDialer {
	spec := validSpec()
	return &verifyDialer{conn: &verifyConn{user: spec.UserName, db: spec.DBName}}
}

func assertNoSecret(t *testing.T, err error, secrets ...string) {
	t.Helper()
	msg := err.Error()
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		if strings.Contains(msg, secret) {
			t.Errorf("error leaked secret %q: %q", secret, msg)
		}
	}
	if strings.Contains(msg, "postgres://") || strings.Contains(msg, "postgresql://") {
		t.Errorf("error leaked a DSN: %q", msg)
	}
	if strings.Contains(msg, "PASSWORD '") {
		t.Errorf("error leaked a SQL password literal: %q", msg)
	}
}

// TestProvisionVerifiesGeneratedIdentityBeforeSuccess pins the accepted
// contract: after role/database/grant creation and before Provision returns
// success, a fresh connection is opened with exactly the generated spec,
// current_user/current_database are validated, a bounded read-only
// connectivity query runs, and the connection is closed.
func TestProvisionVerifiesGeneratedIdentityBeforeSuccess(t *testing.T) {
	events := []string{}
	db := &fakeExecutor{events: &events}
	spec := validSpec()
	conn := &verifyConn{user: spec.UserName, db: spec.DBName, events: &events}
	dialer := &verifyDialer{conn: conn, events: &events}
	admin := NewPostgresAdmin(db, dialer)

	if err := admin.Provision(context.Background(), spec); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if len(db.sql) != 3 {
		t.Fatalf("create statements = %d, want 3", len(db.sql))
	}
	if len(dialer.specs) != 1 || dialer.specs[0] != spec {
		t.Fatalf("verifier spec = %+v, want exact generated %+v", dialer.specs, spec)
	}
	if len(conn.queries) != 2 || conn.queries[0] != identityQuery || conn.queries[1] != connectivityQuery {
		t.Errorf("verifier queries = %v", conn.queries)
	}
	if !conn.closed {
		t.Error("verifier connection was not closed")
	}
	// The verifier must run only after the create statements succeeded.
	wantOrder := []string{
		"exec:cleanup statement", "exec:cleanup statement", "exec:cleanup statement",
		"dial", "verify-query", "verify-query", "verify-close",
	}
	if strings.Join(events, ",") != strings.Join(wantOrder, ",") {
		t.Errorf("event order = %v, want %v", events, wantOrder)
	}
}

// TestProvisionWithoutVerifierFailsClosedBeforeObjectCreation pins that a
// missing verifier is refused before any CREATE statement runs.
func TestProvisionWithoutVerifierFailsClosedBeforeObjectCreation(t *testing.T) {
	db := &fakeExecutor{}
	admin := NewPostgresAdmin(db, nil)

	err := admin.Provision(context.Background(), validSpec())
	if err == nil {
		t.Fatal("provisioning without a verifier must fail closed")
	}
	if !errors.Is(err, ErrVerifierUnavailable) {
		t.Fatalf("err = %v, want ErrVerifierUnavailable", err)
	}
	if len(db.sql) != 0 {
		t.Errorf("objects created before the verifier availability check: %v", db.sql)
	}
}

// TestVerifierNotDialedWhenPriorSQLFails pins that a failed CREATE DATABASE
// or GRANT never reaches the verifier (and, therefore, never leaks the
// credential to a connection attempt).
func TestVerifierNotDialedWhenPriorSQLFails(t *testing.T) {
	for _, tc := range []struct {
		name       string
		failOnCall int
	}{
		{"database", 2},
		{"grant", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &fakeExecutor{failOn: map[int]error{tc.failOnCall: errors.New("sql failed")}}
			dialer := &verifyDialer{conn: &verifyConn{user: validSpec().UserName, db: validSpec().DBName}}
			admin := NewPostgresAdmin(db, dialer)

			if err := admin.Provision(context.Background(), validSpec()); err == nil {
				t.Fatal("sql failure must be surfaced")
			}
			if len(dialer.specs) != 0 {
				t.Errorf("verifier dialed after prior SQL failure: %+v", dialer.specs)
			}
		})
	}
}

// TestVerifierIdentityMismatchCompensatesAndFails pins that a connection
// which authenticates as the wrong database/user is a verification failure
// that compensates the provisioner's own database and role.
func TestVerifierIdentityMismatchCompensatesAndFails(t *testing.T) {
	db := &fakeExecutor{}
	conn := &verifyConn{user: "unexpected_role", db: validSpec().DBName}
	admin := NewPostgresAdmin(db, &verifyDialer{conn: conn})

	err := admin.Provision(context.Background(), validSpec())
	if err == nil {
		t.Fatal("identity mismatch must fail provisioning")
	}
	if !errors.Is(err, ErrVerificationFailed) {
		t.Errorf("err = %v, want ErrVerificationFailed", err)
	}
	if !errors.Is(err, ErrIdentityMismatch) {
		t.Errorf("err = %v, want ErrIdentityMismatch", err)
	}
	if !conn.closed {
		t.Error("verifier connection was not closed after identity mismatch")
	}
	joined := strings.Join(db.sql, " | ")
	if !strings.Contains(joined, "DROP DATABASE IF EXISTS") || !strings.Contains(joined, "DROP ROLE IF EXISTS") {
		t.Errorf("partial database/role not compensated: %s", joined)
	}
}

// TestVerifierFailurePathsCloseAndCompensate covers connect, identity query,
// connectivity query and close failures: no credential is returned, the
// connection is closed where one exists, and the database/role are dropped.
func TestVerifierFailurePathsCloseAndCompensate(t *testing.T) {
	secret := validSpec().Password
	rawSecret := fmt.Errorf("pgx: connect postgres://portcullis_abc123_u:%s@portcullis_db:5432/portcullis_abc123 failed; statement CREATE ROLE \"portcullis_abc123_u\" LOGIN PASSWORD '%s'", secret, secret)

	cases := []struct {
		name      string
		conn      *verifyConn
		dialErr   error
		wantStage string
		wantClose bool
		wantCause error
	}{
		{"connect", nil, rawSecret, "verify connect", false, nil},
		{"identity-query", &verifyConn{user: validSpec().UserName, db: validSpec().DBName, identityErr: rawSecret}, nil, "verify identity query", true, nil},
		{"connectivity-query", &verifyConn{user: validSpec().UserName, db: validSpec().DBName, connectivityErr: rawSecret}, nil, "verify connectivity query", true, nil},
		{"close", &verifyConn{user: validSpec().UserName, db: validSpec().DBName, closeErr: rawSecret}, nil, "verify close", true, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := &fakeExecutor{}
			dialer := &verifyDialer{err: tc.dialErr}
			if tc.conn != nil {
				dialer.conn = tc.conn
			}
			admin := NewPostgresAdmin(db, dialer)
			err := admin.Provision(context.Background(), validSpec())
			if err == nil {
				t.Fatal("failure must be surfaced, never success")
			}
			if !strings.Contains(err.Error(), tc.wantStage) {
				t.Errorf("error %q lacks safe stage label %q", err.Error(), tc.wantStage)
			}
			assertNoSecret(t, err, secret)
			if tc.conn != nil && tc.conn.closed != tc.wantClose {
				t.Errorf("closed = %v, want %v", tc.conn.closed, tc.wantClose)
			}
			joined := strings.Join(db.sql, " | ")
			if !strings.Contains(joined, "DROP DATABASE IF EXISTS") || !strings.Contains(joined, "DROP ROLE IF EXISTS") {
				t.Errorf("partial database/role not compensated: %s", joined)
			}
		})
	}
}

// TestVerifierClosesBeforeDatabaseDrops pins the ordering rule: the verifier
// connection is always closed before any compensating DROP executes.
func TestVerifierClosesBeforeDatabaseDrops(t *testing.T) {
	events := []string{}
	db := &fakeExecutor{events: &events}
	conn := &verifyConn{user: "wrong", db: "wrong", events: &events}
	admin := NewPostgresAdmin(db, &verifyDialer{conn: conn, events: &events})

	if err := admin.Provision(context.Background(), validSpec()); err == nil {
		t.Fatal("identity mismatch must fail")
	}
	closeAt := indexOf(events, "verify-close")
	dropAt := -1
	for i, e := range events {
		if strings.HasPrefix(e, "exec:drop") {
			dropAt = i
			break
		}
	}
	if closeAt < 0 || dropAt < 0 {
		t.Fatalf("close/drop events missing: %v", events)
	}
	if closeAt > dropAt {
		t.Errorf("verifier closed after cleanup DROP: %v", events)
	}
}

// TestCleanupUsesIndependentBoundedContextDespiteCancellation pins that a
// canceled request/verification context never suppresses the database/role
// compensation and that the compensation context stays bounded.
func TestCleanupUsesIndependentBoundedContextDespiteCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	db := &fakeExecutor{}
	conn := &verifyConn{user: "wrong", db: "wrong"}
	admin := NewPostgresAdmin(db, &verifyDialer{conn: conn})

	if err := admin.Provision(ctx, validSpec()); err == nil {
		t.Fatal("canceled verification must fail")
	}
	if len(db.ctxErrs) < 5 {
		t.Fatalf("cleanup statements missing: %v", db.sql)
	}
	for i := 3; i < len(db.ctxErrs); i++ {
		if db.ctxErrs[i] != nil {
			t.Errorf("cleanup call %d saw a canceled context: %v", i+1, db.ctxErrs[i])
		}
		if db.ctxDeadlines[i].IsZero() {
			t.Errorf("cleanup call %d had no bounded deadline", i+1)
		}
	}
}

// TestVerifierDialIsBounded pins that a non-responsive dialer cannot block
// provisioning indefinitely: the bounded verify context aborts the wait and
// compensation still runs.
func TestVerifierDialIsBounded(t *testing.T) {
	db := &fakeExecutor{}
	dialer := &verifyDialer{block: true}
	admin := NewPostgresAdmin(db, dialer)
	admin.verifyTimeout = 40 * time.Millisecond

	start := time.Now()
	err := admin.Provision(context.Background(), validSpec())
	if err == nil {
		t.Fatal("blocked dial must time out")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("unbounded wait: %v", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want context.DeadlineExceeded", err)
	}
	if dialer.deadline.IsZero() {
		t.Error("dialer did not receive a bounded deadline")
	}
}

// TestCreateFailuresAreRedactedWithoutLosingIdentity pins that adversarial
// executor errors at each create stage never leak the password, DSN or full
// SQL, while the safe stage label and the underlying error identity survive.
func TestCreateFailuresAreRedactedWithoutLosingIdentity(t *testing.T) {
	secret := validSpec().Password
	sentinels := map[int]error{1: errors.New("create-role identity"), 2: errors.New("create-db identity"), 3: errors.New("grant identity")}
	for call, sentinel := range sentinels {
		t.Run(fmt.Sprintf("call-%d", call), func(t *testing.T) {
			raw := fmt.Errorf("%w: postgres://portcullis_abc123_u:%s@portcullis_db:5432/portcullis_abc123 CREATE ROLE \"x\" LOGIN PASSWORD '%s'", sentinel, secret, secret)
			db := &fakeExecutor{failOn: map[int]error{call: raw}}
			admin := NewPostgresAdmin(db, okDialer())

			err := admin.Provision(context.Background(), validSpec())
			if err == nil {
				t.Fatal("failure must be surfaced")
			}
			assertNoSecret(t, err, secret)
			if !errors.Is(err, sentinel) {
				t.Errorf("underlying failure identity lost: %v", err)
			}
			if !strings.Contains(err.Error(), "provision:") {
				t.Errorf("safe stage label missing: %q", err.Error())
			}
		})
	}
}

// TestCleanupFailuresAreRedactedAndDistinct pins that adversarial DROP
// failures are redacted, preserve the primary identity, and still surface a
// distinct CleanupError demanding manual inspection.
func TestCleanupFailuresAreRedactedAndDistinct(t *testing.T) {
	secret := validSpec().Password
	primary := errors.New("create-db identity")
	drops := map[int]error{
		2: primary,
		3: fmt.Errorf("drop role leaked postgres://u:%s@h/db PASSWORD '%s'", secret, secret),
	}
	db := &fakeExecutor{failOn: drops}
	admin := NewPostgresAdmin(db, okDialer())

	err := admin.Provision(context.Background(), validSpec())
	var cleanup *CleanupError
	if !errors.As(err, &cleanup) {
		t.Fatalf("want *CleanupError, got %v", err)
	}
	if !errors.Is(err, primary) {
		t.Errorf("primary identity lost: %v", err)
	}
	assertNoSecret(t, err, secret)
	if !strings.Contains(err.Error(), "manual inspection") {
		t.Errorf("cleanup error must demand manual inspection: %q", err.Error())
	}
	if !strings.Contains(err.Error(), "drop role") {
		t.Errorf("safe cleanup stage label missing: %q", err.Error())
	}
}

func indexOf(items []string, want string) int {
	for i, item := range items {
		if item == want {
			return i
		}
	}
	return -1
}

// TestPgxDialerClonesTrustedTransportAndReplacesIdentity pins that the real
// dialer keeps the trusted endpoint/transport (including the same-host
// non-TLS fallback of the default sslmode=prefer route) and replaces only
// the administrator identity, without mutating the base configuration.
func TestPgxDialerClonesTrustedTransportAndReplacesIdentity(t *testing.T) {
	base, err := pgx.ParseConfig("postgresql://registry_admin:registry-secret@portcullis_db:5432/registry?sslmode=prefer")
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	dialer, err := NewPgxDialer(base)
	if err != nil {
		t.Fatalf("NewPgxDialer: %v", err)
	}

	spec := validSpec()
	cfg := dialer.deriveConfig(spec)
	if cfg.Host != base.Host || cfg.Port != base.Port {
		t.Errorf("endpoint changed: %s:%d -> %s:%d", base.Host, base.Port, cfg.Host, cfg.Port)
	}
	if cfg.User != spec.UserName || cfg.Password != spec.Password || cfg.Database != spec.DBName {
		t.Errorf("generated identity not applied: user=%q db=%q", cfg.User, cfg.Database)
	}
	if cfg.TLSConfig == nil {
		t.Error("trusted TLS transport was dropped")
	}
	if cfg.Tracer != nil {
		t.Error("verification config must not carry a connect tracer")
	}
	if len(cfg.Fallbacks) == 0 {
		t.Fatal("same-host transport fallback was dropped")
	}
	for i, fb := range cfg.Fallbacks {
		if fb.Host != base.Host || fb.Port != base.Port {
			t.Errorf("fallback %d points at a different server: %s:%d", i, fb.Host, fb.Port)
		}
	}
	// The administrator identity in the base configuration must be untouched.
	if base.User != "registry_admin" || base.Password != "registry-secret" || base.Database != "registry" {
		t.Errorf("base config mutated: user=%q db=%q", base.User, base.Database)
	}
}

// TestPgxDialerRejectsUntrustedEndpoint pins fail-closed construction.
func TestPgxDialerRejectsUntrustedEndpoint(t *testing.T) {
	if _, err := NewPgxDialer(nil); err == nil {
		t.Error("nil base config accepted")
	}
	base, err := pgx.ParseConfig("postgresql://u:p@portcullis_db:5432/registry")
	if err != nil {
		t.Fatal(err)
	}
	base.Host = ""
	if _, err := NewPgxDialer(base); err == nil {
		t.Error("empty host accepted")
	}
	base, _ = pgx.ParseConfig("postgresql://u:p@portcullis_db:5432/registry")
	base.Port = 0
	if _, err := NewPgxDialer(base); err == nil {
		t.Error("zero port accepted")
	}
}

// TestPgxDialerDropsDifferentHostFallbacks pins that verification can never
// silently reach a different server: transport fallbacks that target another
// host or port are dropped, while same-endpoint TLS/non-TLS fallbacks stay.
func TestPgxDialerDropsDifferentHostFallbacks(t *testing.T) {
	base, err := pgx.ParseConfig("postgresql://registry_admin:registry-secret@host_a:5432,host_b:5432/registry?sslmode=prefer")
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if len(base.Fallbacks) == 0 {
		t.Fatal("test precondition: multi-host config must have fallbacks")
	}
	sawOtherHost := false
	for _, fb := range base.Fallbacks {
		if fb.Host != base.Host {
			sawOtherHost = true
		}
	}
	if !sawOtherHost {
		t.Fatal("test precondition: fallbacks must include a different host")
	}

	dialer, err := NewPgxDialer(base)
	if err != nil {
		t.Fatalf("NewPgxDialer: %v", err)
	}
	cfg := dialer.deriveConfig(validSpec())
	for i, fb := range cfg.Fallbacks {
		if fb.Host != base.Host || fb.Port != base.Port {
			t.Errorf("fallback %d targets a different server: %s:%d", i, fb.Host, fb.Port)
		}
	}
}

// TestVerifierClosesConnectionReturnedAlongsideDialError pins the defensive
// close path: even when a dialer returns a usable connection together with an
// error, the connection is closed before compensation drops anything.
func TestVerifierClosesConnectionReturnedAlongsideDialError(t *testing.T) {
	db := &fakeExecutor{}
	conn := &verifyConn{user: validSpec().UserName, db: validSpec().DBName}
	admin := NewPostgresAdmin(db, &verifyDialer{conn: conn, err: errors.New("dial failed after connect")})

	if err := admin.Provision(context.Background(), validSpec()); err == nil {
		t.Fatal("dial failure must be surfaced")
	}
	if !conn.closed {
		t.Error("connection returned alongside a dial error was not closed")
	}
	joined := strings.Join(db.sql, " | ")
	if !strings.Contains(joined, "DROP DATABASE IF EXISTS") || !strings.Contains(joined, "DROP ROLE IF EXISTS") {
		t.Errorf("partial database/role not compensated: %s", joined)
	}
}
