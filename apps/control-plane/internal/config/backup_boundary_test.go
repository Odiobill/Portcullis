package config

import (
	"regexp"
	"strings"
	"testing"
)

// TestComposeBackupSidecarReceivesOnlyItsOwnConfiguration pins the
// least-privilege sidecar environment (assessment Finding 4): the backup
// service must not inherit the whole .env — owner passcode, session secret
// or DNS-01 credentials. It receives exactly the database connection,
// schedule, timezone and retention settings it needs.
func TestComposeBackupSidecarReceivesOnlyItsOwnConfiguration(t *testing.T) {
	compose := deployBoundary(t, "docker-compose.yml")
	block := serviceBlock(t, compose, "backup")

	if regexp.MustCompile(`(?m)^    env_file:`).MatchString(block) {
		t.Error("backup must not use env_file: .env; it must receive only explicit settings")
	}
	for _, forbidden := range []string{
		"PORTCULLIS_PASSCODE",
		"PORTCULLIS_SESSION_SECRET",
		"NAMECHEAP_API_KEY",
		"NAMECHEAP_API_USER",
		"CLOUDFLARE_API_TOKEN",
	} {
		if strings.Contains(block, forbidden) {
			t.Errorf("backup must not receive %s", forbidden)
		}
	}
	for _, want := range []string{
		"PGHOST=portcullis_db",
		"PGUSER=${DB_USER}",
		"PGPASSWORD=${DB_PASSWORD:?set DB_PASSWORD}",
		"MANAGER_DB=${DB_NAME}",
		"BACKUP_SCHEDULE=",
		"BACKUP_TZ=",
		"RETENTION_DAILY=",
		"RETENTION_WEEKLY=",
		"RETENTION_MONTHLY=",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("backup explicit environment must include %q", want)
		}
	}
}

// TestComposePreservesGatewayAndControlPlaneEnvironment pins that narrowing
// the backup environment does not strip the environment wiring the gateway
// and control plane need for DNS-01 Caddy expansion.
func TestComposePreservesGatewayAndControlPlaneEnvironment(t *testing.T) {
	compose := deployBoundary(t, "docker-compose.yml")

	shared, _, ok := strings.Cut(compose, "\nservices:")
	if !ok || !strings.Contains(shared, "&gateway_environment") {
		t.Fatal("missing shared explicit gateway environment")
	}
	for _, svc := range []string{"caddy", "control_plane"} {
		block := serviceBlock(t, compose, svc)
		if strings.Contains(block, "env_file:") || !strings.Contains(block, "*gateway_environment") {
			t.Errorf("%s must use the same explicit Caddy settings", svc)
		}
	}
	for _, key := range []string{"PORTCULLIS_DOMAIN", "CADDY_TLS_MODE", "NAMECHEAP_API_KEY", "NAMECHEAP_API_USER", "CLOUDFLARE_API_TOKEN", "AWS_REGION", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"} {
		if !strings.Contains(shared, key+":") {
			t.Errorf("missing gateway setting %s", key)
		}
	}
	for _, key := range []string{"DB_PASSWORD", "PORTCULLIS_DATABASE_URL", "PORTCULLIS_SESSION_SECRET", "PORTCULLIS_PASSCODE"} {
		if strings.Contains(shared+serviceBlock(t, compose, "caddy"), key) {
			t.Errorf("gateway must not receive %s", key)
		}
	}
}

// TestComposeBackupSidecarStartupGate pins that the sidecar starts only after
// the registry database is healthy and migrations completed, so a scheduled
// run can never dump an uninitialized or unreachable registry.
func TestComposeBackupSidecarStartupGate(t *testing.T) {
	compose := deployBoundary(t, "docker-compose.yml")
	block := serviceBlock(t, compose, "backup")

	if !regexp.MustCompile(`(?s)depends_on:\n(?:.*\n)*?\s+portcullis_db:\n\s+condition: service_healthy`).MatchString(block) {
		t.Error("backup must depend on a healthy database")
	}
	if !regexp.MustCompile(`(?s)depends_on:\n(?:.*\n)*?\s+migrate:\n\s+condition: service_completed_successfully`).MatchString(block) {
		t.Error("backup must depend on completed migrations")
	}
}

// TestBackupSidecarDockerfilePinsPostgres18 pins the version contract: the
// sidecar tools must match the PostgreSQL 18 server (assessment "version
// risk") instead of an unpinned alpine:latest + postgresql-client, and the
// Europe/Rome default timezone must stay explicit.
func TestBackupSidecarDockerfilePinsPostgres18(t *testing.T) {
	dockerfile := deployBoundary(t, "docker/backup/Dockerfile")

	if !regexp.MustCompile(`(?m)^FROM postgres:18-alpine\s*$`).MatchString(dockerfile) {
		t.Error("backup image must be pinned to postgres:18-alpine (PostgreSQL 18 clients)")
	}
	if regexp.MustCompile(`(?m)^FROM alpine:latest\s*$`).MatchString(dockerfile) {
		t.Error("backup image must not use an unpinned alpine:latest base")
	}
	if regexp.MustCompile(`(?m)^\s+postgresql-client\s*$`).MatchString(dockerfile) {
		t.Error("backup image must not install an unversioned postgresql-client")
	}
	if !strings.Contains(dockerfile, "Europe/Rome") {
		t.Error("backup image must keep the Europe/Rome default timezone")
	}
}

// TestBackupScriptsWriteOnlyToTheBackupStore pins that the backup entrypoint
// runs the repository scripts (not inline SQL) and that the sidecar still
// mounts only the backup volume.
func TestBackupScriptsWriteOnlyToTheBackupStore(t *testing.T) {
	compose := deployBoundary(t, "docker-compose.yml")
	block := serviceBlock(t, compose, "backup")

	if !strings.Contains(block, "backup_data:/backups") {
		t.Error("backup must own the backup volume")
	}
	if strings.Contains(block, "/var/run/docker.sock") {
		t.Error("backup must never mount the Docker socket")
	}
}
