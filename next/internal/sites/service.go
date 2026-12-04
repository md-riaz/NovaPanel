package sites

import (
	"context"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/md-riaz/NovaPanel/next/internal/control"
)

const (
	idPattern     = `^[a-f0-9]{32}$`
	domainPattern = `^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:[.][A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)+$`
	keyPattern    = `^[A-Za-z0-9._:-]{1,128}$`
	pathPattern   = `^[A-Za-z0-9_-][A-Za-z0-9._-]{0,79}(?:/[A-Za-z0-9_-][A-Za-z0-9._-]{0,79})*$`
	maxDomain     = 253
	maxPath       = 240
	maxContent    = 1 << 20
	maxLogOutput  = 16 << 10
)

var (
	validID     = regexp.MustCompile(idPattern).MatchString
	validDomain = regexp.MustCompile(domainPattern).MatchString
	validKey    = regexp.MustCompile(keyPattern).MatchString
	validPath   = regexp.MustCompile(pathPattern).MatchString
)

type Service struct {
	Store control.Store
}

func (s *Service) List(ctx context.Context, actor control.Actor) ([]control.Site, error) {
	if actor.ID == "" {
		return nil, control.ErrUnauthorized
	}
	records, err := s.Store.Sites(ctx)
	if records == nil && err == nil {
		records = []control.Site{}
	}
	return records, err
}

func (s *Service) Get(ctx context.Context, actor control.Actor, id string) (control.Site, error) {
	if actor.ID == "" {
		return control.Site{}, control.ErrUnauthorized
	}
	if !validID(id) {
		return control.Site{}, invalid("site ID must be 32 lowercase hexadecimal characters")
	}
	return s.Store.Site(ctx, id)
}

func ValidateCreate(domain, workload string) error {
	if err := validateDomain(domain); err != nil {
		return err
	}
	if workload != "static" && workload != "php" {
		return invalid("workload must be static or php")
	}
	return nil
}

func validateDomain(domain string) error {
	if len(domain) > maxDomain || !validDomain(domain) || net.ParseIP(domain) != nil {
		return invalid("domain must be a DNS hostname such as example.com")
	}
	return nil
}

func (s *Service) Create(ctx context.Context, actor control.Actor, key, domain, workload string) (control.Job, error) {
	return s.admit(ctx, actor, key, control.Intent{Kind: control.CreateSite, Domain: domain, Workload: workload})
}

func (s *Service) ChangeDomain(ctx context.Context, actor control.Actor, key, id, domain string) (control.Job, error) {
	return s.admit(ctx, actor, key, control.Intent{Kind: control.ChangeDomain, SiteID: id, Domain: domain})
}

func (s *Service) Publish(ctx context.Context, actor control.Actor, key, id, path string, content []byte) (control.Job, error) {
	return s.admit(ctx, actor, key, control.Intent{Kind: control.PublishFile, SiteID: id, Path: path, Content: content})
}

func (s *Service) Remove(ctx context.Context, actor control.Actor, key, id string) (control.Job, error) {
	return s.admit(ctx, actor, key, control.Intent{Kind: control.RemoveSite, SiteID: id})
}

func (s *Service) CheckDNS(ctx context.Context, actor control.Actor, key, id string) (control.Job, error) {
	return s.admit(ctx, actor, key, control.Intent{Kind: control.CheckDNS, SiteID: id})
}

func (s *Service) IssueTLS(ctx context.Context, actor control.Actor, key, id string) (control.Job, error) {
	return s.admit(ctx, actor, key, control.Intent{Kind: control.IssueTLS, SiteID: id})
}

func (s *Service) RenewTLS(ctx context.Context, actor control.Actor, key, id string) (control.Job, error) {
	return s.admit(ctx, actor, key, control.Intent{Kind: control.RenewTLS, SiteID: id})
}

func (s *Service) Backup(ctx context.Context, actor control.Actor, key, id string) (control.Job, error) {
	return s.admit(ctx, actor, key, control.Intent{Kind: control.BackupSite, SiteID: id})
}

func (s *Service) Restore(ctx context.Context, actor control.Actor, key, id, backupID string) (control.Job, error) {
	return s.admit(ctx, actor, key, control.Intent{Kind: control.RestoreSite, SiteID: id, BackupID: backupID})
}

func (s *Service) ReadLogs(ctx context.Context, actor control.Actor, key, id string) (control.Job, error) {
	return s.admit(ctx, actor, key, control.Intent{Kind: control.ReadLogs, SiteID: id})
}

func (s *Service) Jobs(ctx context.Context, actor control.Actor, siteID string) ([]control.Job, error) {
	if actor.ID == "" {
		return nil, control.ErrUnauthorized
	}
	if siteID != "" && !validID(siteID) {
		return nil, invalid("site ID must be 32 lowercase hexadecimal characters")
	}
	records, err := s.Store.Jobs(ctx, siteID)
	if records == nil && err == nil {
		return []control.Job{}, nil
	}
	records = slices.Clone(records)
	for index := range records {
		if records[index].Kind == control.ReadLogs {
			records[index].Output = ""
		}
	}
	return records, err
}

func (s *Service) Job(ctx context.Context, actor control.Actor, id string) (control.Job, error) {
	if actor.ID == "" {
		return control.Job{}, control.ErrUnauthorized
	}
	if !validID(id) {
		return control.Job{}, invalid("job ID must be 32 lowercase hexadecimal characters")
	}
	result, err := s.Store.Job(ctx, id)
	return boundedLog(result), err
}

func (s *Service) admit(ctx context.Context, actor control.Actor, key string, intent control.Intent) (control.Job, error) {
	if actor.ID == "" {
		return control.Job{}, control.ErrUnauthorized
	}
	if !validKey(key) {
		return control.Job{}, invalid("idempotency key must be 1–128 ASCII letters, digits, dots, underscores, colons or hyphens")
	}
	if intent.Kind != control.CreateSite && !validID(intent.SiteID) {
		return control.Job{}, invalid("site ID must be 32 lowercase hexadecimal characters")
	}
	switch intent.Kind {
	case control.CreateSite:
		if err := ValidateCreate(intent.Domain, intent.Workload); err != nil {
			return control.Job{}, err
		}
		intent.Domain = strings.ToLower(intent.Domain)
	case control.ChangeDomain:
		if err := validateDomain(intent.Domain); err != nil {
			return control.Job{}, err
		}
		intent.Domain = strings.ToLower(intent.Domain)
	case control.PublishFile:
		if len(intent.Path) > maxPath || !validPath(intent.Path) {
			return control.Job{}, invalid("path must be a relative site file path, at most 240 bytes, with segments of at most 80 bytes not starting with a dot")
		}
		if len(intent.Content) > maxContent {
			return control.Job{}, invalid("file content must be at most 1 MiB")
		}
		if len(intent.Content) == 0 {
			intent.Content = nil
		}
	case control.RestoreSite:
		if !validID(intent.BackupID) {
			return control.Job{}, invalid("backup ID must be 32 lowercase hexadecimal characters")
		}
	}
	job, err := s.Store.Admit(ctx, actor, key, intent)
	if job.Kind == control.ReadLogs {
		job.Output = ""
	}
	return job, err
}

func boundedLog(job control.Job) control.Job {
	if job.Kind == control.ReadLogs && len(job.Output) > maxLogOutput {
		output := job.Output[len(job.Output)-maxLogOutput:]
		for len(output) > 0 && !utf8.RuneStart(output[0]) {
			output = output[1:]
		}
		job.Output = output
	}
	return job
}

func invalid(message string) error {
	return fmt.Errorf("%w: %s", control.ErrInvalid, message)
}
