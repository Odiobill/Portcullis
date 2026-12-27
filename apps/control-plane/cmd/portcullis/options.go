package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"portcullis/control-plane/internal/admin"
)

const usage = `Usage: portcullis [--json] [--socket PATH] COMMAND [OPTIONS]

  version | --version   (local CLI, no socket required)
  status
  service list
  service show ID_OR_DOMAIN
  service create --domain NAME TARGET [--provision-db [--credentials-file PATH]]
  service edit ID_OR_DOMAIN [--domain NAME] [TARGET] [--port N]
  service delete ID_OR_DOMAIN
  caddy validate | caddy reload
  backup list

Targets: --container NAME --port N | --host --port N | --lan IP --port N
         --static /srv/sites/PATH
Create or edit: repeat --domain for aliases (replaces the full list on edit),
  --tls-mode MODE (default acme), --client-ip-header NAME (empty clears).
Use --dry-run for create, edit, delete or reload. Deletion is immediate otherwise.
Provisioning requires a new credentials file for --json or redirected output.
The default socket is /run/portcullis/admin.sock (PORTCULLIS_ADMIN_SOCKET).
`

type options struct {
	request      admin.Request
	file, socket string
	json, help   bool
}

func parse(args []string) (options, error) {
	o := options{socket: os.Getenv(admin.SocketEnv)}
	if o.socket == "" {
		o.socket = admin.DefaultSocket
	}
	r := &o.request
	fs := flag.NewFlagSet("portcullis", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	toggle := func(name string, dst *bool) {
		fs.BoolFunc(name, "", func(v string) error {
			if v != "true" || *dst {
				return fmt.Errorf("use --%s once without a value", name)
			}
			*dst = true
			return nil
		})
	}
	var version bool
	toggle("version", &version)
	toggle("json", &o.json)
	toggle("dry-run", &r.DryRun)
	once := func(name string, set func(string) error) {
		seen := false
		fs.Func(name, "", func(v string) error {
			if seen {
				return fmt.Errorf("duplicate --%s", name)
			}
			seen = true
			if strings.HasPrefix(v, "-") || (v == "" && name != "client-ip-header") {
				return fmt.Errorf("missing value for --%s", name)
			}
			return set(v)
		})
	}
	var socketSet bool
	once("socket", func(v string) error {
		o.socket, socketSet = v, true
		return nil
	})
	parseFlags := func(a []string) error {
		err := fs.Parse(a)
		if errors.Is(err, flag.ErrHelp) {
			o.help = true
			return nil
		}
		return err
	}
	if err := parseFlags(args); err != nil || o.help {
		return o, err
	}
	args = fs.Args()
	if version || (len(args) > 0 && args[0] == "version") {
		r.Command = "version"
		if !version {
			version = true
			if err := parseFlags(args[1:]); err != nil || o.help {
				return o, err
			}
		}
		if fs.NArg() != 0 || r.DryRun || socketSet {
			return o, errors.New("version accepts only --json")
		}
		return o, nil
	}
	// No global flag may turn a parsed service operation into a version query.
	if len(args) == 0 || args[0] == "help" {
		o.help = true
		return o, nil
	}
	r.Command = args[0]
	args = args[1:]
	if r.Command == "service" || r.Command == "backup" || r.Command == "caddy" {
		if len(args) == 0 {
			return o, errors.New("missing subcommand, see portcullis --help")
		}
		if args[0] == "--help" || args[0] == "-h" {
			o.help = true
			return o, nil
		}
		r.Command += " " + args[0]
		args = args[1:]
	}
	if r.Command == "service show" || r.Command == "service edit" || r.Command == "service delete" {
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			r.Selector = args[0]
			args = args[1:]
		}
	}
	toggle("provision-db", &r.ProvisionDB)
	fs.Func("domain", "", func(v string) error {
		if v == "" || strings.HasPrefix(v, "-") {
			return errors.New("missing value for --domain")
		}
		r.Domains = append(r.Domains, v)
		return nil
	})
	once("credentials-file", func(v string) error { o.file = v; return nil })
	once("tls-mode", func(v string) error { r.TLSMode = v; return nil })
	once("client-ip-header", func(v string) error { r.ClientIPHeader = &v; return nil })
	once("port", func(v string) error { n, err := strconv.Atoi(v); r.Port = &n; return err })
	target := func(kind, v string) error {
		if r.Target != "" {
			return errors.New("choose only one target")
		}
		r.Target, r.Address = kind, v
		return nil
	}
	fs.BoolFunc("host", "", func(v string) error {
		if v != "true" {
			return errors.New("use --host without a value")
		}
		return target("host", "")
	})
	for _, kind := range []string{"lan", "container", "static"} {
		once(kind, func(v string) error { return target(kind, v) })
	}
	if err := parseFlags(args); err != nil || o.help {
		return o, err
	}
	if version || fs.NArg() != 0 {
		return o, errors.New("unexpected argument, see portcullis --help")
	}
	if o.file != "" {
		if !r.ProvisionDB {
			return o, errors.New("--credentials-file requires --provision-db")
		}
		// The gateway can read even root-owned files in this host mount.
		// Use the physical working directory, even if PWD is a symlink.
		// Leave components intact for the no-follow walk in reserve.
		if !filepath.IsAbs(o.file) {
			cwd, err := syscall.Getwd()
			if err != nil {
				return o, errors.New("cannot resolve credential directory")
			}
			o.file = cwd + "/" + o.file
		}
		abs := filepath.Clean(o.file)
		if abs == "/srv/sites" || strings.HasPrefix(abs, "/srv/sites/") {
			return o, errors.New("choose a credential path outside /srv/sites")
		}
	}
	if o.socket == "" || !strings.HasPrefix(o.socket, "/") {
		return o, errors.New("--socket requires an absolute path")
	}
	return o, r.Validate()
}
