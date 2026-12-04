//go:build preview

package jobs_test

import (
	"testing"

	"github.com/md-riaz/NovaPanel/next/internal/bootstrap"
	"go.laravel.com/laraveltest"
)

func TestPreviewJobs(t *testing.T) {
	client := laraveltest.New(t, bootstrap.Options(true))
	client.Get("/jobs").AssertOK().
		AssertSee("/jobs/job-atlas").
		AssertSee("/jobs/job-studio").
		AssertSee("Succeeded").
		AssertSee("Failed")
	client.Get("/jobs/job-atlas").AssertOK().
		AssertSee("atlas.example").
		AssertSee("Succeeded").
		AssertSee("passed its health check").
		AssertSeeHTML(`href="/sites/atlas"`)
	client.Get("/jobs/job-studio").AssertOK().
		AssertSee("studio.example").
		AssertSee("Failed").
		AssertSee("Next step").
		AssertSee("Check the records at your DNS provider").
		AssertSeeHTML(`href="/sites/studio"`)
	client.Get("/jobs/missing").AssertNotFound()
}
