package verbs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"novapanel/internal/agent"
	"novapanel/internal/exec"
	"novapanel/internal/jobs"
	"novapanel/internal/platform"
	"novapanel/internal/rpc"
	"novapanel/internal/update"
	"novapanel/internal/version"
)

var updateManifestClient = &http.Client{Timeout: 30 * time.Second}
var updateArtifactClient = http.DefaultClient
var updateInstalledVersion = version.Version
var updateRecoveryHooks = updateHooks
var updateApplyHooks = updateHooks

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
	rpc.Register(rpc.Verb{Name: "update.check", MinRole: rpc.Admin, ReadOnly: true, Scope: "system:read", NewArgs: func() any { return &updateArgs{} }, Run: updateCheck})
	rpc.Register(rpc.Verb{Name: "update.apply", MinRole: rpc.Owner, Slow: true, Effectful: true, MFA: true, NewArgs: func() any { return &updateArgs{} }, NewJobArgs: func() any { return &updateJobArgs{} }, ObjectKey: func(any) string { return "system" }, JobObjectKey: func(any) string { return "system" }, Run: updateApply, Exec: updateApplyExec})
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
	if _, statErr := os.Lstat(filepath.Join(a.Cfg.UpdateDir, "current")); os.IsNotExist(statErr) {
		agentBinary, exeErr := os.Executable()
		if exeErr != nil {
			return exeErr
		}
		if err = update.Bootstrap(a.Cfg.UpdateDir, version.Version, map[string]string{
			"panel-agent":  agentBinary,
			"panel-web":    "/usr/bin/novapanel-web",
			"novapanelctl": "/usr/bin/novapanelctl",
		}); err != nil {
			return err
		}
	} else if statErr != nil {
		return statErr
	}
	current, err := update.CurrentVersion(a.Cfg.UpdateDir, version.Version)
	if err != nil {
		return err
	}
	if current != v.From {
		return rpc.Errf("precondition_failed", "installed version changed before update")
	}
	if a.Exec == nil {
		return rpc.Errf("precondition_failed", "update restart unavailable")
	}
	restart, health := updateApplyHooks(a)
	if err = update.Apply(ctx, a.Cfg.UpdateDir, m, updateArtifactClient, restart, health); err != nil {
		return err
	}
	j.Result, err = json.Marshal(struct {
		From string `json:"from"`
		To   string `json:"to"`
	}{v.From, v.To})
	return err
}

// RecoverUpdate reconciles the updater journal left by a crashed effectful job.
func RecoverUpdate(ctx context.Context, a *agent.Agent) error {
	pending, err := update.HasRecoveryState(a.Cfg.UpdateDir)
	if err != nil || !pending {
		return err
	}
	if a.Exec == nil {
		return rpc.Errf("precondition_failed", "update restart unavailable")
	}
	restart, health := updateRecoveryHooks(a)
	return update.Recover(ctx, a.Cfg.UpdateDir, restart, health)
}

// StartUpdateRecovery reconciles immediately and retries failures while serving.
func StartUpdateRecovery(ctx context.Context, a *agent.Agent, failed func(error, time.Duration)) (stop func()) {
	const first, max = time.Second, time.Minute
	err := RecoverUpdate(ctx, a)
	if err == nil {
		return func() {}
	}
	if failed != nil {
		failed(err, first)
	}
	retryCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		wait := first
		for {
			timer := time.NewTimer(wait)
			select {
			case <-retryCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			if err := RecoverUpdate(retryCtx, a); err == nil {
				return
			} else if failed != nil {
				failed(err, wait)
			}
			wait *= 2
			if wait > max {
				wait = max
			}
		}
	}()
	return func() { cancel(); <-done }
}

func updateHooks(a *agent.Agent) (func(context.Context) error, func(context.Context) error) {
	restart := func(c context.Context) error {
		_, _, code, err := a.Exec.Run(c, platform.Systemctl, []string{"restart", "--no-block", "novapanel-agent.service", "novapanel-web.service"}, exec.RunOpts{})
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
