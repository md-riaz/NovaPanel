// Package control defines the application data shared by Sites, Jobs and the host worker.
package control

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"
)

type Actor struct {
	ID string
}

type Kind string

const (
	CreateSite   Kind = "create_site"
	ChangeDomain Kind = "change_domain"
	PublishFile  Kind = "publish_file"
	RemoveSite   Kind = "remove_site"
	CheckDNS     Kind = "check_dns"
	IssueTLS     Kind = "issue_tls"
	RenewTLS     Kind = "renew_tls"
	BackupSite   Kind = "backup_site"
	RestoreSite  Kind = "restore_site"
	ReadLogs     Kind = "read_logs"
)

type Site struct {
	ID          string `json:"id"`
	Domain      string `json:"domain"`
	Workload    string `json:"workload"`
	Status      string `json:"status"`
	DNS         string `json:"dns"`
	TLS         string `json:"tls"`
	LatestJobID string `json:"latest_job_id,omitempty"`
}

type Intent struct {
	Kind     Kind   `json:"kind"`
	SiteID   string `json:"site_id"`
	Domain   string `json:"domain,omitempty"`
	Workload string `json:"workload,omitempty"`
	Path     string `json:"path,omitempty"`
	Content  []byte `json:"content,omitempty"`
	BackupID string `json:"backup_id,omitempty"`
}

type Job struct {
	ID        string    `json:"id"`
	SiteID    string    `json:"site_id"`
	Kind      Kind      `json:"kind"`
	Status    string    `json:"status"`
	Message   string    `json:"message,omitempty"`
	Output    string    `json:"output,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type Outcome struct {
	Output  string `json:"output,omitempty"`
	DNS     string `json:"dns,omitempty"`
	TLS     string `json:"tls,omitempty"`
	Message string `json:"message,omitempty"`
}

type Store interface {
	Admit(context.Context, Actor, string, Intent) (Job, error)
	Sites(context.Context) ([]Site, error)
	Site(context.Context, string) (Site, error)
	Jobs(context.Context, string) ([]Job, error)
	Job(context.Context, string) (Job, error)
}

type Executor interface {
	Apply(context.Context, string, Intent) (Outcome, error)
}

var (
	ErrNotFound     = errors.New("resource not found")
	ErrConflict     = errors.New("conflicting request or resource")
	ErrInvalid      = errors.New("invalid request")
	ErrUnauthorized = errors.New("identity required")
	ErrUnavailable  = errors.New("executor unavailable")
)

func NewID() string {
	var value [16]byte
	rand.Read(value[:])
	return hex.EncodeToString(value[:])
}
