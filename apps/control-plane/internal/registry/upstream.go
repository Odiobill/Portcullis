package registry

import (
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

// The existing proxy_container column stores a bare host. Deriving the
// target keeps old Docker names and private IPs editable without migration.
const HostGateway = "host.docker.internal"

func (s Service) ProxyTarget() string {
	if strings.EqualFold(s.ProxyContainer, HostGateway) {
		return "host"
	}
	if _, err := netip.ParseAddr(s.ProxyContainer); err == nil {
		return "lan"
	}
	return "container"
}

func (s Service) ProxyAddress() string {
	return net.JoinHostPort(s.ProxyContainer, strconv.Itoa(s.ProxyPort))
}

func (s Service) validateUpstream() error {
	if s.ProxyPort < 1 || s.ProxyPort > 65535 {
		return errors.New("registry: proxy port out of range 1-65535")
	}
	if s.ProxyPort == 2019 {
		return errors.New("registry: invalid proxy port (2019 is reserved for Caddy administration)")
	}
	host := s.ProxyContainer
	if addr, err := netip.ParseAddr(host); err == nil {
		if !addr.IsPrivate() || addr.Zone() != "" || addr.Is4In6() {
			return errors.New("registry: invalid LAN address (use private IPv4 or unique-local IPv6)")
		}
		return nil
	}
	if !containerRe.MatchString(host) || strings.HasSuffix(host, ".") || strings.Contains(host, "..") || strings.Trim(host, "0123456789.") == "" {
		return errors.New("registry: invalid proxy host")
	}
	switch strings.ToLower(host) {
	case "localhost", "caddy", "portcullis-admin", "control_plane", "portcullis_control_plane", "portcullis_db", "portcullis_caddy":
		return errors.New("registry: invalid proxy host (reserved for local or management traffic)")
	}
	return nil
}
