package provision

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrVerifierUnavailable is returned before any object is created when
// provisioning is attempted without an injected verification dialer: a
// generated credential must never be reported as usable without a fresh
// connection proving it.
var ErrVerifierUnavailable = errors.New("provision: generated-credential verifier is unavailable")

// ErrVerificationFailed is the material condition for a generated
// credential that could not prove the expected database/user identity.
var ErrVerificationFailed = errors.New("provision: generated-credential verification failed")

// ErrIdentityMismatch is the specific verification failure where the fresh
// connection authenticated as an unexpected database or user.
var ErrIdentityMismatch = fmt.Errorf("%w: connection identity did not match", ErrVerificationFailed)

// Conn is the minimal fresh-connection surface used to verify a generated
// credential: bounded read-only queries and an always-attempted close.
// *pgx.Conn satisfies it.
type Conn interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Close(ctx context.Context) error
}

// Dialer opens a fresh connection using exactly the generated database,
// user and password against a trusted, server-configured endpoint. It must
// never reuse the administrator executor/pool, ambient credential sources
// (environment, password file, service), or an owner-supplied host.
type Dialer interface {
	Dial(ctx context.Context, spec Spec) (Conn, error)
}

// Bounded verification/compensation budgets. Every verifier and cleanup
// context is bounded; there is no unbounded wait or retry goroutine.
const (
	defaultVerifyTimeout  = 5 * time.Second
	defaultCloseTimeout   = 5 * time.Second
	defaultCleanupTimeout = 10 * time.Second
)

// Read-only verification statements. They contain no credentials and no
// owner input.
const (
	identityQuery     = `SELECT current_user, current_database()`
	connectivityQuery = `SELECT 1`
)

// stageError is a redacted provisioning failure. Its message names only the
// failing stage, never raw SQL, DSNs, or credentials. The underlying cause
// is preserved so errors.Is/As classification keeps working for callers
// that explicitly unwrap it.
type stageError struct {
	stage string
	cause error
}

func (e *stageError) Error() string { return "provision: " + e.stage + " failed" }
func (e *stageError) Unwrap() error { return e.cause }

// PgxDialer opens fresh verification connections from a trusted endpoint and
// transport policy cloned from the registry pool configuration. Only the
// administrator identity is replaced with the generated database, user and
// password; host, port, TLS settings and same-endpoint fallbacks (for
// example the default sslmode=prefer route) are preserved.
type PgxDialer struct {
	base    *pgx.ConnConfig
	connect func(context.Context, *pgx.ConnConfig) (*pgx.Conn, error)
}

// NewPgxDialer builds a verifier dialer over a trusted, already-parsed
// endpoint configuration and takes a private copy. A missing endpoint, host
// or port fails closed.
func NewPgxDialer(base *pgx.ConnConfig) (*PgxDialer, error) {
	if base == nil {
		return nil, errors.New("provision: verification requires a trusted endpoint configuration")
	}
	if base.Host == "" || base.Port == 0 {
		return nil, errors.New("provision: verification requires a trusted endpoint host and port")
	}
	return &PgxDialer{base: base.Copy(), connect: pgx.ConnectConfig}, nil
}

// Dial opens a fresh connection for exactly the generated spec.
func (d *PgxDialer) Dial(ctx context.Context, spec Spec) (Conn, error) {
	conn, err := d.connect(ctx, d.deriveConfig(spec))
	// Converting a nil *pgx.Conn directly to Conn produces a non-nil
	// interface. Preserve a true nil on driver failure so the defensive
	// close path never dereferences a nil pointer.
	if conn == nil {
		return nil, err
	}
	return conn, err
}

// deriveConfig clones the trusted endpoint/transport policy and replaces
// only the administrator identity with the generated database/user/password.
// Host, port, TLS settings and same-endpoint fallbacks are preserved, so the
// accepted default Compose route (TLS with a same-host non-TLS fallback) is
// never silently changed. Fallbacks that target a different server are
// dropped: verification may alternate transport but never endpoint.
func (d *PgxDialer) deriveConfig(spec Spec) *pgx.ConnConfig {
	cfg := d.base.Copy()
	cfg.User = spec.UserName
	cfg.Password = spec.Password
	cfg.Database = spec.DBName
	cfg.Fallbacks = sameEndpointFallbacks(cfg.Host, cfg.Port, cfg.Fallbacks)
	// A connect tracer would receive the copied configuration, whose cached
	// original connection string still names the administrator identity.
	// Verification needs no tracer, so drop it rather than risk echoing it.
	cfg.Tracer = nil
	return cfg
}

// sameEndpointFallbacks keeps only fallbacks that target the same trusted
// host and port as the primary configuration.
func sameEndpointFallbacks(host string, port uint16, fallbacks []*pgconn.FallbackConfig) []*pgconn.FallbackConfig {
	var out []*pgconn.FallbackConfig
	for _, fb := range fallbacks {
		if fb == nil || fb.Host != host || fb.Port != port {
			continue
		}
		out = append(out, fb)
	}
	return out
}

// verify proves, inside a bounded context, that the generated credential
// authenticates as exactly the expected user against exactly the expected
// database over the control plane's trusted route. The connection is always
// closed (with an independent bounded context) before verify returns, so no
// cleanup DROP can run while the verifier connection is still open.
func (a *PostgresAdmin) verify(ctx context.Context, spec Spec) error {
	if a.dialer == nil {
		return &stageError{stage: "verify", cause: ErrVerifierUnavailable}
	}
	qctx, cancel := context.WithTimeout(ctx, a.verifyBudget())
	defer cancel()

	conn, err := a.dialer.Dial(qctx, spec)
	if err != nil {
		// Defense in depth: a dialer that returns a usable connection
		// alongside an error must still be closed before any DROP.
		if conn != nil {
			_ = a.closeVerifier(ctx, conn)
		}
		return &stageError{stage: "verify connect", cause: err}
	}

	if conn == nil {
		return &stageError{stage: "verify connect", cause: ErrVerificationFailed}
	}
	verifyErr := a.checkIdentity(qctx, conn, spec)
	closeErr := a.closeVerifier(ctx, conn)
	switch {
	case verifyErr != nil && closeErr != nil:
		return &stageError{stage: "verify", cause: errors.Join(verifyErr, closeErr)}
	case verifyErr != nil:
		return verifyErr
	case closeErr != nil:
		return &stageError{stage: "verify close", cause: closeErr}
	default:
		return nil
	}
}

// checkIdentity runs the bounded read-only identity and connectivity checks
// and rejects any connection whose authenticated identity is not exactly the
// generated database/user.
func (a *PostgresAdmin) checkIdentity(ctx context.Context, conn Conn, spec Spec) error {
	if err := ctx.Err(); err != nil {
		return &stageError{stage: "verify context", cause: err}
	}
	var user, database string
	if err := conn.QueryRow(ctx, identityQuery).Scan(&user, &database); err != nil {
		return &stageError{stage: "verify identity query", cause: err}
	}
	var one int
	if err := conn.QueryRow(ctx, connectivityQuery).Scan(&one); err != nil {
		return &stageError{stage: "verify connectivity query", cause: err}
	}
	if err := ctx.Err(); err != nil {
		return &stageError{stage: "verify context", cause: err}
	}
	if user != spec.UserName || database != spec.DBName {
		return &stageError{stage: "verify identity", cause: ErrIdentityMismatch}
	}
	return nil
}

// closeVerifier closes the verifier connection with an independent bounded
// context, so a canceled request or verification context cannot leave the
// connection open ahead of the compensating DROPs.
func (a *PostgresAdmin) closeVerifier(ctx context.Context, conn Conn) error {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.closeBudget())
	defer cancel()
	return conn.Close(cctx)
}

// compensate runs the provisioner's OWN partial-work cleanup under an
// independent bounded context, so request/verification cancellation cannot
// suppress the database/role compensation.
func (a *PostgresAdmin) compensate(ctx context.Context, primary error, statements ...string) error {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.cleanupBudget())
	defer cancel()
	return a.cleanup(cctx, primary, statements...)
}

func (a *PostgresAdmin) verifyBudget() time.Duration {
	if a.verifyTimeout <= 0 {
		return defaultVerifyTimeout
	}
	return a.verifyTimeout
}

func (a *PostgresAdmin) closeBudget() time.Duration {
	if a.closeTimeout <= 0 {
		return defaultCloseTimeout
	}
	return a.closeTimeout
}

func (a *PostgresAdmin) cleanupBudget() time.Duration {
	if a.cleanupTimeout <= 0 {
		return defaultCleanupTimeout
	}
	return a.cleanupTimeout
}
