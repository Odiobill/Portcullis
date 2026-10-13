package provision

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type cancelOnDial struct {
	cancel context.CancelFunc
	conn   Conn
}

func (d cancelOnDial) Dial(context.Context, Spec) (Conn, error) {
	d.cancel()
	return d.conn, nil
}

func TestCanceledVerificationCannotReportSuccess(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conn := &verifyConn{user: validSpec().UserName, db: validSpec().DBName}
	exec := &fakeExecutor{}
	admin := NewPostgresAdmin(exec, cancelOnDial{cancel: cancel, conn: conn})
	err := admin.Provision(ctx, validSpec())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled verification reported success or lost condition: %v", err)
	}
	if !conn.closed {
		t.Fatal("connection not closed")
	}
	if len(exec.sql) != 5 {
		t.Fatalf("new objects not compensated: %d statements", len(exec.sql))
	}
	for _, err := range exec.ctxErrs[3:] {
		if err != nil {
			t.Fatal("cleanup inherited cancellation")
		}
	}
}

func TestPgxDialerNormalizesNilDriverConnection(t *testing.T) {
	base, err := pgx.ParseConfig("postgresql://fixture_admin@fixture.invalid:5432/registry")
	if err != nil {
		t.Fatal(err)
	}
	dialer, err := NewPgxDialer(base)
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("synthetic driver failure")
	dialer.connect = func(context.Context, *pgx.ConnConfig) (*pgx.Conn, error) {
		return nil, failure
	}
	conn, err := dialer.Dial(context.Background(), validSpec())
	if conn != nil {
		t.Fatal("nil *pgx.Conn became a non-nil interface; close would panic after authentication failure")
	}
	if !errors.Is(err, failure) {
		t.Fatalf("driver failure lost: %v", err)
	}
}

func TestNilVerificationConnectionFailsWithoutPanic(t *testing.T) {
	exec := &fakeExecutor{}
	admin := NewPostgresAdmin(exec, &verifyDialer{})
	err := admin.Provision(context.Background(), validSpec())
	if err == nil {
		t.Fatal("nil connection must fail")
	}
	if len(exec.sql) != 5 {
		t.Fatal("nil connection failure did not compensate")
	}
}

type boundedRow struct{ ctx context.Context }

func (r boundedRow) Scan(...any) error { <-r.ctx.Done(); return r.ctx.Err() }

type boundedConn struct {
	verifyConn
	blockQuery      bool
	blockClose      bool
	queryDeadline   time.Time
	closeContextErr error
}

func (c *boundedConn) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.queryDeadline, _ = ctx.Deadline()
	if c.blockQuery {
		return boundedRow{ctx: ctx}
	}
	return c.verifyConn.QueryRow(ctx, sql, args...)
}
func (c *boundedConn) Close(ctx context.Context) error {
	c.closeContextErr = ctx.Err()
	_ = c.verifyConn.Close(ctx)
	if c.blockClose {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func TestVerificationQueryAndCloseHaveIndependentBudgets(t *testing.T) {
	for _, stage := range []string{"query", "close"} {
		t.Run(stage, func(t *testing.T) {
			conn := &boundedConn{verifyConn: verifyConn{user: validSpec().UserName, db: validSpec().DBName}, blockQuery: stage == "query", blockClose: stage == "close"}
			exec := &fakeExecutor{}
			admin := NewPostgresAdmin(exec, &verifyDialer{conn: conn})
			admin.verifyTimeout, admin.closeTimeout = 20*time.Millisecond, 20*time.Millisecond
			start := time.Now()
			err := admin.Provision(context.Background(), validSpec())
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("blocked %s must time out: %v", stage, err)
			}
			if time.Since(start) > 2*time.Second {
				t.Fatal("unbounded verification")
			}
			if conn.queryDeadline.IsZero() || conn.closeDeadline.IsZero() {
				t.Fatal("missing query/close deadline")
			}
			if conn.closeContextErr != nil {
				t.Fatal("close inherited expired verification context")
			}
			if !conn.closed || len(exec.sql) != 5 {
				t.Fatal("close/compensation missing")
			}
			for _, err := range exec.ctxErrs[3:] {
				if err != nil {
					t.Fatal("cleanup inherited expired verification")
				}
			}
		})
	}
}
