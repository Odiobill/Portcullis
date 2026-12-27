package admin

import "errors"

// Validate checks command shape on both sides of the socket. Registry
// validation of the complete, merged service stays in the control plane.
func (r Request) Validate() error {
	create, edit, deleteService := r.Command == "service create", r.Command == "service edit", r.Command == "service delete"
	switch r.Command {
	case "service create", "service edit", "service show", "service list", "service delete", "status", "backup list", "caddy validate", "caddy reload":
	default:
		return errors.New("unknown command, see portcullis --help")
	}
	if (edit || deleteService || r.Command == "service show") != (r.Selector != "") {
		return errors.New("expected a service ID or domain only for show, edit or delete")
	}
	if r.DryRun && !create && !edit && !deleteService && r.Command != "caddy reload" {
		return errors.New("--dry-run requires a mutation")
	}
	if r.ProvisionDB && !create {
		return errors.New("--provision-db requires service create")
	}
	fields := r.Domains != nil || r.Target != "" || r.Address != "" || r.Port != nil || r.ClientIPHeader != nil || r.TLSMode != ""
	if !create && !edit && fields {
		return errors.New("service options require create or edit")
	}
	if edit && !fields {
		return errors.New("service edit requires at least one change")
	}
	if create && (len(r.Domains) == 0 || r.Target == "") {
		return errors.New("service create requires --domain and one target")
	}
	switch r.Target {
	case "", "host":
		if r.Address != "" {
			return errors.New("unexpected target address")
		}
	case "container", "lan", "static":
		if r.Address == "" {
			return errors.New("missing target address or static root")
		}
	default:
		return errors.New("unknown service target")
	}
	if r.Target == "static" && (r.Port != nil || r.ClientIPHeader != nil) {
		return errors.New("static sites do not accept proxy options")
	}
	if create && r.Target != "static" && r.Port == nil {
		return errors.New("proxy services require --port")
	}
	if r.Port != nil && (*r.Port < 1 || *r.Port > 65535 || *r.Port == 2019) {
		return errors.New("use a port from 1 to 65535 excluding 2019")
	}
	return nil
}
