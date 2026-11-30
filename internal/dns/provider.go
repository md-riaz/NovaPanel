package dns

import (
	"context"
	"net/url"
	"strconv"
	"strings"

	"novapanel/internal/rpcerr"
	"novapanel/internal/validate"
)

type Record struct {
	ID, Type, Name, Value, Comment string
	TTL, Priority                  int
	Proxied                        bool
}

type Provider interface {
	List(context.Context, string) ([]Record, error)
	Create(context.Context, string, Record) (string, error)
	Update(context.Context, string, Record) error
	Delete(context.Context, string, Record) error
	Verify(context.Context, string) (bool, error)
	Purge(context.Context, string, []string) error
	PresentTXT(context.Context, string, string) error
	CleanupTXT(context.Context, string, string) error
}

// ValidatePurgeURLs validates URLs and the common Cloudflare request limit.
func ValidatePurgeURLs(zone string, urls []string) error {
	if len(urls) > 30 {
		return rpcerr.Errf("invalid_argument", "Too many purge URLs")
	}
	for _, raw := range urls {
		u, err := url.ParseRequestURI(raw)
		if err != nil || strings.Contains(raw, "#") || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
			return rpcerr.Errf("invalid_argument", "Invalid purge URL")
		}
		host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
		if (&validate.V{}).Hostname(host) != nil || (host != zone && !strings.HasSuffix(host, "."+zone)) {
			return rpcerr.Errf("invalid_argument", "Invalid purge URL")
		}
		if port := u.Port(); port != "" {
			n, err := strconv.Atoi(port)
			if err != nil || n < 1 || n > 65535 {
				return rpcerr.Errf("invalid_argument", "Invalid purge URL")
			}
		}
	}
	return nil
}
