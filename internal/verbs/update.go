package verbs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"novapanel/internal/agent"
	"novapanel/internal/exec"
	"novapanel/internal/jobs"
	"novapanel/internal/platform"
	"novapanel/internal/rpc"
	"novapanel/internal/update"
	"novapanel/internal/version"
)

type updateRecovery struct{}

var updateManifestClient = &http.Client{Timeout: 30 * time.Second}
var updateInstalledVersion = version.Version

type updateArgs struct{}
type updateJobArgs struct {
	From      string          `json:"from"`
	To        string          `json:"to"`
	Manifest  json.RawMessage `json:"manifest"`
	Signature string          `json:"signature"`
}

func (*updateArgs) Validate() error { return nil }
func (v *updateJobArgs) Validate() error {
	if v.From == "" || v.To == "" || len(v.Manifest) == 0 || v.Signature == "" {
		return rpc.Errf("invalid_argument", "invalid update job")
	}
	return nil
}

func init() {
	recovery := updateRecovery{}
	rpc.Register(rpc.Verb{Name: "update.check", MinRole: rpc.Admin, ReadOnly: true, Scope: "system:read", NewArgs: func() any { return &updateArgs{} }, Run: updateCheck})
	rpc.Register(rpc.Verb{Name: "update.apply", MinRole: rpc.Owner, Slow: true, Effectful: true, MFA: true, NewArgs: func() any { return &updateArgs{} }, NewJobArgs: func() any { return &updateJobArgs{} }, ObjectKey: func(any) string { return "system" }, JobObjectKey: func(any) string { return "system" }, Run: updateApply, Exec: updateApplyExec, ValidateRecovery: recovery.validate, Recover: recovery.recover})
}
func getManifest(ctx context.Context, a *agent.Agent) ([]byte, string, *update.Manifest, error) {
	raw, sig, err := update.Fetch(ctx, a.Cfg.UpdateManifestURL, updateManifestClient)
	if err != nil {
		return nil, "", nil, err
	}
	m, err := update.Check(raw, sig, updateInstalledVersion)
	return raw, sig, m, err
}
func updateCheck(ctx context.Context, a *agent.Agent, _ any) (any, error) {
	_, _, m, err := getManifest(ctx, a)
	if err != nil {
		return nil, err
	}
	return struct {
		Current     string `json:"current"`
		Latest      string `json:"latest"`
		SecurityFix bool   `json:"security_fix,omitempty"`
		Notes       string `json:"notes,omitempty"`
	}{version.Version, m.Version, m.SecurityFix, m.Notes}, nil
}
func updateApply(ctx context.Context, a *agent.Agent, _ any) (any, error) {
	if a.Jobs == nil {
		return nil, rpc.Errf("precondition_failed", "updates unavailable")
	}
	raw, sig, m, err := getManifest(ctx, a)
	if err != nil {
		return nil, err
	}
	args := updateJobArgs{From: version.Version, To: m.Version, Manifest: raw, Signature: sig}
	return a.Jobs.Enqueue(ctx, "update.apply", args, "system")
}
func updateApplyExec(ctx context.Context, a *agent.Agent, j *jobs.Job) error {
	var v updateJobArgs
	if j == nil || j.ObjectKey != "system" || json.Unmarshal(j.Args, &v) != nil {
		return rpc.Errf("invalid_argument", "invalid update job")
	}
	if err := v.Validate(); err != nil {
		return err
	}
	m, err := update.Check(v.Manifest, v.Signature, v.From)
	if err != nil {
		return err
	}
	if m.Version != v.To {
		return rpc.Errf("forbidden", "stored update version mismatch")
	}
	current, err := update.CurrentVersion(a.Cfg.UpdateDir)
	if err != nil {
		return err
	}
	if current != v.From {
		return rpc.Errf("precondition_failed", "installed version changed before update")
	}
	if a.Exec == nil {
		return rpc.Errf("precondition_failed", "update restart unavailable")
	}
	restart, health := updateHooks(a)
	return update.Apply(ctx, a.Cfg.UpdateDir, m, nil, restart, health)
}
func (updateRecovery) validate(_ context.Context, _ *agent.Agent, j *jobs.Job) error {
	var v updateJobArgs
	if j == nil || j.ObjectKey != "system" || json.Unmarshal(j.Args, &v) != nil {
		return rpc.Errf("forbidden", "invalid update recovery")
	}
	m, err := update.Check(v.Manifest, v.Signature, v.From)
	if err != nil {
		return err
	}
	if m.Version != v.To {
		return rpc.Errf("forbidden", "stored update version mismatch")
	}
	return nil
}
func (updateRecovery) recover(ctx context.Context, a *agent.Agent, j *jobs.Job) error {
	var v updateJobArgs
	if j == nil || json.Unmarshal(j.Args, &v) != nil {
		return rpc.Errf("forbidden", "invalid update recovery")
	}
	if a.Exec == nil {
		return rpc.Errf("precondition_failed", "update restart unavailable")
	}
	restart, health := updateHooks(a)
	pending, err := update.HasRecoveryState(a.Cfg.UpdateDir)
	if err != nil {
		return err
	}
	if pending {
		current, e := update.CurrentVersion(a.Cfg.UpdateDir)
		if e != nil {
			return e
		}
		if e = update.Recover(ctx, a.Cfg.UpdateDir, restart, health); e != nil {
			return e
		}
		after, e := update.CurrentVersion(a.Cfg.UpdateDir)
		if e != nil {
			return e
		}
		if current == v.From {
			return updateApplyExec(ctx, a, j)
		}
		if current == v.To && after == v.From {
			return rpc.Errf("precondition_failed", "update health check failed; previous version restored")
		}
		return nil
	}
	current, err := update.CurrentVersion(a.Cfg.UpdateDir)
	if err != nil {
		return err
	}
	if current == v.To {
		return health(ctx)
	}
	if current != v.From {
		return rpc.Errf("precondition_failed", "installed version changed during update recovery")
	}
	return updateApplyExec(ctx, a, j)
}

func updateHooks(a *agent.Agent) (func(context.Context) error, func(context.Context) error) {
	restart := func(c context.Context) error {
		_, _, code, err := a.Exec.Run(c, platform.Systemctl, []string{"restart", "novapanel-agent.service"}, exec.RunOpts{})
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("systemd restart failed")
		}
		return nil
	}
	health := func(c context.Context) error {
		return update.HealthPing(c, func(c context.Context) error {
			client, err := rpc.Dial(a.Cfg.SocketPath)
			if err != nil {
				return err
			}
			defer client.Close()
			_, err = client.Call(c, "ping", struct{}{}, "")
			return err
		}, time.Duration(a.Cfg.DeadlineDefaultMs)*time.Millisecond)
	}
	return restart, health
}
