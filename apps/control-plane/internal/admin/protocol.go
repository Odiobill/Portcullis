// Package admin defines the private, versioned host CLI protocol.
// Only the control plane holds registry credentials or operates Caddy.
package admin

import "time"

const DefaultSocket = "/run/portcullis/admin.sock"
const SocketEnv = "PORTCULLIS_ADMIN_SOCKET"

type Request struct {
	Command        string   `json:"command"`
	Selector       string   `json:"selector,omitempty"`
	Domains        []string `json:"domains,omitempty"`
	Target         string   `json:"target,omitempty"`
	Address        string   `json:"address,omitempty"`
	Port           *int     `json:"port,omitempty"`
	TLSMode        string   `json:"tls_mode,omitempty"`
	ClientIPHeader *string  `json:"client_ip_header,omitempty"`
	ProvisionDB    bool     `json:"provision_db,omitempty"`
	DryRun         bool     `json:"dry_run,omitempty"`
}

type Service struct {
	ID             string   `json:"id,omitempty"`
	Domains        []string `json:"domains"`
	Target         string   `json:"target"`
	Address        string   `json:"address"`
	Port           int      `json:"port,omitempty"`
	TLSMode        string   `json:"tls_mode"`
	ClientIPHeader string   `json:"client_ip_header,omitempty"`
	DBName         string   `json:"db_name,omitempty"`
	DBUser         string   `json:"db_user,omitempty"`
}

type Backup struct {
	Name     string    `json:"name"`
	Database string    `json:"database,omitempty"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
}

// Result is safe for stdout. Non-nil empty lists encode as [].
type Result struct {
	Command     string    `json:"command"`
	DryRun      bool      `json:"dry_run"`
	ProvisionDB bool      `json:"provision_db,omitempty"`
	Service     *Service  `json:"service,omitempty"`
	Services    []Service `json:"services,omitzero"`
	Backups     []Backup  `json:"backups,omitzero"`
	Caddyfile   string    `json:"caddyfile,omitempty"`
	Status      string    `json:"status,omitempty"`
	Error       string    `json:"error,omitempty"`
}

type Credential struct {
	DBName   string `json:"db_name"`
	DBUser   string `json:"db_user"`
	Password string `json:"password"`
}

// Reply is private to the socket. Never print it or log it.
type Reply struct {
	Result
	Credential *Credential `json:"credential,omitempty"`
}
