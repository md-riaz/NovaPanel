package sites_test

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/md-riaz/NovaPanel/next/internal/control"
	"github.com/md-riaz/NovaPanel/next/internal/identity"
	"github.com/md-riaz/NovaPanel/next/internal/sites"
	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
)

const (
	siteID = "11111111111111111111111111111111"
	jobID  = "22222222222222222222222222222222"
)

type store struct {
	intent             control.Intent
	key, actor, filter string
	admitErr           error
}

func (s *store) Admit(ctx context.Context, actor control.Actor, key string, intent control.Intent) (control.Job, error) {
	s.actor, s.key, s.intent = actor.ID, key, intent
	if intent.Kind == control.ReadLogs {
		return s.Job(ctx, jobID)
	}
	return control.Job{ID: jobID, SiteID: siteID, Kind: intent.Kind, Status: "queued", CreatedAt: time.Unix(0, 0).UTC()}, s.admitErr
}

func (*store) Sites(context.Context) ([]control.Site, error) { return nil, nil }
func (*store) Site(_ context.Context, id string) (control.Site, error) {
	if id != siteID {
		return control.Site{}, control.ErrNotFound
	}
	return control.Site{ID: id, Domain: "example.com", Workload: "static", Status: "active", DNS: "unknown", TLS: "none"}, nil
}
func (s *store) Jobs(ctx context.Context, id string) ([]control.Job, error) {
	s.filter = id
	job, err := s.Job(ctx, jobID)
	return []control.Job{job}, err
}
func (*store) Job(_ context.Context, id string) (control.Job, error) {
	if id != jobID {
		return control.Job{}, control.ErrNotFound
	}
	return control.Job{ID: jobID, SiteID: siteID, Kind: control.ReadLogs, Status: "succeeded", Output: "site log", CreatedAt: time.Unix(0, 0).UTC()}, nil
}

func TestNativeAPI(t *testing.T) {
	state := new(store)
	client := laraveltest.New(t, laravel.Options{
		Packages: []laravel.Package{identity.Package{}, sites.Package{Service: &sites.Service{Store: state}}},
		Routes:   laravel.Routes{APIPrefix: "/v1"},
		Drivers:  []db.Driver{sqlite.Driver},
		Configure: func(cfg *config.Config, _ *config.Env) {
			cfg.Database = config.Database{Connection: config.Connection{URL: "sqlite::memory:"}}
		},
	})
	client.Command("migrate --force").AssertSuccessful()
	if _, err := db.Exec(client.Context(), "INSERT INTO identity_owners (id, email, password) VALUES ('owner', 'owner@example.com', 'unused')"); err != nil {
		t.Fatal(err)
	}
	issue := func(scopes string) (string, string) {
		output := client.Command("token:create test " + scopes).AssertSuccessful().Stdout
		fields := strings.Fields(output)
		if len(fields) != 2 {
			t.Fatal("unexpected token command output")
		}
		return fields[0], fields[1]
	}
	_, readToken := issue("sites:read")
	_, writeToken := issue("sites:write")
	actor, token := issue("sites:read,sites:write,jobs:read")
	api := client.WithToken(token)
	write := api.WithHeader("Idempotency-Key", "site:create-1")
	site := "/v1/sites/" + siteID
	job := "/v1/jobs/" + jobID
	client.Get("/v1/sites").AssertUnauthorized().AssertHeaderMissing("Set-Cookie")
	client.Get("/api/v1/sites").AssertNotFound()
	client.WithToken(readToken).Get(job).AssertForbidden()
	client.WithToken(readToken).PostJSON("/v1/sites", nil).AssertForbidden()
	api.Get("/v1/sites").AssertOK().AssertJSON([]control.Site{})
	api.Get(site).AssertOK().AssertJSONPath("id", siteID)
	api.Get("/v1/sites/ABC").AssertStatus(http.StatusUnprocessableEntity)
	api.Get("/v1/sites/" + jobID).AssertNotFound()
	api.Get("/v1/jobs?site_id="+siteID).AssertOK().AssertJSONPath("0.id", jobID).AssertJSONMissingPath("0.output")
	if state.filter != siteID {
		t.Fatalf("expected bound site filter %s, got %s", siteID, state.filter)
	}
	api.Get("/v1/jobs?site_id=bad").AssertStatus(http.StatusBadRequest)
	api.Get(job).AssertOK().AssertJSONPath("output", "site log").AssertHeader("Cache-Control", "no-store")
	writeOnly := client.WithToken(writeToken)
	writeOnly.Get(job).AssertForbidden()
	writeOnly.WithHeader("Idempotency-Key", "logs-replay").Post(site+"/logs", nil).
		AssertStatus(http.StatusAccepted).AssertJSONPath("status", "succeeded").AssertJSONMissingPath("output")
	state.intent = control.Intent{}

	body := map[string]string{"domain": "EXAMPLE.com", "workload": "static"}
	api.PostJSON("/v1/sites", body).AssertStatus(http.StatusUnprocessableEntity)
	write.Post("/v1/sites", url.Values{"domain": {"example.com"}, "workload": {"static"}}).AssertStatus(http.StatusUnsupportedMediaType)
	write.PostJSON("/v1/sites?workload=static", map[string]string{"domain": "example.com"}).AssertStatus(http.StatusUnprocessableEntity)
	write.PostJSON("/v1/sites", map[string]string{"domain": "example/com", "workload": "static"}).AssertStatus(http.StatusUnprocessableEntity)
	if state.intent.Kind != "" {
		t.Fatal("invalid request reached admission")
	}
	write.PostJSON("/v1/sites", body).AssertStatus(http.StatusAccepted).
		AssertHeader("Location", job).AssertHeaderMissing("Set-Cookie").AssertJSONPath("kind", "create_site").AssertJSONPath("site_id", siteID)
	if state.actor != actor || state.key != "site:create-1" || state.intent.Domain != "example.com" || state.intent.SiteID != "" {
		t.Fatalf("unexpected admission: %s %s %+v", state.actor, state.key, state.intent)
	}
	write.PatchJSON(site+"/domain", map[string]string{"domain": "new.example.com"}).AssertStatus(http.StatusAccepted).AssertJSONPath("kind", "change_domain")
	write.PutJSON(site+"/files", map[string]string{"path": "../index.html", "content": ""}).AssertStatus(http.StatusUnprocessableEntity)
	write.PutJSON(site+"/files", map[string]string{"path": "index.html", "content": "YQ==\n"}).AssertStatus(http.StatusUnprocessableEntity)
	write.PutJSON(site+"/files", map[string]string{"path": "index.html"}).AssertStatus(http.StatusUnprocessableEntity)
	write.PutJSON(site+"/files", map[string]string{"path": "index.html", "content": ""}).AssertStatus(http.StatusAccepted)
	if len(state.intent.Content) != 0 {
		t.Fatal("empty content did not publish an empty file")
	}
	content := strings.Repeat("a", 1<<20)
	write.PutJSON(site+"/files", map[string]string{"path": "assets/index.html", "content": base64.StdEncoding.EncodeToString([]byte(content))}).
		AssertStatus(http.StatusAccepted).AssertJSONPath("kind", "publish_file")
	if state.intent.Path != "assets/index.html" || string(state.intent.Content) != content {
		t.Fatal("publish did not bind site-relative path and bytes")
	}
	write.PutJSON(site+"/files", map[string]string{"path": "index.html", "content": base64.StdEncoding.EncodeToString([]byte(content + "a"))}).AssertStatus(http.StatusUnprocessableEntity)
	for path, kind := range map[string]string{"dns/check": "check_dns", "tls/issue": "issue_tls", "tls/renew": "renew_tls", "backups": "backup_site", "logs": "read_logs"} {
		write.Post(site+"/"+path, nil).AssertStatus(http.StatusAccepted).AssertJSONPath("kind", kind)
	}
	write.PostJSON(site+"/restore", map[string]string{"backup_id": jobID}).AssertStatus(http.StatusAccepted).AssertJSONPath("kind", "restore_site")
	if state.intent.BackupID != jobID || state.intent.SiteID != siteID {
		t.Fatal("restore did not bind scoped IDs")
	}
	write.Delete(site).AssertStatus(http.StatusAccepted).AssertJSONPath("kind", "remove_site")
	state.admitErr = control.ErrConflict
	write.PostJSON("/v1/sites", body).AssertStatus(http.StatusConflict)
}

func TestServiceRejectsInvalidAdmission(t *testing.T) {
	state := new(store)
	svc := &sites.Service{Store: state}
	actor := control.Actor{ID: "owner"}
	for _, domain := range []string{"example/com", "example:com", "example_com", "examplecom", "192.0.2.1", "example.com.", "a." + strings.Repeat("b", 64)} {
		if _, err := svc.Create(t.Context(), actor, "valid", domain, "static"); !errors.Is(err, control.ErrInvalid) {
			t.Errorf("domain %q: got %v", domain, err)
		}
	}
	for _, path := range []string{"../index.html", "dir/../index.html", "/index.html", "dir\\index.html", "dir//file", ".hidden", strings.Repeat("a", 81)} {
		if _, err := svc.Publish(t.Context(), actor, "valid", siteID, path, nil); !errors.Is(err, control.ErrInvalid) {
			t.Errorf("path %q: got %v", path, err)
		}
	}
	if _, err := svc.Restore(t.Context(), actor, "valid", siteID, "backup-name"); !errors.Is(err, control.ErrInvalid) {
		t.Errorf("backup ID: got %v", err)
	}
	if _, err := svc.ReadLogs(t.Context(), actor, "bad key", siteID); !errors.Is(err, control.ErrInvalid) {
		t.Errorf("idempotency key: got %v", err)
	}
	if _, err := svc.Remove(t.Context(), control.Actor{}, "valid", siteID); !errors.Is(err, control.ErrUnauthorized) {
		t.Errorf("missing actor: got %v", err)
	}
	if state.intent.Kind != "" {
		t.Fatal("invalid input reached admission")
	}
}
