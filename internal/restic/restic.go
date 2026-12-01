// Package restic provides the small, secret-safe Restic execution surface used
// by the agent. It accepts argv as slices and never places credentials in argv.
package restic

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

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
		args = append(args, "-o", "sftp.args=-i "+keyPath+" -o IdentitiesOnly=yes -o BatchMode=yes")
	}
	_, _, code, runErr := c.Runner.Run(ctx, c.Program, args, exec.RunOpts{Env: env})
	if code != 0 {
		if runErr != nil && code < 0 {
			return runErr
		}
		// Backend-specific init errors are ambiguous; the saved password must
		// authenticate against config before an existing repo is accepted.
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
		if verifyErr != nil {
			return verifyErr
		}
		return &ExitError{Code: code}
	}
	return nil
}

func (c *Client) run(ctx context.Context, repo Repo, password string, creds Credentials, args []string, stdin io.Reader) ([]byte, error) {
	if password == "" {
		return nil, errors.New("empty restic password")
	}
	argv, err := c.argv(repo, args...)
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(c.TempDir, "novapanel-restic-password-*")
	if err != nil {
		return nil, err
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
		return nil, err
	}
	env := append(filteredEnv(os.Environ()), "RESTIC_PASSWORD_FILE="+path)
	if repo.Kind == "s3" {
		if creds.AWSAccessKeyID == "" || creds.AWSSecretAccessKey == "" {
			return nil, errors.New("missing s3 credentials")
		}
		env = append(env, "AWS_ACCESS_KEY_ID="+creds.AWSAccessKeyID, "AWS_SECRET_ACCESS_KEY="+creds.AWSSecretAccessKey)
	}
	if repo.Kind == "sftp" {
		if creds.SSHKey == "" {
			return nil, errors.New("missing sftp key")
		}
		k, e := os.CreateTemp(c.TempDir, "novapanel-restic-key-*")
		if e != nil {
			return nil, e
		}
		kp := k.Name()
		defer os.Remove(kp)
		if e = k.Chmod(0600); e == nil {
			_, e = k.WriteString(creds.SSHKey)
		}
		if e == nil {
			e = k.Sync()
		}
		kc := k.Close()
		if e == nil {
			e = kc
		}
		if e != nil {
			return nil, e
		}
		env = append(env, "RESTIC_SFTP_COMMAND=ssh -i "+kp+" -o IdentitiesOnly=yes -o BatchMode=yes")
	}
	out, _, code, runErr := c.Runner.Run(ctx, c.Program, argv, exec.RunOpts{Env: env, Stdin: stdin})
	if code != 0 {
		return nil, &ExitError{Code: code}
	}
	if runErr != nil {
		return nil, runErr
	}
	return out, nil
}

func (c *Client) runRetry(ctx context.Context, repo Repo, password string, creds Credentials, args []string, stdin io.Reader) ([]byte, error) {
	out, err := c.run(ctx, repo, password, creds, args, stdin)
	var x *ExitError
	if !errors.As(err, &x) || x.Code != 11 {
		return out, err
	}
	if e := c.UnlockStale(ctx, repo, password, creds); e != nil {
		return nil, e
	}
	return c.run(ctx, repo, password, creds, args, stdin)
}

// Backup adds a directory to an existing repository and returns the snapshot ID.
func (c *Client) Backup(ctx context.Context, repo Repo, password string, creds Credentials, source string) (string, error) {
	return c.BackupTagged(ctx, repo, password, creds, source, "")
}

func (c *Client) BackupTagged(ctx context.Context, repo Repo, password string, creds Credentials, source, tag string) (string, error) {
	args := []string{"backup", "--json"}
	if tag != "" {
		args = append(args, "--tag", tag)
	}
	args = append(args, source)
	out, err := c.runRetry(ctx, repo, password, creds, args, nil)
	if err != nil {
		return "", err
	}
	id, _, err := backupSummary(out)
	return id, err
}

// SnapshotsByTag returns the newest matching snapshot ID, if any.
func (c *Client) SnapshotsByTag(ctx context.Context, repo Repo, password string, creds Credentials, tag string) (string, error) {
	snapshots, err := c.Snapshots(ctx, repo, password, creds, tag)
	if err != nil || len(snapshots) == 0 {
		return "", err
	}
	return snapshots[len(snapshots)-1].ID, nil
}

// Restore extracts a snapshot beneath targetDir, optionally restricting paths.
func (c *Client) Restore(ctx context.Context, repo Repo, password string, creds Credentials, snapshotID, targetDir string, include []string) error {
	if snapshotID == "" || !filepath.IsAbs(targetDir) || strings.ContainsAny(snapshotID+targetDir, "\x00\r\n") {
		return errors.New("invalid restore request")
	}
	args := []string{"restore", snapshotID, "--target", targetDir}
	for _, p := range include {
		if p == "" || strings.ContainsAny(p, "\x00\r\n") {
			return errors.New("invalid restore include")
		}
		args = append(args, "--include", p)
	}
	_, err := c.runRetry(ctx, repo, password, creds, args, nil)
	return err
}

// DumpSnapshotFile returns one file from a snapshot without extracting the tree.
func (c *Client) DumpSnapshotFile(ctx context.Context, repo Repo, password string, creds Credentials, snapshotID, filePath string) ([]byte, error) {
	if snapshotID == "" || filePath == "" || strings.ContainsAny(snapshotID+filePath, "\x00\r\n") {
		return nil, errors.New("invalid snapshot dump request")
	}
	return c.runRetry(ctx, repo, password, creds, []string{"dump", snapshotID, filePath}, nil)
}

func (c *Client) BackupPath(ctx context.Context, repo Repo, password string, creds Credentials, path string, tags []string, host string) (string, int64, error) {
	if !filepath.IsAbs(path) || strings.ContainsAny(path, "\x00\r\n") || host == "" {
		return "", 0, errors.New("invalid backup path or host")
	}
	args := []string{"backup", "--json", path, "--host", host}
	for _, tag := range tags {
		if tag == "" || strings.ContainsAny(tag, "\x00\r\n") {
			return "", 0, errors.New("invalid backup tag")
		}
		args = append(args, "--tag", tag)
	}
	out, err := c.runRetry(ctx, repo, password, creds, args, nil)
	if err != nil {
		return "", 0, err
	}
	return backupSummary(out)
}

func backupSummary(out []byte) (string, int64, error) {
	var id string
	var bytes int64
	s := bufio.NewScanner(strings.NewReader(string(out)))
	s.Buffer(make([]byte, 4096), 1<<20)
	for s.Scan() {
		var row struct {
			MessageType string `json:"message_type"`
			SnapshotID  string `json:"snapshot_id"`
			TotalBytes  int64  `json:"total_bytes_processed"`
		}
		if json.Unmarshal(s.Bytes(), &row) == nil && row.MessageType == "summary" {
			id = row.SnapshotID
			bytes = row.TotalBytes
		}
	}
	if e := s.Err(); e != nil {
		return "", 0, e
	}
	if id == "" {
		return "", 0, errors.New("restic returned no snapshot")
	}
	return id, bytes, nil
}

func (c *Client) BackupDBStream(ctx context.Context, repo Repo, password string, creds Credentials, dbName string, host string, tags ...string) (string, int64, error) {
	if !databaseNameRE.MatchString(dbName) || host == "" {
		return "", 0, errors.New("invalid database backup target")
	}
	args := []string{"backup", "--json", "--host", host, "--stdin-filename", dbName + ".sql", "--stdin-from-command", "--", "mysqldump", "--single-transaction", "--routines", "--triggers", "--events", dbName}
	for _, tag := range tags {
		if tag == "" || strings.ContainsAny(tag, "\x00\r\n") {
			return "", 0, errors.New("invalid backup tag")
		}
		args = append(args[:2], append([]string{"--tag", tag}, args[2:]...)...)
	}
	return c.backupDBRetry(ctx, repo, password, creds, args)
}

var databaseNameRE = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)

func (c *Client) backupDBRetry(ctx context.Context, repo Repo, password string, creds Credentials, args []string) (string, int64, error) {
	out, err := c.run(ctx, repo, password, creds, args, nil)
	var x *ExitError
	if errors.As(err, &x) && x.Code == 11 {
		if e := c.UnlockStale(ctx, repo, password, creds); e != nil {
			return "", 0, e
		}
		out, err = c.run(ctx, repo, password, creds, args, nil)
	}
	if err != nil {
		return "", 0, err
	}
	return backupSummary(out)
}
func (c *Client) Snapshots(ctx context.Context, repo Repo, password string, creds Credentials, tags ...string) ([]Snapshot, error) {
	args := []string{"snapshots", "--json"}
	for _, tag := range tags {
		if tag == "" || strings.ContainsAny(tag, "\x00\r\n") {
			return nil, errors.New("invalid snapshot tag")
		}
		args = append(args, "--tag", tag)
	}
	out, e := c.runRetry(ctx, repo, password, creds, args, nil)
	if e != nil {
		return nil, e
	}
	var s []Snapshot
	if e = json.Unmarshal(out, &s); e != nil {
		return nil, e
	}
	return s, nil
}

type Snapshot struct {
	ID      string    `json:"id"`
	Time    time.Time `json:"time"`
	Host    string    `json:"hostname"`
	Paths   []string  `json:"paths"`
	Tags    []string  `json:"tags"`
	Summary struct {
		Bytes int64 `json:"total_bytes_processed"`
	} `json:"summary"`
}

func (c *Client) Verify(ctx context.Context, repo Repo, password string, creds Credentials, mode string, subset int) error {
	args := []string{"check"}
	if _, e := c.runRetry(ctx, repo, password, creds, args, nil); e != nil {
		return e
	}
	if mode == "read-data" {
		if subset < 0 || subset > 6 {
			return errors.New("invalid read-data subset")
		}
		args = append(args, "--read-data-subset", fmt.Sprintf("%d/7", subset+1))
	} else if mode != "check" {
		return errors.New("invalid verify mode")
	}
	if mode == "read-data" {
		if _, e := c.runRetry(ctx, repo, password, creds, args, nil); e != nil {
			return e
		}
	}
	snaps, e := c.Snapshots(ctx, repo, password, creds)
	if e != nil {
		return e
	}
	if len(snaps) == 0 {
		return errors.New("no snapshots to restore")
	}
	if len(snaps[len(snaps)-1].Paths) == 0 {
		return errors.New("snapshot has no paths to compare")
	}
	scratchDir, e := os.MkdirTemp(c.TempDir, "novapanel-restore-drill-*")
	if e != nil {
		return e
	}
	defer os.RemoveAll(scratchDir)
	_, e = c.runRetry(ctx, repo, password, creds, []string{"restore", snaps[len(snaps)-1].ID, "--target", scratchDir, "--verify"}, nil)
	if e != nil {
		return e
	}
	for _, source := range snaps[len(snaps)-1].Paths {
		if strings.ContainsAny(source, "\x00\r\n") {
			return errors.New("invalid snapshot path")
		}
		rel := filepath.Clean(source)
		if filepath.IsAbs(rel) {
			rel = strings.TrimLeft(rel, string(filepath.Separator))
		}
		if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return errors.New("invalid snapshot path")
		}
		restored := filepath.Join(scratchDir, rel)
		if _, e = os.Stat(restored); e != nil {
			return errors.New("restore drill comparison failed")
		}
	}
	return nil
}
func (c *Client) UnlockStale(ctx context.Context, repo Repo, password string, creds Credentials) error {
	_, e := c.run(ctx, repo, password, creds, []string{"unlock"}, nil)
	return e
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
