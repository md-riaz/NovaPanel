package restic

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"novapanel/internal/exec"
)

type fakeRunner struct {
	calls         int
	args          []string
	opts          exec.RunOpts
	code          int
	stderr        string
	err           error
	passwordFile  string
	passwordMode  os.FileMode
	passwordValue string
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
	if len(args) >= 2 && args[len(args)-2] == "cat" && args[len(args)-1] == "config" {
		return nil, nil, 0, nil
	}
	return nil, []byte(f.stderr), f.code, f.err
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
func TestInitAlreadyInitializedReplay(t *testing.T) {
	f := &fakeRunner{code: 1, stderr: "repository already initialized"}
	if err := New(f).Init(context.Background(), Repo{Kind: "local", Location: "/tmp/repo"}, "pw", Credentials{}); err != nil {
		t.Fatal(err)
	}
	if f.calls != 2 {
		t.Fatalf("expected authenticated replay verification, got %d commands", f.calls)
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
	args []string
	opts exec.RunOpts
}

func (f *backupRunner) Run(_ context.Context, _ string, args []string, o exec.RunOpts) ([]byte, []byte, int, error) {
	f.args = append([]string(nil), args...)
	f.opts = o
	return []byte(`{"message_type":"summary","snapshot_id":"abc123"}`), nil, 0, nil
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
