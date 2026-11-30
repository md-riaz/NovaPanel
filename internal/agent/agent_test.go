package agent

import (
	"context"
	"errors"
	"net"
	"novapanel/internal/config"
	"novapanel/internal/exec"
	"novapanel/internal/validate"
	"testing"
)

func TestDependencies(t *testing.T) {
	cfg := config.Defaults()
	cfg.SocketPath = "/scratch/agent.sock"
	a := NewWithDependencies(cfg, exec.Real{}, &validate.V{})
	var runner exec.Runner = a.Exec
	if runner == nil || a.Validate == nil || a.Cfg.SocketPath != cfg.SocketPath || a.Clock == nil || a.Started == 0 {
		t.Fatalf("missing dependencies: %+v", a)
	}
}

func TestPublicDNSResolverUsesPublicEndpoint(t *testing.T) {
	var gotNetwork, gotAddress string
	_, err := publicDNSDial(func(ctx context.Context, network, address string) (net.Conn, error) {
		gotNetwork, gotAddress = network, address
		return nil, errors.New("stop before network")
	}, context.Background(), "udp")
	if err == nil || gotAddress != publicDNSResolver || gotNetwork != "udp" {
		t.Fatalf("unexpected test resolver behavior: err=%v network=%q address=%q", err, gotNetwork, gotAddress)
	}
}
