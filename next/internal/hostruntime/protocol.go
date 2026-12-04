package hostruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/md-riaz/NovaPanel/next/internal/control"
)

const (
	maxContent = 1 << 20
	maxRequest = 2 << 20
	maxReply   = 32 << 10
	jobTimeout = 4 * time.Minute
)

type Config struct {
	Root, Socket, WorkerUser, PanelAddress, PublicAddress, ACMEURL, ACMEEmail, DNSResolver, ExpectedAddress string
}

type Client struct{ Socket string }

var _ control.Executor = Client{}

type request struct {
	JobID  string         `json:"job_id"`
	Intent control.Intent `json:"intent"`
}

type response struct {
	Outcome control.Outcome `json:"outcome"`
	Code    string          `json:"code,omitempty"`
}

func (client Client) Apply(ctx context.Context, jobID string, intent control.Intent) (control.Outcome, error) {
	input := request{jobID, intent}
	if err := input.validate(); err != nil {
		return control.Outcome{}, err
	}
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", client.Socket)
	if err != nil {
		return control.Outcome{}, control.ErrUnavailable
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	conn.SetDeadline(time.Now().Add(jobTimeout + 10*time.Second))
	if err := json.NewEncoder(conn).Encode(input); err != nil {
		return control.Outcome{}, control.ErrUnavailable
	}
	if err := conn.(*net.UnixConn).CloseWrite(); err != nil {
		return control.Outcome{}, control.ErrUnavailable
	}
	var result response
	if err := decode(conn, maxReply, &result); err != nil {
		return control.Outcome{}, control.ErrUnavailable
	}
	return result.Outcome, result.err()
}

func decode(reader io.Reader, limit int64, destination any) error {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil || int64(len(data)) > limit {
		return control.ErrInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(destination) != nil || decoder.Decode(new(any)) != io.EOF {
		return control.ErrInvalid
	}
	return nil
}

func (result response) err() error {
	switch result.Code {
	case "":
		return nil
	case "invalid":
		return control.ErrInvalid
	case "unauthorized":
		return control.ErrUnauthorized
	case "missing":
		return control.ErrNotFound
	case "conflict":
		return control.ErrConflict
	case "unavailable":
		return control.ErrUnavailable
	default:
		if result.Outcome.Message != "" {
			return errors.New(result.Outcome.Message)
		}
		return control.ErrUnavailable
	}
}

func reply(outcome control.Outcome, err error) response {
	result := response{Outcome: outcome}
	switch {
	case err == nil:
	case errors.Is(err, control.ErrInvalid):
		result.Code = "invalid"
	case errors.Is(err, control.ErrUnauthorized):
		result.Code = "unauthorized"
	case errors.Is(err, control.ErrNotFound):
		result.Code = "missing"
	case errors.Is(err, control.ErrConflict):
		result.Code = "conflict"
	case errors.Is(err, control.ErrUnavailable), errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded):
		result.Code = "unavailable"
	default:
		result.Code = "failed"
		if result.Outcome.Message == "" {
			result.Outcome.Message = "Host operation failed; check the privileged runtime service."
		}
	}
	return result
}

var (
	stableID = regexp.MustCompile("^[0-9a-f]{32}$")
	dnsLabel = regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")
	filePart = regexp.MustCompile("^[a-zA-Z0-9_-][a-zA-Z0-9._-]{0,79}$")
)

func validDomain(domain string) bool {
	if len(domain) > 253 || !strings.Contains(domain, ".") || net.ParseIP(domain) != nil {
		return false
	}
	for label := range strings.SplitSeq(domain, ".") {
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func validPath(name string) bool {
	if len(name) == 0 || len(name) > 240 || path.Clean(name) != name {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if !filePart.MatchString(part) {
			return false
		}
	}
	return true
}

func (input request) validate() error {
	intent := input.Intent
	if !stableID.MatchString(input.JobID) || !stableID.MatchString(intent.SiteID) || len(intent.Content) > maxContent {
		return control.ErrInvalid
	}
	allowed := control.Intent{SiteID: intent.SiteID, Kind: intent.Kind}
	switch intent.Kind {
	case control.CreateSite:
		if intent.Workload != "static" && intent.Workload != "php" {
			return control.ErrInvalid
		}
		allowed.Workload = intent.Workload
		fallthrough
	case control.ChangeDomain:
		if !validDomain(intent.Domain) {
			return control.ErrInvalid
		}
		allowed.Domain = intent.Domain
	case control.PublishFile:
		if !validPath(intent.Path) {
			return control.ErrInvalid
		}
		allowed.Path, allowed.Content = intent.Path, intent.Content
	case control.RestoreSite:
		if !stableID.MatchString(intent.BackupID) {
			return control.ErrInvalid
		}
		allowed.BackupID = intent.BackupID
	case control.ReadLogs:
		if intent.Path != "" && intent.Path != "access" && intent.Path != "error" {
			return control.ErrInvalid
		}
		allowed.Path = intent.Path
	case control.RemoveSite, control.CheckDNS, control.IssueTLS, control.RenewTLS, control.BackupSite:
	default:
		return control.ErrInvalid
	}
	if intent.Domain != allowed.Domain || intent.Workload != allowed.Workload || intent.Path != allowed.Path ||
		intent.BackupID != allowed.BackupID || len(intent.Content) != len(allowed.Content) {
		return control.ErrInvalid
	}
	return nil
}
