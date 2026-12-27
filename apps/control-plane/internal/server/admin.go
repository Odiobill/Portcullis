package server

import (
	"context"
	"errors"
	"time"

	"portcullis/control-plane/internal/admin"
	"portcullis/control-plane/internal/backups"
	"portcullis/control-plane/internal/provision"
	"portcullis/control-plane/internal/registry"
)

// AdminCommand is registered only on the owner socket. All writes use the
// same lifecycle instance as the dashboard, including its mutation lock.
func (s *Server) AdminCommand(ctx context.Context, r admin.Request) admin.Reply {
	out := admin.Result{Command: r.Command, DryRun: r.DryRun, ProvisionDB: r.ProvisionDB}
	if err := r.Validate(); err != nil {
		out.Error = err.Error()
		return admin.Reply{Result: out}
	}
	var err error
	var credential *admin.Credential
	switch r.Command {
	case "status":
		probe, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if s.pinger == nil || s.pinger.Ping(probe) != nil {
			out.Error = "registry unavailable"
		} else {
			out.Status = "ready"
		}
	case "backup list":
		if s.backups == nil {
			out.Error = "backup inventory unavailable"
			break
		}
		files, listErr := s.backups.List()
		if listErr != nil {
			err = listErr
			break
		}
		out.Backups = make([]admin.Backup, 0, len(files))
		for _, f := range files {
			out.Backups = append(out.Backups, admin.Backup{Name: f.Name, Database: f.Database, Size: f.Size, Modified: f.ModTime})
		}
	default:
		if s.lifecycle == nil {
			out.Error = "service registry unavailable"
			break
		}
		switch r.Command {
		case "caddy validate", "caddy reload":
			if r.Command == "caddy validate" || r.DryRun {
				err = s.lifecycle.ValidateCaddy(ctx)
			} else {
				err = s.lifecycle.Reload(ctx)
			}
		case "service list":
			var services []registry.Service
			services, err = s.lifecycle.List(ctx)
			if err == nil {
				out.Services = make([]admin.Service, 0, len(services))
				for _, v := range services {
					out.Services = append(out.Services, adminService(v))
				}
			}
		default:
			credential, err = s.adminServiceCommand(ctx, r, &out)
		}
	}
	if err != nil {
		out.Error = adminError(err)
	}
	return admin.Reply{Result: out, Credential: credential}
}

func adminService(v registry.Service) admin.Service {
	a := admin.Service{
		ID: v.ID, Domains: v.Domains, TLSMode: string(v.TLSMode),
		Target: v.ProxyTarget(), Address: v.ProxyContainer, Port: v.ProxyPort,
		ClientIPHeader: v.ClientIPHeader, DBName: v.DBName, DBUser: v.DBUser,
	}
	if v.Type == registry.TypeStatic {
		a.Target, a.Address = "static", v.StaticRoot
	}
	return a
}

func (s *Server) adminServiceCommand(ctx context.Context, r admin.Request, out *admin.Result) (*admin.Credential, error) {
	patch := func(v *registry.Service) error {
		if r.Domains != nil {
			v.Domains = r.Domains
		}
		if r.TLSMode != "" {
			v.TLSMode = registry.TLSMode(r.TLSMode)
		}
		switch r.Target {
		case "static":
			v.Type, v.StaticRoot = registry.TypeStatic, r.Address
			v.ProxyContainer, v.ProxyPort, v.ClientIPHeader = "", 0, ""
		case "container", "host", "lan":
			v.Type, v.StaticRoot, v.ProxyContainer = registry.TypeProxy, "", r.Address
			if r.Target == "host" {
				v.ProxyContainer = registry.HostGateway
			}
			if v.ProxyTarget() != r.Target {
				return registry.ErrInvalidService
			}
		}
		if r.Port != nil {
			v.ProxyPort = *r.Port
		}
		if r.ClientIPHeader != nil {
			v.ClientIPHeader = *r.ClientIPHeader
		}
		return nil
	}
	var v registry.Service
	var err error
	var cred *provision.Credential
	switch r.Command {
	case "service create":
		v.TLSMode = registry.TLSACME
		if err := patch(&v); err != nil {
			return nil, err
		}
		preview, errPreview := s.lifecycle.PreviewCreate(v, r.ProvisionDB)
		if errPreview != nil {
			// Only preflight validation errors, never database/operator errors.
			out.Error = errPreview.Error()
			return nil, nil
		}
		switch {
		case r.DryRun:
			v = preview
		case r.ProvisionDB:
			v, cred, err = s.lifecycle.CreateProvisioned(ctx, v)
		default:
			v, err = s.lifecycle.Create(ctx, v)
		}
	case "service edit":
		v, err = s.lifecycle.EditSelected(ctx, r.Selector, r.DryRun, patch)
	case "service show":
		v, err = s.lifecycle.Resolve(ctx, r.Selector)
	case "service delete":
		v, err = s.lifecycle.DeleteSelected(ctx, r.Selector, r.DryRun)
	}
	if err != nil {
		return nil, err
	}
	if r.DryRun && r.Command != "service delete" {
		out.Caddyfile, err = registry.GenerateSiteBlock(v)
		if err != nil {
			return nil, err
		}
		if r.Command == "service create" {
			v.ID = ""
		}
	}
	a := adminService(v)
	out.Service = &a
	if cred != nil {
		return &admin.Credential{DBName: cred.DBName, DBUser: cred.DBUser, Password: cred.Password}, nil
	}
	return nil, nil
}

// Never serialize driver, provisioning, or Caddy error text.
func adminError(err error) string {
	switch {
	case errors.Is(err, registry.ErrCompensationFailed):
		return "compensation failed, manual inspection required"
	case errors.Is(err, registry.ErrProvisioningRolledBack):
		return "database provisioning failed and was rolled back"
	case errors.Is(err, registry.ErrProvisionedService):
		return "cannot delete a service with a provisioned database"
	case errors.Is(err, registry.ErrNotFound):
		return "service not found"
	case errors.Is(err, registry.ErrAmbiguous):
		return registry.ErrAmbiguous.Error()
	case errors.Is(err, registry.ErrInvalidService):
		return "invalid service configuration, check target, port, domains, TLS and client IP header"
	case errors.Is(err, backups.ErrLimitExceeded):
		return "backup inventory limit exceeded"
	case errors.Is(err, backups.ErrStoreUnavailable):
		return "backup inventory unavailable"
	default:
		return "operation failed, inspect the control plane and service state before retrying"
	}
}
