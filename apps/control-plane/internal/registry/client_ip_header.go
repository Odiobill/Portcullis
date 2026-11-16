package registry

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

var clientIPHeaderRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,126}$`)

func normalizeClientIPHeader(name string) string {
	return http.CanonicalHeaderKey(strings.TrimSpace(name))
}

func validateClientIPHeader(kind ServiceType, name string) error {
	if name == "" {
		return nil
	}
	if kind != TypeProxy || !clientIPHeaderRE.MatchString(name) {
		return fmt.Errorf("registry: invalid client IP header: use a header name on proxy services only")
	}
	lower := strings.ToLower(name)
	switch lower {
	case "host", "connection", "content-length", "transfer-encoding", "te", "trailer", "upgrade", "keep-alive", "proxy-connection", "forwarded", "x-indienexus-verified-ip":
		return fmt.Errorf("registry: invalid client IP header: reserved header name")
	}
	if strings.HasPrefix(lower, "x-forwarded-") {
		return fmt.Errorf("registry: invalid client IP header: reserved forwarding header")
	}
	return nil
}
