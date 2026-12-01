// panel-agent is the root-only NDJSON RPC daemon.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"golang.org/x/sys/unix"
	"net"
	"novapanel/internal/agent"
	"novapanel/internal/config"
	"novapanel/internal/deploy"
	"novapanel/internal/exec"
	"novapanel/internal/fileop"
	"novapanel/internal/jobs"
	"novapanel/internal/rpc"
	"novapanel/internal/sshkey"
	"novapanel/internal/validate"
	"novapanel/internal/verbs"
	"novapanel/internal/wordpress"
	"os"
	"os/signal"
	"time"
)

var geteuid = os.Geteuid

func listenSocket(path string, gid uint32) (*net.UnixListener, error) {
	// Refuse existing paths here; recovery requires serve's lifetime reservations.
	if _, err := os.Lstat(path); err == nil {
		return nil, fmt.Errorf("socket path already exists: %s", path)
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err = os.Chown(path, 0, int(gid)); err != nil {
		l.Close()
		return nil, err
	}
	if err = os.Chmod(path, 0660); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}
func run(args []string) error {
	if geteuid() != 0 {
		return fmt.Errorf("panel-agent must run as root")
	}
	f := flag.NewFlagSet("panel-agent", flag.ContinueOnError)
	conf := f.String("config", config.DefaultPath, "TOML configuration")
	socket := f.String("socket", "", "override socket path")
	webUser := f.String("web-user", "", "override web account")
	webUID := f.Int64("web-uid", -1, "explicit web uid for scratch tests")
	webGID := f.Int64("web-gid", -1, "explicit socket group for scratch tests")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected arguments")
	}
	flags := map[string]string{}
	if *socket != "" {
		flags["socket_path"] = *socket
	}
	if *webUser != "" {
		flags["web_user"] = *webUser
	}
	cfg, err := config.Load(*conf, flags)
	if err != nil {
		return err
	}
	if *webUID < 0 {
		if err = cfg.ResolveWebUser(); err != nil {
			return err
		}
	} else {
		if *webUID > 1<<32-1 {
			return fmt.Errorf("invalid web uid")
		}
		cfg.WebUID = uint32(*webUID)
		cfg.WebGID = uint32(*webUID)
	}
	if *webGID >= 0 {
		if *webGID > 1<<32-1 {
			return fmt.Errorf("invalid web gid")
		}
		cfg.WebGID = uint32(*webGID)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, unix.SIGTERM)
	defer stop()
	return serve(ctx, agent.NewWithDependencies(cfg, exec.Real{}, &validate.V{}))
}

// serve shares the production lifecycle with scratch tests using an injected runner.
func serve(ctx context.Context, a *agent.Agent) (err error) {
	cleanup, err := a.OpenState(ctx)
	if err != nil {
		return err
	}
	var socketPath string
	var releaseSocket func() error
	defer func() {
		err = errors.Join(err, cleanup())
		if socketPath != "" {
			err = errors.Join(err, os.Remove(socketPath))
		}
		if releaseSocket != nil {
			err = errors.Join(err, releaseSocket())
		}
	}()
	releaseSocket, err = reserveSocket(a.Cfg.SocketPath)
	if err != nil {
		return err
	}
	if err = recoverSocket(a.Cfg.SocketPath); err != nil {
		return err
	}
	s := rpc.NewServer(a)
	s.WebUID = a.Cfg.WebUID
	s.DefaultDeadlineMs = a.Cfg.DeadlineDefaultMs
	s.ConfigureJobs()
	if err = migrateLegacyUsers(ctx, a); err != nil {
		return err
	}
	// Restore the committed projection before accepting requests or replaying jobs.
	// A failure must stop startup rather than expose or compound divergent state.
	recoveryCtx, stopRecovery := context.WithTimeout(ctx, 2*time.Minute)
	err = verbs.RecoverCommittedPHP(recoveryCtx, a.Store, a.Jobs, a.Exec, a.PHP, a.Cfg.SitesRoot)
	stopRecovery()
	if err != nil {
		return fmt.Errorf("startup PHP recovery: %w", err)
	}
	if err = verbs.AuditFirewallReverts(a); err != nil {
		return fmt.Errorf("firewall revert audit: %w", err)
	}
	// A failed restore must not exit the agent: the unreverted change stays pending and is retried
	// in the background while the agent serves, so the operator can still reach the panel.
	stopFirewallRecovery := verbs.StartFirewallRecovery(ctx, a, func(ferr error, wait time.Duration) {
		fmt.Fprintf(os.Stderr, "startup firewall recovery failed, retrying in %s: %v\n", wait, ferr)
	})
	defer stopFirewallRecovery()
	stopPanelBackupRecovery := verbs.StartPanelBackupRecovery(ctx, a, func(err error, wait time.Duration) {
		fmt.Fprintf(os.Stderr, "panel backup recovery failed, retrying in %s: %v\n", wait, err)
	})
	defer stopPanelBackupRecovery()
	// The sweep retries a revert whose timer-run attempts were exhausted while the daemon keeps running.
	stopFirewallSweep := verbs.StartFirewallSweep(ctx, a, func(ferr error, wait time.Duration) {
		fmt.Fprintf(os.Stderr, "firewall recovery sweep failed, next attempt in %s: %v\n", wait, ferr)
	})
	defer stopFirewallSweep()
	stopDNSRecovery := verbs.StartDNSReconcile(ctx, a, func(_ error, wait time.Duration) {
		fmt.Fprintf(os.Stderr, "DNS recovery failed, retrying in %s\n", wait)
	})
	defer stopDNSRecovery()
	stopDNSSweep := verbs.StartDNSSweep(ctx, a, func(_ error, wait time.Duration) {
		fmt.Fprintf(os.Stderr, "DNS recovery sweep failed, next attempt in %s\n", wait)
	})
	defer stopDNSSweep()
	startupErr := a.PrepareStartup(ctx)
	if ctx.Err() != nil {
		return nil
	}
	if startupErr != nil && !errors.Is(startupErr, jobs.ErrRecoveryBlocked) {
		return startupErr
	}
	stopBackupRecovery := verbs.StartBackupRecovery(ctx, a, func(err error, _ time.Duration) {
		fmt.Fprintf(os.Stderr, "backup recovery failed: %v\n", err)
	})
	defer stopBackupRecovery()
	l, err := listenSocket(a.Cfg.SocketPath, a.Cfg.WebGID)
	if err != nil {
		return err
	}
	// Keep the socket pathname reserved until state has drained and unlocked.
	l.SetUnlinkOnClose(false)
	socketPath = a.Cfg.SocketPath
	defer l.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan error, 2)
	go func() {
		if startupErr != nil {
			results <- startupErr
			return
		}
		results <- a.Jobs.Run(ctx)
	}()
	go func() {
		if startupErr != nil {
			results <- startupErr
			return
		}
		results <- a.Scheduler.Run(ctx)
	}()
	serving := make(chan error, 1)
	go func() { serving <- s.ServeContext(ctx, l) }()
	// update.apply is terminalized by PrepareStartup; reconcile its filesystem journal only once
	// the RPC listener is live so the post-restart health ping can succeed.
	stopUpdateRecovery := verbs.StartUpdateRecovery(ctx, a, func(uerr error, wait time.Duration) {
		fmt.Fprintf(os.Stderr, "startup update recovery failed, retrying in %s: %v\n", wait, uerr)
	})
	defer stopUpdateRecovery()
	served := false
	consumed := 0
	if err := a.SweepUploads(ctx, time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, "upload sweep failed:", err)
	}
	uploadSweep := time.NewTicker(15 * time.Minute)
	defer uploadSweep.Stop()
running:
	for {
		select {
		case now := <-uploadSweep.C:
			if err := a.SweepUploads(ctx, now); err != nil {
				fmt.Fprintln(os.Stderr, "upload sweep failed:", err)
			}
		case e := <-results:
			consumed++
			// A worker may stop on sticky audit failure; reads must remain available.
			if errors.Is(e, jobs.ErrRecoveryBlocked) {
				continue
			}
			if health := a.Audit.Healthy(); health != nil && errors.Is(e, health) {
				continue
			}
			err = e
			if ctx.Err() != nil && errors.Is(e, context.Canceled) {
				err = nil
			}
			break running
		case err = <-serving:
			served = true
			if errors.Is(err, net.ErrClosed) || errors.Is(err, context.Canceled) {
				err = nil
			}
			break running
		case <-ctx.Done():
			break running
		}
	}
	cancel()
	if !served {
		<-serving
	}
	for consumed < 2 {
		e := <-results
		if e != nil && !errors.Is(e, context.Canceled) {
			if health := a.Audit.Healthy(); health == nil || !errors.Is(e, health) {
				err = errors.Join(err, e)
			}
		}
		consumed++
	}
	return err
}
func main() {
	if len(os.Args) == 3 && os.Args[1] == "fw-revert" {
		if err := runFirewallRevert(os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "__wordpress-extract" {
		if err := wordpress.ExtractFreshCore(context.Background(), os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, "WordPress extraction failed")
			if errors.Is(err, wordpress.ErrDownloadRetry) {
				os.Exit(wordpress.ExtractRetryExit)
			}
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "__archive" {
		if err := fileop.ArchiveHelper(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "archive helper failed")
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "__fileop" {
		if err := fileop.Helper(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "file helper failed")
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "__deploy" {
		if err := deploy.Helper(os.Stdin); err != nil {
			fmt.Fprintln(os.Stderr, "deploy helper failed")
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "__sshkey" {
		if err := sshkey.Helper(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "sshkey helper failed")
			os.Exit(1)
		}
		return
	}
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
