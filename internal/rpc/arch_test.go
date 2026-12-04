package rpc_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	runner "novapanel/internal/exec"
	"novapanel/internal/rpc"
	_ "novapanel/internal/verbs"
	"novapanel/tools/arch"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate arch test")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "../.."))
}

func TestArchitecture(t *testing.T) {
	for _, problem := range arch.Check(repoRoot(t)) {
		t.Error(problem)
	}
}

func TestRegisteredVerbs(t *testing.T) {
	if len(rpc.Registry) == 0 {
		t.Fatal("empty built registry: seed verbs were not imported")
	}
	expected := []string{"ping", "agent.info", "service.status", "service.restart", "job.status", "job.list", "job.claim", "reconcile", "schedule.list", "schedule.set", "schedule.enable", "schedule.disable", "session.start", "session.login", "session.logout", "session.whoami", "session.reauth", "mfa.enroll", "mfa.confirm", "mfa.disable", "user.create", "user.update", "user.delete", "user.set_password", "user.list", "tokens.create", "tokens.list", "tokens.revoke", "site.list", "site.get", "site.create", "site.update", "site.delete", "domain.add", "domain.remove", "redirect.add", "redirect.remove", "ssl.status", "ssl.auto_set", "ssl.upload", "ssl.issue", "ssl.renew", "database.list", "database.create", "database.rotate_password", "database.delete", "dbuser.create", "dbuser.delete", "dbuser.list", "php.list", "php.set", "wp.update", "wp.clone", "wp.staging", "log.tail", "sshkey.add", "sshkey.remove", "sshkey.list", "files.list", "files.read", "files.write", "files.mkdir", "files.move", "files.delete", "files.chmod", "files.archive", "files.extract", "files.upload"}
	expected = append(expected, "deploy.configure", "deploy.status", "deploy.history", "deploy.run", "deploy.rollback", "cron.create", "cron.delete", "cron.enable", "cron.disable", "cron.list", "sshkey.sftp_only", "integration.set", "integration.delete", "integration.rotate", "firewall.status", "firewall.apply", "firewall.confirm", "firewall.revert", "dns.record.create", "dns.record.update", "dns.record.delete", "dns.record.list", "dns.verify", "dns.purge", "update.check", "update.apply", "repo.create", "repo.list", "repo.delete", "backup.create", "backup.list", "backup.verify", "backup.restore", "panel.backup_config")
	expected = append(expected, "tokens.verify")
	if len(rpc.Registry) != len(expected) {
		t.Fatalf("Implemented verb allowlist mismatch: %d", len(rpc.Registry))
	}
	for _, name := range expected {
		if _, ok := rpc.Registry[name]; !ok {
			t.Fatalf("missing verb %s", name)
		}
	}
	names := map[string]bool{}
	for name, verb := range rpc.Registry {
		if name == "" || verb.Name != name || names[verb.Name] {
			t.Errorf("invalid or duplicate registry name %q", name)
		}
		names[verb.Name] = true
		if verb.Run == nil {
			t.Errorf("%s has no Run handler", name)
		}
	}
	for _, name := range []string{"ping", "agent.info"} {
		if !names[name] {
			t.Errorf("missing seed verb %s", name)
		}
	}
}

func TestTokenVerifyRegistryContract(t *testing.T) {
	v := rpc.Registry["tokens.verify"]
	if !v.Internal || !v.ReadOnly || v.Public || v.Scope != "" || v.Slow || v.Effectful || v.MFA {
		t.Fatalf("tokens.verify registry contract: %+v", v)
	}
}

func TestUpdateRegistryContract(t *testing.T) {
	check, apply := rpc.Registry["update.check"], rpc.Registry["update.apply"]
	if check.MinRole != rpc.Admin || !check.ReadOnly || check.Scope != "system:read" || check.Slow || check.Effectful || check.MFA || check.Exec != nil {
		t.Fatalf("update.check contract: %+v", check)
	}
	if apply.MinRole != rpc.Owner || apply.ReadOnly || !apply.Slow || !apply.Effectful || !apply.MFA || apply.ObjectKey == nil || apply.ObjectKey(&struct{}{}) != "system" || apply.Exec == nil || apply.ValidateRecovery != nil || apply.Recover != nil {
		t.Fatalf("update.apply contract: %+v", apply)
	}
}

func TestIntegrationSetRegistryContract(t *testing.T) {
	v := rpc.Registry["integration.set"]
	if v.Name != "integration.set" || v.MinRole != rpc.Admin || !v.MFA || v.ReadOnly || v.Public || v.Scope != "" || v.Slow || v.SealedInput || v.Effectful || v.Run == nil || v.Exec != nil {
		t.Fatalf("integration.set registry contract: %+v", v)
	}
}

func TestIntegrationManagementRegistryContract(t *testing.T) {
	for _, name := range []string{"integration.delete", "integration.rotate"} {
		v := rpc.Registry[name]
		if v.Name != name || v.MinRole != rpc.Admin || !v.MFA || v.ReadOnly || v.Public || v.Scope != "" || v.Slow || v.Effectful || v.Run == nil || v.Exec != nil {
			t.Fatalf("%s registry contract: %+v", name, v)
		}
	}
}

func TestSFTPOnlyRegistryContract(t *testing.T) {
	v := rpc.Registry["sshkey.sftp_only"]
	if v.MinRole != rpc.Admin || v.Scope != "ssh:write" || !v.Slow || !v.MFA || v.Effectful || v.ReadOnly || v.Run == nil || v.Exec == nil || v.ObjectKey == nil {
		t.Fatalf("SFTP registry contract: %+v", v)
	}
}

func TestPHPListRegistryContract(t *testing.T) {
	v := rpc.Registry["php.list"]
	if v.Name != "php.list" || v.MinRole != rpc.ReadOnly || !v.ReadOnly || v.Scope != "sites:read" || v.Public || v.Slow || v.Effectful || v.MFA || v.Internal || v.Module != "" || v.ObjectKey != nil || v.Exec != nil {
		t.Fatalf("php.list registry contract: %+v", v)
	}
}

func TestPHPSetRegistryContract(t *testing.T) {
	v := rpc.Registry["php.set"]
	if v.Name != "php.set" || v.MinRole != rpc.Admin || v.ReadOnly || v.Scope != "sites:write" || v.Public || !v.Slow || v.Effectful || v.MFA || v.Internal || v.Module != "" || v.ObjectKey == nil || v.Exec == nil || v.Run == nil {
		t.Fatalf("php.set registry contract: %+v", v)
	}
}

func TestArchitectureNegativeFixtures(t *testing.T) {
	goBin := "/usr/bin/env" // Resolve Go from PATH without importing os/exec.
	for _, tc := range []struct{ name, want string }{{"bad-spawn", "process import"}, {"bad-shell", "shell execution"}, {"bad-privilege", "privileged client"}, {"bad-root", "root refusal"}, {"bad-registration", "unregistered"}, {"bad-duplicate", "duplicate registered verb"}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			out, stderr, exit, err := (runner.Real{}).Run(ctx, goBin, []string{"go", "test", "-mod=readonly", "-count=1", "-run", "^TestArchitecture$", "./..."}, runner.RunOpts{Dir: filepath.Join(repoRoot(t), "internal/rpc/testdata", tc.name), Env: os.Environ(), MaxOutput: 1 << 20})
			text := string(out) + string(stderr)
			if exit == 0 {
				t.Fatalf("negative fixture unexpectedly passed: %s", text)
			}
			if !strings.Contains(text, tc.want) || !strings.Contains(text, "--- FAIL: TestArchitecture") {
				t.Fatalf("fixture failed for wrong reason (exit=%d err=%v): %s", exit, err, text)
			}
		})
	}
}

func TestDNSRegistryContract(t *testing.T) {
	for _, name := range []string{"dns.record.create", "dns.record.update", "dns.record.delete"} {
		v := rpc.Registry[name]
		if v.MinRole != rpc.Admin || v.Scope != "dns:write" || !v.Slow || !v.Effectful || v.Exec == nil || v.ObjectKey == nil {
			t.Fatalf("invalid DNS registry contract for %s", name)
		}
	}
	v := rpc.Registry["dns.record.list"]
	if !v.ReadOnly || v.Slow || v.Scope != "dns:read" {
		t.Fatal("invalid DNS list contract")
	}
}

func TestRepoRegistryContract(t *testing.T) {
	create := rpc.Registry["repo.create"]
	if create.MinRole != rpc.Admin || create.Scope != "backups:write" || !create.Slow || !create.MFA || create.Effectful || create.Run == nil || create.Exec == nil || create.JobObjectKey == nil {
		t.Fatalf("invalid repo.create registry contract: %+v", create)
	}
	list := rpc.Registry["repo.list"]
	if !list.ReadOnly || list.MinRole != rpc.ReadOnly || list.Scope != "backups:read" || list.Slow || list.MFA || list.Run == nil {
		t.Fatalf("invalid repo.list registry contract: %+v", list)
	}
	del := rpc.Registry["repo.delete"]
	if del.MinRole != rpc.Admin || del.Scope != "backups:write" || !del.MFA || del.Slow || del.Exec != nil || del.Run == nil {
		t.Fatalf("invalid repo.delete registry contract: %+v", del)
	}
}

func TestBackupRegistryContract(t *testing.T) {
	create := rpc.Registry["backup.create"]
	if create.MinRole != rpc.Admin || create.Scope != "backups:write" || !create.Slow || !create.Effectful || create.MFA || create.Exec == nil || create.JobObjectKey == nil {
		t.Fatalf("invalid backup.create registry: %+v", create)
	}
	list := rpc.Registry["backup.list"]
	if list.MinRole != rpc.ReadOnly || list.Scope != "backups:read" || !list.ReadOnly || list.Slow || list.Run == nil {
		t.Fatalf("invalid backup.list registry: %+v", list)
	}
	verify := rpc.Registry["backup.verify"]
	if verify.MinRole != rpc.Admin || verify.Scope != "backups:read" || !verify.Slow || verify.Effectful || verify.Exec == nil || verify.JobObjectKey == nil {
		t.Fatalf("invalid backup.verify registry: %+v", verify)
	}
}

func TestPanelBackupRegistryContract(t *testing.T) {
	v := rpc.Registry["panel.backup_config"]
	if v.Name != "panel.backup_config" || v.MinRole != rpc.Owner || v.ReadOnly || v.Scope != "" || !v.Slow || !v.Effectful || v.MFA || v.Exec == nil || v.ObjectKey != nil || v.JobObjectKey == nil || v.JobObjectKey(&struct{}{}) != "panel" {
		t.Fatalf("invalid panel.backup_config registry contract: %+v", v)
	}
}
