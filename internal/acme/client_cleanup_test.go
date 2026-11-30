package acme

import (
	"context"
	"testing"

	"novapanel/internal/dns"
)

type cleanupContextProvider struct {
	dns.Provider
	err error
}

func (p *cleanupContextProvider) CleanupTXT(ctx context.Context, fqdn, value string) error {
	p.err = ctx.Err()
	return p.Provider.CleanupTXT(ctx, fqdn, value)
}

func TestDNSCleanupDetachesCanceledOrderContext(t *testing.T) {
	provider := &cleanupContextProvider{Provider: &dns.Fake{}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	solver := dnsSolver{provider: provider, ctx: ctx}
	if err := solver.CleanUp("example.test", "token", "key-auth"); err != nil {
		t.Fatal(err)
	}
	if provider.err != nil {
		t.Fatalf("cleanup received canceled context: %v", provider.err)
	}
}
