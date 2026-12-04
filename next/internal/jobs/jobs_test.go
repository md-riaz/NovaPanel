package jobs_test

import (
	"testing"

	"github.com/md-riaz/NovaPanel/next/internal/bootstrap"
	"go.laravel.com/laraveltest"
)

func TestJobsRequireIdentityOutsidePreview(t *testing.T) {
	client := laraveltest.New(t, bootstrap.Options(false))
	for _, path := range []string{"/jobs", "/jobs/job-atlas"} {
		client.Get(path).AssertUnauthorized().AssertDontSee("atlas.example")
	}
}
