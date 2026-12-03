package restic

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"novapanel/internal/exec"
)

type fakeRunner struct {
	calls            int
	args             []string
	opts             exec.RunOpts
	code             int
	stderr           string
	err              error
	existingPassword string
	passwordFile     string
	passwordMode     os.FileMode
	passwordValue    string
	keyMode          os.FileMode
	keyValue         string
}

type scriptedRunner struct {
	codes []int
	args  [][]string
	envs  [][]string
}

func (s *scriptedRunner) Run(_ context.Context, _ string, args []string, o exec.RunOpts) ([]byte, []byte, int, error) {
	s.args = append(s.args, append([]string(nil), args...))
	s.envs = append(s.envs, append([]string(nil), o.Env...))
	i := len(s.args) - 1
	code := 0
	if i < len(s.codes) {
		code = s.codes[i]
	}
	out := []byte(`{"message_type":"summary","snapshot_id":"snap1","total_bytes_processed":123}`)
	if code != 0 {
		return nil, nil, code, fmt.Errorf("exit %d", code)
	}
	return out, nil, 0, nil
}

func TestBackupDBStreamCommandFailureLockRetryAndSecrets(t *testing.T) {
	for _, tc := range []struct {
		name      string
		codes     []int
		wantCalls int
		wantErr   bool
	}{{"dump_failure", []int{3}, 1, true}, {"stale_lock_once", []int{11, 0, 0}, 3, false}, {"second_lock_failure", []int{11, 0, 11}, 3, true}} {
		t.Run(tc.name, func(t *testing.T) {
			r := &scriptedRunner{codes: tc.codes}
			c := New(r)
			c.TempDir = t.TempDir()
			sid, _, err := c.BackupDBStream(context.Background(), Repo{Kind: "local", Location: "/repo"}, "pw-secret", Credentials{}, "db_name", "panel", "backup-id:test-backup")
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v", err)
			}
			if len(r.args) != tc.wantCalls {
				t.Fatalf("calls=%d want=%d", len(r.args), tc.wantCalls)
			}
			joined := fmt.Sprint(r.args)
			for _, want := range []string{"--tag backup-id:test-backup", "--stdin-from-command", "mysqldump", "--single-transaction", "--routines", "--triggers", "--events", "db_name"} {
				if !strings.Contains(joined, want) {
					t.Errorf("missing %q in %s", want, joined)
				}
			}
			for _, argv := range r.args {
				for i, arg := range argv {
					if arg == "pw-secret" {
						t.Errorf("password appeared in argv")
					}
					if arg == "--" {
						for _, dumpArg := range argv[i+1:] {
							if dumpArg == "--host" || dumpArg == "-p" {
								t.Errorf("forbidden mysqldump arg %q", dumpArg)
							}
						}
						break
					}
				}
			}
			if tc.wantErr && len(r.args) == 1 && sid != "" {
				t.Fatal("failed dump returned snapshot")
			}
			if tc.name == "stale_lock_once" && r.args[1][len(r.args[1])-1] != "unlock" {
				t.Fatal("did not unlock after stale lock")
			}
		})
	}
}

func TestBackupPathResultJSONSummary(t *testing.T) {
	r := &scriptedRunner{}
	c := New(r)
	c.TempDir = t.TempDir()
	id, bytes, err := c.BackupPath(context.Background(), Repo{Kind: "local", Location: "/repo"}, "pw", Credentials{}, "/srv/site", []string{"site:test"}, "panel")
	if err != nil || id != "snap1" || bytes != 123 {
		t.Fatalf("%q %d %v", id, bytes, err)
	}
}

func TestRestoreAndDumpSnapshotArgv(t *testing.T) {
	r := &scriptedRunner{}
	c := New(r)
	c.TempDir = t.TempDir()
	repo := Repo{Kind: "local", Location: "/repo"}
	if err := c.Restore(context.Background(), repo, "pw", Credentials{}, "snapshot", "/tmp/restore", []string{"/srv/site/a"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.args[0], " "); got != "-r /repo restore snapshot --target /tmp/restore --include /srv/site/a" {
		t.Fatalf("restore argv: %s", got)
	}
	out, err := c.DumpSnapshotFile(context.Background(), repo, "pw", Credentials{}, "snapshot", "db.sql")
	if err != nil || !bytes.Equal(out, []byte(`{"message_type":"summary","snapshot_id":"snap1","total_bytes_processed":123}`)) {
		t.Fatalf("dump=%q err=%v", out, err)
	}
	if got := strings.Join(r.args[1], " "); got != "-r /repo dump snapshot db.sql" {
		t.Fatalf("dump argv: %s", got)
	}
	for _, argv := range r.args {
		for _, arg := range argv {
			if arg == "pw" {
				t.Fatal("restic secret appeared in argv")
			}
		}
	}
}

func TestRestoreRejectsInvalidInput(t *testing.T) {
	c := New(&scriptedRunner{})
	if err := c.Restore(context.Background(), Repo{Kind: "local", Location: "/repo"}, "pw", Credentials{}, "snap", "relative", nil); err == nil {
		t.Fatal("accepted relative target")
	}
	if _, err := c.DumpSnapshotFile(context.Background(), Repo{Kind: "local", Location: "/repo"}, "pw", Credentials{}, "snap", ""); err == nil {
		t.Fatal("accepted empty dump path")
	}
}

type verifyRunner struct{ calls [][]string }

func (v *verifyRunner) Run(_ context.Context, _ string, args []string, _ exec.RunOpts) ([]byte, []byte, int, error) {
	v.calls = append(v.calls, append([]string(nil), args...))
	if len(args) > 2 && args[2] == "snapshots" {
		return []byte(`[{"id":"snap","paths":["/restore.txt"]}]`), nil, 0, nil
	}
	for i, arg := range args {
		if arg == "restore" {
			for n, a := range args {
				if a == "--target" {
					return nil, nil, 0, os.WriteFile(filepath.Join(args[n+1], "restore.txt"), []byte("data"), 0600)
				}
			}
			_ = i
		}
	}
	return nil, nil, 0, nil
}
func TestVerifyRunsStructuralSubsetAndRestoreComparison(t *testing.T) {
	r := &verifyRunner{}
	c := New(r)
	c.TempDir = t.TempDir()
	if err := c.Verify(context.Background(), Repo{Kind: "local", Location: "/repo"}, "pw", Credentials{}, "read-data", 4); err != nil {
		t.Fatal(err)
	}
	if len(r.calls) != 4 {
		t.Fatalf("expected check, subset, snapshots, restore; got %d", len(r.calls))
	}
	if r.calls[0][2] != "check" || r.calls[1][2] != "check" || r.calls[1][3] != "--read-data-subset" || r.calls[1][4] != "5/7" || r.calls[3][2] != "restore" || r.calls[3][6] != "--verify" {
		t.Fatalf("unexpected verify argv: %#v", r.calls)
	}
}

func (f *fakeRunner) Run(_ context.Context, _ string, args []string, o exec.RunOpts) ([]byte, []byte, int, error) {
	f.calls++
	f.args = append([]string(nil), args...)
	f.opts = o
	f.passwordFile = envValue(o.Env, "RESTIC_PASSWORD_FILE")
	if st, e := os.Stat(f.passwordFile); e == nil {
		f.passwordMode = st.Mode().Perm()
	}
	if b, e := os.ReadFile(f.passwordFile); e == nil {
		f.passwordValue = string(b)
	}
	for i, arg := range args {
		if arg == "-o" && i+1 < len(args) && strings.HasPrefix(args[i+1], "sftp.args=") {
			fields := strings.Fields(strings.TrimPrefix(args[i+1], "sftp.args="))
			for i := 0; i+1 < len(fields); i++ {
				if fields[i] == "-i" {
					p := fields[i+1]
					if st, e := os.Stat(p); e == nil {
						f.keyMode = st.Mode().Perm()
					}
					if b, e := os.ReadFile(p); e == nil {
						f.keyValue = string(b)
					}
				}
			}
		}
	}
	if len(args) >= 2 && args[len(args)-2] == "cat" && args[len(args)-1] == "config" {
		if f.existingPassword == "" {
			return nil, nil, f.code, f.err
		}
		if f.passwordValue == f.existingPassword {
			return nil, nil, 0, nil
		}
		return nil, nil, 12, errors.New("wrong password")
	}
	return nil, []byte(f.stderr), f.code, f.err
}

func TestInitSFTPKeyPassedByTempPathOnly(t *testing.T) {
	d := t.TempDir()
	f := &fakeRunner{}
	key := "PRIVATE KEY DATA"
	c := New(f)
	c.TempDir = d
	if err := c.Init(context.Background(), Repo{Kind: "sftp", Location: "sftp:user@host:/repo"}, "pw", Credentials{SSHKey: key}); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(f.args, " ")
	if strings.Contains(joined, key) || !strings.Contains(joined, "sftp.args=-i ") || !strings.Contains(joined, "BatchMode=yes") {
		t.Fatalf("unexpected argv: %q", joined)
	}
	if f.keyMode != 0600 || f.keyValue != key {
		t.Fatalf("key temp custody mode=%o value=%q", f.keyMode, f.keyValue)
	}
	keyOption := ""
	for i, arg := range f.args {
		if arg == "-o" && i+1 < len(f.args) && strings.HasPrefix(f.args[i+1], "sftp.args=") {
			keyOption = f.args[i+1]
		}
	}
	if keyOption == "" {
		t.Fatal("sftp.args option missing")
	}
	if _, err := os.Stat(strings.Fields(strings.TrimPrefix(keyOption, "sftp.args="))[1]); !os.IsNotExist(err) {
		t.Fatalf("key file not cleaned: %v", err)
	}
}
func envValue(env []string, key string) string {
	for _, v := range env {
		if strings.HasPrefix(v, key+"=") {
			return strings.TrimPrefix(v, key+"=")
		}
	}
	return ""
}

func TestInitSecretsOffArgvAndPasswordFileLifecycle(t *testing.T) {
	d := t.TempDir()
	f := &fakeRunner{}
	c := New(f)
	c.TempDir = d
	if err := c.Init(context.Background(), Repo{Kind: "s3", Location: "s3:https://s3.example/bucket"}, "strong-password", Credentials{AWSAccessKeyID: "id-secret", AWSSecretAccessKey: "secret-secret"}); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(f.args, " ")
	for _, secret := range []string{"strong-password", "id-secret", "secret-secret"} {
		if strings.Contains(joined, secret) {
			t.Fatalf("secret appeared in argv: %s", joined)
		}
	}
	p := envValue(f.opts.Env, "RESTIC_PASSWORD_FILE")
	if p == "" {
		t.Fatal("missing password file env")
	}
	if f.passwordMode != 0600 || f.passwordValue != "strong-password" {
		t.Fatalf("password file mode/content: %o %q", f.passwordMode, f.passwordValue)
	}
	if _, e := os.Stat(p); !os.IsNotExist(e) {
		t.Fatalf("password file not cleaned: %v", e)
	}
	if envValue(f.opts.Env, "AWS_ACCESS_KEY_ID") != "id-secret" || envValue(f.opts.Env, "AWS_SECRET_ACCESS_KEY") != "secret-secret" {
		t.Fatal("S3 credentials were not passed through the environment")
	}
}
func TestInitAcceptsExistingRepoOnlyAfterPasswordVerification(t *testing.T) {
	f := &fakeRunner{code: 1, stderr: "backend-specific init failure", existingPassword: "pw"}
	if err := New(f).Init(context.Background(), Repo{Kind: "local", Location: "/tmp/repo"}, "pw", Credentials{}); err != nil {
		t.Fatal(err)
	}
	if f.calls != 2 {
		t.Fatalf("expected authenticated replay verification, got %d commands", f.calls)
	}
}
func TestInitRefusesExistingRepoWithDifferentPassword(t *testing.T) {
	f := &fakeRunner{code: 1, existingPassword: "other"}
	err := New(f).Init(context.Background(), Repo{Kind: "sftp", Location: "sftp:user@host:/repo"}, "pw", Credentials{SSHKey: "key"})
	var exitErr *ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != 12 || f.calls != 2 {
		t.Fatalf("unverified repo accepted: err=%v calls=%d", err, f.calls)
	}
}
func TestInitExitCodes(t *testing.T) {
	for _, code := range []int{3, 11, 12} {
		t.Run(string(rune('0'+code)), func(t *testing.T) {
			f := &fakeRunner{code: code, err: errors.New("exit")}
			e := New(f).Init(context.Background(), Repo{Kind: "local", Location: "/tmp/repo"}, "pw", Credentials{})
			var x *ExitError
			if !errors.As(e, &x) || x.Code != code {
				t.Fatalf("got %v", e)
			}
			want := map[int]string{3: "agent_error", 11: "locked", 12: "precondition_failed"}[code]
			if x.RPCCode() != want {
				t.Fatalf("exit %d mapped to %s, want %s", code, x.RPCCode(), want)
			}
		})
	}
}

type backupRunner struct {
	args             []string
	opts             exec.RunOpts
	snapshotResponse []byte
	snapshotCode     int
	snapshotErr      error
}

func (f *backupRunner) Run(_ context.Context, _ string, args []string, o exec.RunOpts) ([]byte, []byte, int, error) {
	f.args, f.opts = append([]string(nil), args...), o
	for _, arg := range args {
		if arg == "snapshots" {
			if f.snapshotCode != 0 || f.snapshotErr != nil {
				return nil, nil, f.snapshotCode, f.snapshotErr
			}
			if f.snapshotResponse != nil {
				return f.snapshotResponse, nil, 0, nil
			}
			return []byte(`[{"id":"abc123"}]`), nil, 0, nil
		}
	}
	return []byte(`{"message_type":"summary","snapshot_id":"abc123"}`), nil, 0, nil
}

func TestSnapshotsByTag(t *testing.T) {
	f := &backupRunner{}
	c := New(f)
	c.TempDir = t.TempDir()
	id, err := c.SnapshotsByTag(context.Background(), Repo{Kind: "local", Location: "/repo"}, "repo-password", Credentials{}, "panel-backup-job:job-1")
	if err != nil || id != "abc123" {
		t.Fatalf("snapshot=%q err=%v", id, err)
	}
	if joined := strings.Join(f.args, " "); !strings.Contains(joined, "snapshots --json --tag panel-backup-job:job-1") {
		t.Fatalf("unexpected arguments: %v", f.args)
	}
	empty := &backupRunner{snapshotResponse: []byte(`[]`)}
	id, err = New(empty).SnapshotsByTag(context.Background(), Repo{Kind: "local", Location: "/repo"}, "repo-password", Credentials{}, "panel-backup-job:job-1")
	if err != nil || id != "" {
		t.Fatalf("empty snapshot=%q err=%v", id, err)
	}
	failed := &backupRunner{snapshotCode: 3, snapshotErr: errors.New("provider unavailable")}
	if _, err = New(failed).SnapshotsByTag(context.Background(), Repo{Kind: "local", Location: "/repo"}, "repo-password", Credentials{}, "panel-backup-job:job-1"); err == nil {
		t.Fatal("provider error reported as an empty result")
	}
}

func TestBackupUsesPasswordFileAndReturnsSnapshot(t *testing.T) {
	f := &backupRunner{}
	c := New(f)
	c.TempDir = t.TempDir()
	id, err := c.Backup(context.Background(), Repo{Kind: "local", Location: "/repo"}, "repo-password", Credentials{}, "/tmp/stage")
	if err != nil || id != "abc123" {
		t.Fatalf("snapshot=%q err=%v", id, err)
	}
	for _, arg := range f.args {
		if arg == "repo-password" {
			t.Fatal("password passed on argv")
		}
	}
	if envValue(f.opts.Env, "RESTIC_PASSWORD_FILE") == "" {
		t.Fatal("password file env missing")
	}
}
