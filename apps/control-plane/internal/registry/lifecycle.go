package registry

import (
	"context"
	"errors"
	"fmt"
	"time"

	"portcullis/control-plane/internal/provision"
)

// defaultCompensationTimeout bounds the independent registry work
// after a file mutation. Caddy commands have their own time limits.
const defaultCompensationTimeout = 10 * time.Second

// CompensationError reports an operation failure whose compensation also
// failed. It is always distinct from the plain operation error and must
// never be reported as success; the owner may need to inspect both the
// registry and the generated files manually.
type CompensationError struct {
	// Operation names the lifecycle operation ("create", "edit", "delete").
	Operation string
	// Primary is the original operation failure.
	Primary error
	// Compensate is the failure of the compensation itself.
	Compensate error
}

func (e *CompensationError) Error() string {
	return fmt.Sprintf("registry: %s failed and compensation also failed; manual inspection required: primary: %v; compensate: %v",
		e.Operation, e.Primary, e.Compensate)
}

func (e *CompensationError) Unwrap() error { return e.Primary }

// ErrCompensationFailed matches any CompensationError via errors.Is.
var ErrCompensationFailed = errors.New("registry: compensation failed")

func (e *CompensationError) Is(target error) bool { return target == ErrCompensationFailed }

// ErrProvisioningRolledBack marks a provisioning failure only after both
// the provisioner and service lifecycle have finished cleanup.
var ErrProvisioningRolledBack = errors.New("registry: provisioning rolled back")

// ErrProvisionedService is returned when an operation would affect a
// service that carries provisioned database identifiers, but the operation
// cannot do so safely (deletion: automatic database decommissioning is not
// implemented).
var ErrProvisionedService = errors.New("registry: service has a provisioned database; automatic database decommissioning is not available")

// Provisioner provisions one isolated project database and role for an
// opted-in service. Implemented by provision.PostgresAdmin; injected so
// tests never connect to PostgreSQL.
type Provisioner interface {
	Provision(ctx context.Context, spec provision.Spec) error
}

// Lifecycle orchestrates the authenticated service lifecycle across the
// repository and the rollback-safe generated-Caddyfile Store. Compensation
// ordering:
//
//   - create: persist, then deploy; on deploy failure the freshly persisted
//     record is removed (repo delete).
//   - edit: read prior, persist change, then deploy; on deploy failure the
//     prior record is restored (repo update with the prior record).
//   - delete: remove the generated Caddyfile first, then delete the record;
//     if the DB delete fails, the prior generated Caddyfile is restored via
//     the authoritative Slice-2 deploy path (never direct file writes).
//
// A compensation failure is surfaced as *CompensationError and never as
// success. sites/manual is never touched: the Store is scoped to the
// generated directory only.
type Lifecycle struct {
	// All sites share one Caddy configuration. Hold this gate from the first
	// registry read through deployment and any compensation, even across IDs.
	mutations chan struct{}
	repo      ServiceRepository
	store     *Store
	newID     func() string
	// Provisioner, when set, enables opt-in project database provisioning
	// during creation.
	Provisioner Provisioner
	// CompensationTimeout bounds registry cleanup after deployment or
	// removal. Zero selects the default.
	CompensationTimeout time.Duration
}

// NewLifecycle returns a Lifecycle. newID must generate opaque, unique
// service IDs; nil selects the built-in cryptographic generator.
func NewLifecycle(repo ServiceRepository, store *Store, newID func() string) *Lifecycle {
	if newID == nil {
		newID = defaultNewID
	}
	return &Lifecycle{repo: repo, store: store, newID: newID, mutations: make(chan struct{}, 1)}
}

func (l *Lifecycle) lock(ctx context.Context) error {
	select {
	case l.mutations <- struct{}{}:
		if err := ctx.Err(); err != nil {
			l.unlock()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *Lifecycle) unlock() { <-l.mutations }

// Reload waits for in-flight file and registry changes before reading disk.
func (l *Lifecycle) Reload(ctx context.Context) error {
	if err := l.lock(ctx); err != nil {
		return err
	}
	defer l.unlock()
	return l.store.apply()
}

func defaultNewID() string {
	id, err := NewServiceID()
	if err != nil {
		// Entropy failure is a hard stop; panic is unacceptable in a
		// request path, so surface a deterministic unusable ID that fails
		// validation downstream.
		return ""
	}
	return id
}

// prepare normalizes domains and validates before any effect.
func prepare(s Service) (Service, error) {
	domains, err := NormalizeDomains(s.Domains)
	if err != nil {
		return Service{}, err
	}
	s.Domains = domains
	s.ClientIPHeader = normalizeClientIPHeader(s.ClientIPHeader)
	if err := s.Validate(); err != nil {
		return Service{}, err
	}
	return s, nil
}

// Create generates a server-side opaque ID (any form-supplied ID is
// ignored), persists the service, and deploys its generated Caddyfile. If
// deployment fails, the freshly persisted record is removed.
func (l *Lifecycle) Create(ctx context.Context, s Service) (Service, error) {
	if err := l.lock(ctx); err != nil {
		return Service{}, err
	}
	defer l.unlock()

	s.ID = l.newID()
	prepared, err := prepare(s)
	if err != nil {
		return Service{}, err
	}
	if err := l.createAndDeploy(ctx, prepared); err != nil {
		return Service{}, err
	}
	return prepared, nil
}

// createAndDeploy runs under the caller's mutation lock for both kinds
// of creation. A disconnected client must not cancel registry cleanup.
func (l *Lifecycle) createAndDeploy(ctx context.Context, prepared Service) error {
	if err := l.repo.Create(ctx, prepared); err != nil {
		return err
	}
	if err := l.store.Deploy(prepared); err != nil {
		cctx, cancel := l.compensationContext(ctx)
		defer cancel()
		if cerr := l.repo.Delete(cctx, prepared.ID); cerr != nil {
			return &CompensationError{Operation: "create", Primary: err, Compensate: cerr}
		}
		return err
	}
	return nil
}

// Edit persists changes to an existing service and redeploys its generated
// Caddyfile. The prior record is preserved; if deployment fails, the prior
// record is restored.
func (l *Lifecycle) Edit(ctx context.Context, s Service) (Service, error) {
	if err := l.lock(ctx); err != nil {
		return Service{}, err
	}
	defer l.unlock()

	prepared, err := prepare(s)
	if err != nil {
		return Service{}, err
	}
	prior, err := l.repo.Get(ctx, prepared.ID)
	if err != nil {
		return Service{}, err
	}
	return l.edit(ctx, prior, prepared)
}

func (l *Lifecycle) edit(ctx context.Context, prior, prepared Service) (Service, error) {
	// Database identifiers are immutable server-owned metadata: an owner
	// edit form never carries them, and caller-supplied values must never
	// clear or alter them. Otherwise an edit would strip the marker that
	// keeps deletion fail-closed and could orphan the real project database.
	prepared.DBName = prior.DBName
	prepared.DBUser = prior.DBUser
	if err := l.repo.Update(ctx, prepared); err != nil {
		return Service{}, err
	}
	if err := l.store.Deploy(prepared); err != nil {
		cctx, cancel := l.compensationContext(ctx)
		defer cancel()
		if cerr := l.repo.Update(cctx, prior); cerr != nil {
			return Service{}, &CompensationError{Operation: "edit", Primary: err, Compensate: cerr}
		}
		return Service{}, err
	}
	return prepared, nil
}

// Delete removes the generated Caddyfile first, then deletes the record. If
// the DB deletion fails, the prior generated Caddyfile is restored through
// the Slice-2 deploy path. Services with provisioned database identifiers
// fail closed before any effect: automatic database decommissioning is not
// implemented and deleting the record would orphan the database.
func (l *Lifecycle) Delete(ctx context.Context, id string) (Service, error) {
	if err := validateID(id); err != nil {
		return Service{}, err
	}
	return l.DeleteSelected(ctx, id, false)
}

// DeleteSelected resolves the selector and checks deletion policy while locked.
func (l *Lifecycle) DeleteSelected(ctx context.Context, selector string, preview bool) (Service, error) {
	if err := l.lock(ctx); err != nil {
		return Service{}, err
	}
	defer l.unlock()
	prior, err := l.resolveLocked(ctx, selector)
	if err != nil {
		return Service{}, err
	}
	if prior.DBName != "" || prior.DBUser != "" {
		return prior, fmt.Errorf("%w", ErrProvisionedService)
	}
	if err := ctx.Err(); err != nil {
		return prior, err
	}
	if preview {
		return prior, nil
	}
	return prior, l.deleteUnchecked(ctx, prior)
}

// deleteUnchecked performs the Caddyfile-removal-then-record-delete with
// restore. It is the shared implementation for owner-initiated deletion of
// unprovisioned services and for internal compensation of a partially
// provisioned creation (where removing the just-created database-less
// record is the required cleanup).
func (l *Lifecycle) deleteUnchecked(ctx context.Context, prior Service) error {
	if err := l.store.Remove(prior.ID); err != nil {
		return err
	}
	// Once removal is active, finish the registry change independently of
	// the request. Start the budget here so validation and reload cannot
	// consume the database cleanup deadline.
	cctx, cancel := l.compensationContext(ctx)
	defer cancel()
	if err := l.repo.Delete(cctx, prior.ID); err != nil {
		if rerr := l.store.Deploy(prior); rerr != nil {
			return &CompensationError{Operation: "delete", Primary: err, Compensate: rerr}
		}
		return err
	}
	return nil
}

// List and Get wait for deployment and any compensation before reporting
// registry state. This matters when an operator checks an uncertain result.
func (l *Lifecycle) List(ctx context.Context) ([]Service, error) {
	if err := l.lock(ctx); err != nil {
		return nil, err
	}
	defer l.unlock()
	return l.repo.List(ctx)
}

// Get returns one registered service.
func (l *Lifecycle) Get(ctx context.Context, id string) (Service, error) {
	if err := l.lock(ctx); err != nil {
		return Service{}, err
	}
	defer l.unlock()
	return l.getLocked(ctx, id)
}

func (l *Lifecycle) getLocked(ctx context.Context, id string) (Service, error) {
	if err := validateID(id); err != nil {
		return Service{}, err
	}
	return l.repo.Get(ctx, id)
}

// CreateProvisioned is the opt-in variant of Create: after the service is
// persisted and deployed, one isolated project database and role are
// provisioned with server-derived identifiers and a cryptographically
// random password. If provisioning fails, the accepted lifecycle
// compensation path removes the service again (generated Caddyfile first,
// then the record); a failed compensation surfaces as *CompensationError
// and is never success. The generated password is returned exactly once in
// the Credential and is never persisted or logged.
func (l *Lifecycle) CreateProvisioned(ctx context.Context, s Service) (Service, *provision.Credential, error) {
	if err := l.lock(ctx); err != nil {
		return Service{}, nil, err
	}
	defer l.unlock()

	if l.Provisioner == nil {
		return Service{}, nil, errors.New("registry: database provisioning is not available")
	}
	s.ID = l.newID()
	prepared, err := prepare(s)
	if err != nil {
		return Service{}, nil, err
	}
	dbName, dbUser, err := provision.Identifiers(prepared.ID)
	if err != nil {
		return Service{}, nil, err
	}
	prepared.DBName, prepared.DBUser = dbName, dbUser

	if err := l.createAndDeploy(ctx, prepared); err != nil {
		return Service{}, nil, err
	}

	password, err := provision.GeneratePassword()
	if err != nil {
		return Service{}, nil, l.compensateProvisionedCreate(ctx, prepared, err)
	}
	spec := provision.Spec{DBName: dbName, UserName: dbUser, Password: password}
	if perr := l.Provisioner.Provision(ctx, spec); perr != nil {
		delErr := l.deleteUnchecked(ctx, prepared)
		var cleanup *provision.CleanupError
		isCleanupFailure := errors.As(perr, &cleanup)

		switch {
		case delErr != nil:
			// Registry/Caddy compensation failed: preserve both material
			// errors (including any provisioner cleanup failure inside
			// perr) as a failed compensation.
			primary := perr
			if isCleanupFailure {
				primary = cleanup
			}
			return Service{}, nil, &CompensationError{Operation: "create-provision", Primary: primary, Compensate: delErr}
		case isCleanupFailure:
			// Registry/Caddy cleanup succeeded, but the provisioner could
			// not remove its own partial database/role: this is a failed
			// compensation and must surface as manual-inspection evidence,
			// never as a complete-rollback claim.
			return Service{}, nil, &CompensationError{
				Operation:  "create-provision",
				Primary:    cleanup.Primary,
				Compensate: errors.Join(cleanup.Failures...),
			}
		default:
			return Service{}, nil, fmt.Errorf("%w: %w", ErrProvisioningRolledBack, perr)
		}
	}
	return prepared, &provision.Credential{DBName: dbName, DBUser: dbUser, Password: password}, nil
}

// compensateProvisionedCreate removes a partially provisioned creation via
// the accepted lifecycle delete path, surfacing failed compensation
// distinctly.
func (l *Lifecycle) compensateProvisionedCreate(ctx context.Context, prepared Service, primary error) error {
	if err := l.deleteUnchecked(ctx, prepared); err != nil {
		return &CompensationError{Operation: "create-provision", Primary: primary, Compensate: err}
	}
	return primary
}

// compensationContext returns an independent, bounded context for
// registry compensation. context.WithoutCancel detaches it from request
// or verification cancellation, while the timeout keeps the cleanup bounded.
func (l *Lifecycle) compensationContext(ctx context.Context) (context.Context, context.CancelFunc) {
	timeout := l.CompensationTimeout
	if timeout <= 0 {
		timeout = defaultCompensationTimeout
	}
	return context.WithTimeout(context.WithoutCancel(ctx), timeout)
}
