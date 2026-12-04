//go:build linux

package hostruntime

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/md-riaz/NovaPanel/next/internal/control"
	"golang.org/x/sys/unix"
)

type siteState struct {
	ID, Domain, Workload, Release, Certificate, LastJob string
	Removed                                             bool
}

type jobState struct {
	Fingerprint string
	Done        bool
	Code        string
	Outcome     control.Outcome
}

type transition struct {
	Before, After siteState
	Job           jobState
}

var absoluteChars = regexp.MustCompile("^/[a-zA-Z0-9_./-]+$")

func safeAbsolute(name string) bool {
	return absoluteChars.MatchString(name) && filepath.Clean(name) == name
}

func trustedDir(name string, mode os.FileMode, create bool) error {
	if name == "/" {
		return nil
	}
	if err := trustedDir(filepath.Dir(name), 0711, create); err != nil {
		return err
	}
	var info unix.Stat_t
	err := unix.Lstat(name, &info)
	if errors.Is(err, unix.ENOENT) && create {
		if err := os.Mkdir(name, mode); err != nil {
			return err
		}
		if err := os.Chmod(name, mode); err != nil {
			return err
		}
		if err := syncDir(filepath.Dir(name)); err != nil {
			return err
		}
		err = unix.Lstat(name, &info)
	}
	if err != nil {
		return err
	}
	if info.Uid != 0 || info.Mode&unix.S_IFMT != unix.S_IFDIR || info.Mode&0022 != 0 {
		return fmt.Errorf("unsafe host directory %s: %w", name, control.ErrConflict)
	}
	if mode == 0700 && info.Mode&0077 != 0 {
		return fmt.Errorf("private host directory %s is not private: %w", name, control.ErrConflict)
	}
	return nil
}

func syncDir(name string) error {
	dir, err := os.Open(name)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func regular(name string, owner ...uint32) (*os.File, error) {
	file, err := os.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	var info unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &info); err != nil {
		file.Close()
		return nil, err
	}
	for _, uid := range owner {
		if info.Uid == uid && info.Mode&unix.S_IFMT == unix.S_IFREG && info.Nlink == 1 && info.Mode&0022 == 0 {
			return file, nil
		}
	}
	file.Close()
	return nil, fmt.Errorf("unsafe host file %s: %w", name, control.ErrConflict)
}

func atomicFile(name string, mode os.FileMode, write func(*os.File) error) error {
	dir := filepath.Dir(name)
	file, err := os.CreateTemp(dir, ".np-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err := file.Chmod(mode); err != nil {
		return err
	}
	if err := write(file); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), name); err != nil {
		return err
	}
	return syncDir(dir)
}

func writeJSON(name string, value any) error {
	return atomicFile(name, 0600, func(file *os.File) error { return json.NewEncoder(file).Encode(value) })
}

func writeReply(writer io.Writer, result response) {
	json.NewEncoder(writer).Encode(result)
}

func readJSON(name string, limit int64, value any) error {
	file, err := regular(name, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	return decode(file, limit, value)
}

func removeFile(name string) error {
	if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDir(filepath.Dir(name))
}

func (host *runtimeHost) jobFile(id string) string {
	return filepath.Join(host.Root, "jobs", id+".json")
}

func (host *runtimeHost) siteFile(id string) string {
	return filepath.Join(host.Root, "state", id+".json")
}

func (host *runtimeHost) pendingFile() string {
	return filepath.Join(host.Root, "state", "pending.json")
}

func (host *runtimeHost) apply(ctx context.Context, input request) (control.Outcome, error) {
	if err := host.recoverSwitch(ctx); err != nil {
		return control.Outcome{}, errors.Join(control.ErrUnavailable, err)
	}
	data, err := json.Marshal(input)
	if err != nil {
		return control.Outcome{}, err
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256(data))
	job := jobState{Fingerprint: fingerprint}
	err = readJSON(host.jobFile(input.JobID), maxReply, &job)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return control.Outcome{}, err
	}
	if job.Fingerprint != fingerprint {
		return control.Outcome{}, control.ErrConflict
	}
	if job.Done {
		if input.Intent.Kind == control.ReadLogs && job.Code == "" {
			var site siteState
			if err := readJSON(host.siteFile(input.Intent.SiteID), maxReply, &site); err != nil || site.Removed || site.ID != input.Intent.SiteID {
				return control.Outcome{}, control.ErrNotFound
			}
		}
		return job.Outcome, (response{Outcome: job.Outcome, Code: job.Code}).err()
	}
	if errors.Is(err, os.ErrNotExist) {
		if err := writeJSON(host.jobFile(input.JobID), job); err != nil {
			return control.Outcome{}, err
		}
	}
	outcome, err := host.execute(ctx, input, job)
	if err != nil {
		result := reply(outcome, err)
		if result.Code != "unavailable" && ctx.Err() == nil {
			job.Done, job.Code, job.Outcome = true, result.Code, result.Outcome
			if persistErr := writeJSON(host.jobFile(input.JobID), job); persistErr != nil {
				return outcome, errors.Join(control.ErrUnavailable, err, persistErr)
			}
		}
	}
	return outcome, err
}

func (host *runtimeHost) execute(ctx context.Context, input request, job jobState) (control.Outcome, error) {
	intent, jobID := input.Intent, input.JobID
	var site siteState
	err := readJSON(host.siteFile(intent.SiteID), maxReply, &site)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return control.Outcome{}, err
	}
	if errors.Is(err, os.ErrNotExist) && intent.Kind == control.RemoveSite {
		// A failed create may have staged a workspace without committing a site.
		// Its durable ID proves ownership only with the matching workspace marker.
		for _, dir := range []string{nginxDir, phpDir} {
			file := filepath.Join(dir, "novapanel-starter-"+intent.SiteID+".conf")
			if _, err := os.Lstat(file); !errors.Is(err, os.ErrNotExist) {
				return control.Outcome{}, control.ErrConflict
			}
		}
		if _, err := os.Lstat(host.workspace(intent.SiteID)); err == nil {
			if err := host.clearSiteFiles(intent.SiteID); err != nil {
				return control.Outcome{}, err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return control.Outcome{}, err
		}
		tombstone := siteState{ID: intent.SiteID, Removed: true, LastJob: jobID}
		if err := writeJSON(host.siteFile(intent.SiteID), tombstone); err != nil {
			return control.Outcome{}, errors.Join(control.ErrUnavailable, err)
		}
		return host.complete(jobID, job, control.Outcome{Message: "Site reservation removed; backups retained."})
	}
	if site.Removed && intent.Kind == control.RemoveSite {
		return host.complete(jobID, job, control.Outcome{Message: "Site already removed; backups retained."})
	}
	if intent.Kind == control.CreateSite {
		if site.ID != "" {
			return control.Outcome{}, control.ErrConflict
		}
	} else if site.ID != intent.SiteID || site.Removed {
		return control.Outcome{}, control.ErrNotFound
	} else if err := host.checkContent(site.ID); err != nil {
		return control.Outcome{}, err
	}
	after := site
	after.LastJob = jobID
	var outcome control.Outcome
	switch intent.Kind {
	case control.CreateSite:
		after.ID, after.Domain, after.Workload, after.Release = intent.SiteID, intent.Domain, intent.Workload, jobID
		if err := host.availableDomain(after); err != nil {
			return outcome, err
		}
		if err := host.preflight(ctx, transition{Before: site, After: after}); err != nil {
			return outcome, err
		}
		if _, err := host.ensureAccount(ctx, after, true); err != nil {
			return outcome, err
		}
		if err := host.prepareContent(after.ID); err != nil {
			return outcome, err
		}
		if err := host.stageRelease(ctx, site, after, intent, jobID); err != nil {
			return outcome, err
		}
		outcome.Message = "Site is serving its starter release. Check DNS before enabling HTTPS."
	case control.ChangeDomain:
		after.Domain = intent.Domain
		if err := host.availableDomain(after); err != nil {
			return outcome, err
		}
		if after.Domain != site.Domain {
			after.Certificate = ""
			outcome.DNS, outcome.TLS = "unknown", "off"
		}
		outcome.Message = "Domain configured. Check DNS before enabling HTTPS."
	case control.PublishFile, control.RestoreSite:
		after.Release = jobID
		if err := host.stageRelease(ctx, site, after, intent, jobID); err != nil {
			return outcome, err
		}
		outcome.Message = "Release published."
	case control.RemoveSite:
		after.Removed = true
		outcome.Message = "Site removed; backups retained."
	case control.CheckDNS:
		outcome = host.checkDNS(ctx, site.Domain)
		if site.Certificate != "" {
			if host.httpsReady(ctx, site, true) {
				outcome.TLS = "active"
			} else {
				outcome.TLS = "unavailable"
				outcome.Message += " HTTPS verification failed; check certificate renewal and the local Nginx listener."
			}
		}
		return host.complete(jobID, job, outcome)
	case control.IssueTLS, control.RenewTLS:
		if intent.Kind == control.RenewTLS && site.Certificate == "" {
			return outcome, control.ErrConflict
		}
		if intent.Kind == control.IssueTLS && site.Certificate != "" {
			if !host.httpsReady(ctx, site, true) {
				return control.Outcome{Message: "Use renew to replace the configured certificate; it did not verify."}, control.ErrConflict
			}
			return host.complete(jobID, job, control.Outcome{TLS: "active", Message: "HTTPS is already configured; use renew to replace the certificate."})
		}
		outcome = host.checkDNS(ctx, site.Domain)
		if outcome.DNS != dnsReady || host.ACMEEmail == "" {
			if host.ACMEEmail == "" {
				outcome.Message = "Configure PANEL_ACME_EMAIL before requesting a certificate."
			}
			return outcome, fmt.Errorf("HTTPS precondition: %w", control.ErrConflict)
		}
		after.Certificate = jobID
		if err := host.stageCertificate(ctx, after); err != nil {
			outcome.Message = "Certificate request failed; verify DNS, port 80 and the ACME endpoint."
			return outcome, err
		}
		outcome.TLS, outcome.Message = "active", "HTTPS certificate installed."
	case control.BackupSite:
		if err := host.backup(site, jobID); err != nil {
			return outcome, err
		}
		return host.complete(jobID, job, control.Outcome{Output: jobID, Message: "Backup saved: site metadata and files only."})
	case control.ReadLogs:
		outcome.Output, err = host.logs(site, intent.Path)
		if err != nil {
			return control.Outcome{}, err
		}
		return host.complete(jobID, job, outcome)
	default:
		return outcome, control.ErrInvalid
	}
	job.Done, job.Outcome = true, outcome
	if err := host.switchSite(ctx, transition{site, after, job}); err != nil {
		return control.Outcome{Message: "Host change failed; the existing site configuration was retained or will be recovered."}, err
	}
	return outcome, nil
}

func (host *runtimeHost) complete(id string, job jobState, outcome control.Outcome) (control.Outcome, error) {
	job.Done, job.Outcome = true, outcome
	if err := writeJSON(host.jobFile(id), job); err != nil {
		return outcome, errors.Join(control.ErrUnavailable, err)
	}
	return outcome, nil
}

func (host *runtimeHost) recoverSwitch(ctx context.Context) error {
	var pending transition
	if err := readJSON(host.pendingFile(), maxReply, &pending); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var committed siteState
	err := readJSON(host.siteFile(pending.After.ID), maxReply, &committed)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if committed == pending.After {
		return host.finishSwitch(pending)
	}
	if committed != pending.Before {
		return control.ErrConflict
	}
	if err := host.installConfigs(ctx, pending, false); err != nil {
		return fmt.Errorf("cannot recover old Nginx/PHP-FPM configuration: %w", err)
	}
	return removeFile(host.pendingFile())
}

func (host *runtimeHost) switchSite(ctx context.Context, pending transition) error {
	if err := host.preflight(ctx, pending); err != nil {
		return err
	}
	if err := writeJSON(host.pendingFile(), pending); err != nil {
		return err
	}
	if err := host.installConfigs(ctx, pending, true); err != nil {
		recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if recoveryErr := host.recoverSwitch(recovery); recoveryErr != nil {
			return errors.Join(control.ErrUnavailable, err, recoveryErr)
		}
		return err
	}
	if err := writeJSON(host.siteFile(pending.After.ID), pending.After); err != nil {
		return errors.Join(control.ErrUnavailable, err)
	}
	if err := host.finishSwitch(pending); err != nil {
		return errors.Join(control.ErrUnavailable, err)
	}
	return nil
}

func (host *runtimeHost) finishSwitch(pending transition) error {
	if pending.After.Removed {
		if err := host.clearSiteFiles(pending.After.ID); err != nil {
			return err
		}
	}
	if err := writeJSON(host.jobFile(pending.After.LastJob), pending.Job); err != nil {
		return err
	}
	return removeFile(host.pendingFile())
}

func (host *runtimeHost) availableDomain(site siteState) error {
	entries, err := os.ReadDir(filepath.Join(host.Root, "state"))
	if err != nil {
		return err
	}
	for _, entry := range entries {
		id := strings.TrimSuffix(entry.Name(), ".json")
		if id == site.ID || !stableID.MatchString(id) {
			continue
		}
		var existing siteState
		if err := readJSON(host.siteFile(id), maxReply, &existing); err != nil {
			return err
		}
		if !existing.Removed && existing.Domain == site.Domain {
			return control.ErrConflict
		}
	}
	return nil
}

func accountName(id string) string { return "np" + id[:30] }

func (host *runtimeHost) ensureAccount(ctx context.Context, site siteState, create bool) (int, error) {
	name, marker := accountName(site.ID), "novapanel-site-"+site.ID
	account, userErr := user.Lookup(name)
	group, groupErr := user.LookupGroup(name)
	missingUser, missingGroup := user.UnknownUserError(name), user.UnknownGroupError(name)
	if create && errors.Is(userErr, missingUser) && errors.Is(groupErr, missingGroup) {
		if err := run(ctx, "/usr/sbin/useradd", "--system", "--no-create-home", "--user-group", "--shell", "/usr/sbin/nologin", "--home-dir", "/nonexistent", "--comment", marker, "--", name); err != nil {
			return 0, err
		}
		account, userErr = user.Lookup(name)
		group, groupErr = user.LookupGroup(name)
	}
	if userErr != nil || groupErr != nil || account.Name != marker || account.HomeDir != "/nonexistent" || group.Gid != account.Gid {
		return 0, fmt.Errorf("site account ownership mismatch: %w", control.ErrConflict)
	}
	passwd, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return 0, err
	}
	entry := name + ":x:" + account.Uid + ":" + account.Gid + ":" + marker + ":/nonexistent:/usr/sbin/nologin"
	if !strings.Contains("\n"+string(passwd)+"\n", "\n"+entry+"\n") {
		return 0, control.ErrConflict
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil || uid <= 0 || uid == host.workerUID || uid == host.nginxUID {
		return 0, control.ErrConflict
	}
	gid, err := strconv.Atoi(account.Gid)
	if err != nil || gid <= 0 || gid == host.workerGID {
		return 0, control.ErrConflict
	}
	return gid, nil
}
