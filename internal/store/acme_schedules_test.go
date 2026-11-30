package store

import (
	"context"
	"encoding/json"
	"testing"
)

func TestPrepareACMESchedulesPreservesWildcard(t *testing.T) {
	ctx := context.Background()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.CreateSite(ctx, Site{ID: "s", Name: "demo", Type: "static", Docroot: "/srv/sites/demo/public"}, Domain{ID: "p", FQDN: "example.test"}); err != nil {
		t.Fatal(err)
	}
	_, err = s.db.ExecContext(ctx, `UPDATE sites SET status='active',cert_source='letsencrypt',ssl_auto=1 WHERE id='s'; UPDATE domains SET cert_state='issued',cert_not_after=1 WHERE id='p'; INSERT INTO settings(key,value_json) VALUES('tls:wildcard:s','true')`)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.PrepareACMESchedules(ctx, 100); err != nil {
		t.Fatal(err)
	}
	schedules, err := s.ListSchedules(ctx)
	if err != nil || len(schedules) != 1 {
		t.Fatalf("schedules=%+v err=%v", schedules, err)
	}
	var args struct {
		Wildcard bool `json:"wildcard"`
	}
	if err = json.Unmarshal(schedules[0].Args, &args); err != nil || !args.Wildcard {
		t.Fatalf("args=%s err=%v", schedules[0].Args, err)
	}
}
