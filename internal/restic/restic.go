// Package restic provides the small, secret-safe Restic execution surface used
// by the agent. It accepts argv as slices and never places credentials in argv.
package restic

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"novapanel/internal/exec"
)

type Repo struct{ Kind, Location string }
type Credentials struct{ AWSAccessKeyID, AWSSecretAccessKey, SSHKey string }
type Client struct {
	Runner  exec.Runner
	Program string
	TempDir string
}
type Runner = Client

type ExitError struct{ Code int }

func (e *ExitError) Error() string { return fmt.Sprintf("restic exited with code %d", e.Code) }
func (e *ExitError) RPCCode() string {
	switch e.Code {
	case 3:
		return "agent_error"
	case 11:
		return "locked"
	case 12:
		return "precondition_failed"
	default:
		return "agent_error"
	}
}

func New(r exec.Runner) *Client { return &Client{Runner: r, Program: "/usr/bin/restic"} }
func (c *Client) argv(repo Repo, args ...string) ([]string, error) {
	if c.Runner == nil || repo.Location == "" || (repo.Kind != "local" && repo.Kind != "sftp" && repo.Kind != "s3") {
		return nil, errors.New("invalid restic configuration")
	}
	return append([]string{"-r", repo.Location}, args...), nil
}

func (c *Client) Init(ctx context.Context, repo Repo, password string, creds Credentials) error {
	args, err := c.argv(repo, "init")
	if err != nil {
		return err
	}
	if password == "" {
		return errors.New("empty restic password")
	}
	f, err := os.CreateTemp(c.TempDir, "novapanel-restic-password-*")
	if err != nil {
		return err
	}
	path := f.Name()
	defer os.Remove(path)
	if err = f.Chmod(0600); err == nil {
		_, err = f.WriteString(password)
	}
	if err == nil {
		err = f.Sync()
	}
	ce := f.Close()
	if err == nil {
		err = ce
	}
	if err != nil {
		return err
	}
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if st.Mode().Perm() != 0600 {
		return errors.New("unsafe restic password file")
	}
	env := filteredEnv(os.Environ())
	env = append(env, "RESTIC_PASSWORD_FILE="+path)
	if repo.Kind == "s3" {
		if creds.AWSAccessKeyID == "" || creds.AWSSecretAccessKey == "" {
			return errors.New("missing s3 credentials")
		}
		env = append(env, "AWS_ACCESS_KEY_ID="+creds.AWSAccessKeyID, "AWS_SECRET_ACCESS_KEY="+creds.AWSSecretAccessKey)
	}
	if repo.Kind == "sftp" {
		if creds.SSHKey == "" {
			return errors.New("missing sftp key")
		}
		k, err := os.CreateTemp(c.TempDir, "novapanel-restic-key-*")
		if err != nil {
			return err
		}
		keyPath := k.Name()
		defer os.Remove(keyPath)
		if err = k.Chmod(0600); err == nil {
			_, err = k.WriteString(creds.SSHKey)
		}
		if err == nil {
			err = k.Sync()
		}
		ce := k.Close()
		if err == nil {
			err = ce
		}
		if err != nil {
			return err
		}
		env = append(env, "RESTIC_SFTP_COMMAND=ssh -i "+keyPath+" -o IdentitiesOnly=yes -o BatchMode=yes")
	}
	_, stderr, code, runErr := c.Runner.Run(ctx, c.Program, args, exec.RunOpts{Env: env})
	if code != 0 && strings.Contains(strings.ToLower(string(stderr)), "already initialized") {
		// An existing repository is accepted only if the write-ahead password
		// authenticates against it; a location match alone never proves ownership.
		verifyArgs, argErr := c.argv(repo, "cat", "config")
		if argErr != nil {
			return argErr
		}
		_, _, verifyCode, verifyErr := c.Runner.Run(ctx, c.Program, verifyArgs, exec.RunOpts{Env: env})
		if verifyCode == 0 && verifyErr == nil {
			return nil
		}
		if verifyCode > 0 {
			return &ExitError{Code: verifyCode}
		}
		return verifyErr
	}
	if runErr != nil && code < 0 {
		return runErr
	}
	if code != 0 {
		return &ExitError{Code: code}
	}
	return nil
}

func filteredEnv(in []string) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		k, _, _ := strings.Cut(v, "=")
		if k != "RESTIC_PASSWORD" && k != "RESTIC_PASSWORD_FILE" && k != "AWS_ACCESS_KEY_ID" && k != "AWS_SECRET_ACCESS_KEY" {
			out = append(out, v)
		}
	}
	return out
}

// ValidatePasswordFile exposes a strict check for tests and downstream callers.
func ValidatePasswordFile(path string) error {
	st, e := os.Lstat(filepath.Clean(path))
	if e != nil {
		return e
	}
	if !st.Mode().IsRegular() || st.Mode().Perm() != 0600 {
		return errors.New("unsafe secret file")
	}
	return nil
}
