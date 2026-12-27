// Command portcullis administers a local Linux control plane over its
// owner-only Unix socket. It never needs the registry DSN or owner secrets.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"syscall"
	"unicode"
	"unsafe"

	"portcullis/control-plane/internal/admin"
	"portcullis/control-plane/internal/buildinfo"
)

type caller func(context.Context, string, admin.Request) (admin.Reply, error)

func main() {
	var term syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, os.Stdout.Fd(), syscall.TCGETS, uintptr(unsafe.Pointer(&term)))
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, errno == 0, admin.Call))
}

func run(args []string, stdout, stderr io.Writer, terminal bool, call caller) int {
	opt, err := parse(args)
	r := opt.request
	fail := func(message string) int {
		if opt.json {
			json.NewEncoder(stdout).Encode(admin.Result{Command: r.Command, DryRun: r.DryRun, Error: message})
		} else {
			fmt.Fprintln(stderr, "portcullis:", terminalText(message))
		}
		return 1
	}
	if err != nil {
		opt.json = opt.json || slices.Contains(args, "--json")
		return fail(err.Error())
	}
	if opt.help {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if r.Command == "version" {
		if opt.json {
			err = json.NewEncoder(stdout).Encode(map[string]string{"command": "version", "version": buildinfo.Version, "commit": buildinfo.Revision})
		} else {
			_, err = fmt.Fprintf(stdout, "Portcullis %s\nCommit: %s\n", buildinfo.Version, buildinfo.Revision)
		}
		if err != nil {
			return 1
		}
		return 0
	}
	provision := r.ProvisionDB && !r.DryRun
	var file *destination
	if provision {
		if opt.file != "" {
			file, err = reserve(opt.file)
			if err != nil {
				return fail("cannot reserve --credentials-file, use a new file in a trusted owner directory without symlinks")
			}
			defer file.close()
		} else if opt.json || !terminal {
			return fail("provisioning with JSON or redirected output requires --credentials-file")
		}
	}

	reply, err := call(context.Background(), opt.socket, r)
	if err != nil {
		return fail(err.Error())
	}
	if reply.Error != "" {
		return fail(reply.Error)
	}
	if provision {
		c := reply.Credential
		if c == nil || c.Password == "" || reply.Service == nil || c.DBName == "" || c.DBUser == "" || c.DBName != reply.Service.DBName || c.DBUser != reply.Service.DBUser {
			return fail("missing or inconsistent database credentials, inspect the service before retrying")
		}
		if file != nil {
			if err := file.save(c); err != nil {
				return fail("service created but credential file write failed, manual inspection and password rotation may be required")
			}
		} else if _, err := fmt.Fprintln(stdout, "Database password (shown once):", c.Password); err != nil {
			return fail("service created but password display failed, manual inspection required")
		}
	}
	if opt.json {
		err = json.NewEncoder(stdout).Encode(reply.Result)
	} else {
		_, err = io.WriteString(stdout, format(reply.Result))
	}
	if err != nil {
		fmt.Fprintln(stderr, "portcullis: could not write command result, inspect service state before retrying")
		return 1
	}
	return 0
}

// Escape control characters in legacy static roots and malformed options.
func terminalText(s string) string {
	if strings.IndexFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return fmt.Sprintf("%q", s)
	}
	return s
}

func format(r admin.Result) string {
	var b strings.Builder
	if r.DryRun {
		b.WriteString("Dry run, no changes applied.\n")
	}
	service := func(s admin.Service) {
		fmt.Fprintf(&b, "%s\t%s\t%s %s", s.ID, strings.Join(s.Domains, ", "), s.Target, terminalText(s.Address))
		if s.Port != 0 {
			fmt.Fprintf(&b, " port %d", s.Port)
		}
		fmt.Fprintf(&b, "\tTLS %s", s.TLSMode)
		if s.ClientIPHeader != "" {
			fmt.Fprintf(&b, "\tclient IP header %s", s.ClientIPHeader)
		}
		if s.DBName != "" {
			fmt.Fprintf(&b, "\tdatabase %s, user %s", s.DBName, s.DBUser)
		}
		b.WriteByte('\n')
	}
	switch r.Command {
	case "status":
		fmt.Fprintln(&b, "Control plane and registry", r.Status)
	case "service list":
		if len(r.Services) == 0 {
			b.WriteString("No services.\n")
		}
		for _, s := range r.Services {
			service(s)
		}
	case "backup list":
		if len(r.Backups) == 0 {
			b.WriteString("No backups.\n")
		}
		for _, f := range r.Backups {
			fmt.Fprintf(&b, "%s\t%s\t%d bytes\t%s\n", f.Database, f.Name, f.Size, f.Modified.UTC().Format("2006-01-02 15:04:05 UTC"))
		}
	case "caddy validate", "caddy reload":
		b.WriteString("Caddy configuration validated")
		if r.Command == "caddy reload" && !r.DryRun {
			b.WriteString(" and reloaded")
		}
		b.WriteString(".\n")
	default:
		fmt.Fprintln(&b, r.Command)
		if r.Service != nil {
			service(*r.Service)
		}
		if r.DryRun && r.ProvisionDB {
			b.WriteString("Would provision a database and role.\n")
		}
		b.WriteString(r.Caddyfile)
	}
	return b.String()
}
