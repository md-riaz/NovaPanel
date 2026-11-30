package verbs

import (
	"context"
	"database/sql"
	"errors"
	"novapanel/internal/agent"
	"novapanel/internal/id"
	"novapanel/internal/rpc"
	"novapanel/internal/store"
	"novapanel/internal/validate"
	"strings"
)

type integrationSetArgs struct {
	Kind  string   `json:"kind"`
	Token string   `json:"token"`
	Zones []string `json:"zones"`
}
type integrationIDArgs struct {
	IntegrationID string `json:"integration_id"`
}
type integrationRotateArgs struct {
	IntegrationID string `json:"integration_id"`
	Token         string `json:"token"`
}

func (v *integrationIDArgs) Validate() error {
	if !id.Valid(v.IntegrationID) {
		return rpc.Errf("invalid_argument", "Invalid integration identity")
	}
	return nil
}
func (v *integrationRotateArgs) Validate() error {
	if !id.Valid(v.IntegrationID) || len(v.Token) == 0 || len(v.Token) > 4096 || strings.ContainsAny(v.Token, "\r\n") {
		return rpc.Errf("invalid_argument", "Invalid integration")
	}
	return nil
}

func (v *integrationSetArgs) Validate() error {
	if v.Kind != "cloudflare" || len(v.Token) == 0 || len(v.Token) > 4096 || strings.ContainsAny(v.Token, "\r\n") || len(v.Zones) == 0 || len(v.Zones) > 100 {
		return rpc.Errf("invalid_argument", "Invalid integration")
	}
	seen := map[string]bool{}
	for _, z := range v.Zones {
		if z != strings.ToLower(z) || seen[z] || (&validate.V{}).Hostname(z) != nil {
			return rpc.Errf("invalid_argument", "Invalid zone")
		}
		seen[z] = true
	}
	return nil
}
func init() {
	rpc.Register(rpc.Verb{Name: "integration.set", MinRole: rpc.Admin, MFA: true, NewArgs: func() any { return &integrationSetArgs{} }, Run: integrationSet})
	rpc.Register(rpc.Verb{Name: "integration.delete", MinRole: rpc.Admin, MFA: true, NewArgs: func() any { return &integrationIDArgs{} }, Run: integrationDelete})
	rpc.Register(rpc.Verb{Name: "integration.rotate", MinRole: rpc.Admin, MFA: true, NewArgs: func() any { return &integrationRotateArgs{} }, Run: integrationRotate})
}

func integrationDelete(ctx context.Context, a *agent.Agent, args any) (any, error) {
	v := args.(*integrationIDArgs)
	if err := v.Validate(); err != nil {
		return nil, err
	}
	if a.Store == nil {
		return nil, rpc.Errf("agent_error", "Integration unavailable")
	}
	globalUnlock, err := dnsNamedLock(ctx, "integration")
	if err != nil {
		return nil, rpc.Errf("agent_error", "Integration unavailable")
	}
	defer globalUnlock()
	zones, err := a.Store.IntegrationZones(ctx, v.IntegrationID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, rpc.Errf("not_found", "Integration not found")
	}
	if err != nil {
		return nil, rpc.Errf("agent_error", "Integration unavailable")
	}
	unlock, err := dnsLockSet(ctx, v.IntegrationID, zones)
	if err != nil {
		return nil, rpc.Errf("agent_error", "Integration unavailable")
	}
	defer unlock()
	if err := a.Store.DeleteIntegration(ctx, v.IntegrationID); errors.Is(err, sql.ErrNoRows) {
		return nil, rpc.Errf("not_found", "Integration not found")
	} else if errors.Is(err, store.ErrIntegrationHasDNSRecords) {
		return nil, rpc.Errf("precondition_failed", "Delete managed DNS records before deleting the integration")
	} else if err != nil {
		return nil, rpc.Errf("agent_error", "Integration unavailable")
	}
	return struct{}{}, nil
}

func integrationRotate(ctx context.Context, a *agent.Agent, args any) (any, error) {
	v := args.(*integrationRotateArgs)
	if err := v.Validate(); err != nil {
		return nil, err
	}
	if a.Store == nil || a.Secret == nil || a.ProbeDNS == nil {
		return nil, rpc.Errf("agent_error", "Integration unavailable")
	}
	globalUnlock, err := dnsNamedLock(ctx, "integration")
	if err != nil {
		return nil, rpc.Errf("agent_error", "Integration unavailable")
	}
	defer globalUnlock()
	zones, err := a.Store.IntegrationZones(ctx, v.IntegrationID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, rpc.Errf("not_found", "Integration not found")
	}
	if err != nil {
		return nil, rpc.Errf("agent_error", "Integration unavailable")
	}
	if len(zones) == 0 {
		return nil, rpc.Errf("not_found", "Integration not found")
	}
	unlock, err := dnsLockSet(ctx, v.IntegrationID, zones)
	if err != nil {
		return nil, rpc.Errf("agent_error", "Integration unavailable")
	}
	defer unlock()
	zoneIDs, probeErr := a.ProbeDNS(ctx, v.Token, zones)
	if probeErr != nil || len(zoneIDs) != len(zones) {
		return nil, rpc.Errf("precondition_failed", "Cloudflare zone access check failed")
	}
	for _, zone := range zones {
		if zoneIDs[zone] == "" {
			return nil, rpc.Errf("precondition_failed", "Cloudflare zone access check failed")
		}
	}
	sealed, err := a.Secret.Seal([]byte(v.Token))
	if err != nil {
		return nil, rpc.Errf("agent_error", "Integration unavailable")
	}
	if err = a.Store.RotateIntegrationToken(ctx, v.IntegrationID, zones, store.ACMESealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext}); errors.Is(err, sql.ErrNoRows) {
		return nil, rpc.Errf("not_found", "Integration not found")
	} else if errors.Is(err, store.ErrIntegrationZoneSetChanged) {
		return nil, rpc.Errf("conflict", "Integration zones changed during rotation")
	} else if err != nil {
		return nil, rpc.Errf("agent_error", "Integration unavailable")
	}
	return struct{}{}, nil
}
func integrationSet(ctx context.Context, a *agent.Agent, args any) (any, error) {
	v := args.(*integrationSetArgs)
	if a.Secret == nil || a.Store == nil || a.ProbeDNS == nil {
		return nil, rpc.Errf("agent_error", "Integration unavailable")
	}
	integrationID, err := id.New()
	if err != nil {
		return nil, rpc.Errf("agent_error", "Integration unavailable")
	}
	globalUnlock, err := dnsNamedLock(ctx, "integration")
	if err != nil {
		return nil, rpc.Errf("agent_error", "Integration unavailable")
	}
	defer globalUnlock()
	selected, err := a.Store.CloudflareIntegrationForZones(ctx, v.Zones)
	if errors.Is(err, store.ErrZoneManaged) {
		return nil, rpc.Errf("conflict", "zone managed by another integration")
	}
	if err != nil {
		return nil, rpc.Errf("agent_error", "Integration unavailable")
	}
	lockZones := append([]string(nil), v.Zones...)
	if selected != "" {
		integrationID = selected
		existing, e := a.Store.IntegrationZones(ctx, selected)
		if e != nil {
			return nil, rpc.Errf("agent_error", "Integration unavailable")
		}
		lockZones = append(lockZones, existing...)
	}
	unlock, err := dnsLockSet(ctx, integrationID, lockZones)
	if err != nil {
		return nil, rpc.Errf("agent_error", "Integration unavailable")
	}
	defer unlock()
	zoneIDs, err := a.ProbeDNS(ctx, v.Token, v.Zones)
	if err != nil {
		return nil, rpc.Errf("precondition_failed", "Cloudflare zone access check failed")
	}
	sealed, err := a.Secret.Seal([]byte(v.Token))
	if err != nil {
		return nil, rpc.Errf("agent_error", "Integration unavailable")
	}
	if len(zoneIDs) != len(v.Zones) {
		return nil, rpc.Errf("precondition_failed", "Cloudflare zone access check failed")
	}
	for _, zone := range v.Zones {
		if zoneIDs[zone] == "" {
			return nil, rpc.Errf("precondition_failed", "Cloudflare zone access check failed")
		}
	}
	integrationID, err = a.Store.SetCloudflareIntegration(ctx, integrationID, store.ACMESealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext}, zoneIDs)
	if errors.Is(err, store.ErrZoneManaged) {
		return nil, rpc.Errf("conflict", "zone managed by another integration")
	}
	if err != nil {
		return nil, rpc.Errf("agent_error", "Integration unavailable")
	}
	return struct {
		IntegrationID string `json:"integration_id"`
	}{integrationID}, nil
}
