//go:build preview

package sites_test

import (
	"net/url"
	"regexp"
	"testing"

	"github.com/md-riaz/NovaPanel/next/internal/bootstrap"
	"go.laravel.com/laraveltest"
)

func TestPreviewSiteInventory(t *testing.T) {
	client := laraveltest.New(t, bootstrap.Options(true))
	client.Get(client.Route("sites.index")).AssertOK().
		AssertSee("atlas.example").AssertSee("studio.example").AssertSee("Needs attention")
	client.Get(client.Route("sites.show", "site", "atlas")).AssertOK().
		AssertSee("atlas.example").AssertSee("HTTPS certificate").AssertSee("Succeeded").
		AssertSeeHTML(`href="/jobs/job-atlas"`)
	client.Get(client.Route("sites.show", "site", "studio")).AssertOK().
		AssertSee("Waiting for DNS").AssertSee("Check your DNS records before requesting HTTPS.").AssertSeeHTML(`href="/jobs/job-studio"`)
	client.Get(client.Route("sites.show", "site", "missing")).AssertNotFound()
}

func TestPreviewSiteReview(t *testing.T) {
	client := laraveltest.New(t, bootstrap.Options(true))
	form := client.Get(client.Route("sites.create")).AssertOK().
		AssertSee("Advanced settings").AssertSeeHTML(`method="post" action="/sites/create"`).
		AssertSeeHTML(`hx-post="/sites/create"`)
	token := regexp.MustCompile(`name="_token" value="([^"]+)"`).FindStringSubmatch(form.Body)
	if len(token) != 2 {
		t.Fatal("create form is missing a CSRF token")
	}
	review := client.Route("sites.review")
	input := url.Values{"_token": {token[1]}, "domain": {"Docs.Example"}, "workload": {"php"}, "tls": {"later"}}
	client.Post(review, input).AssertOK().AssertHeader("Vary", "HX-Request").
		AssertSeeHTML(`<html`).AssertSeeHTML(`id="site-review-title"`).AssertSee("docs.example").AssertSee("Set up later")

	hx := client.WithHeader("HX-Request", "true")
	hx.Post(review, input).AssertOK().AssertHeader("Vary", "HX-Request").
		AssertSeeHTML(`id="site-review-title"`).AssertDontSeeHTML(`<html`).AssertSee("docs.example")
	client.Get(client.Route("sites.index")).AssertOK().AssertDontSee("docs.example")
	client.Get("/jobs").AssertOK().AssertDontSee("docs.example")

	input.Set("domain", "https://bad.example/path")
	input.Set("workload", "wordpress")
	input.Set("tls", "unchecked")
	for _, request := range []*laraveltest.Client{client, hx} {
		invalid := request.Post(review, input).AssertHeader("Vary", "HX-Request").
			AssertDontSeeHTML(`id="site-review-title"`).AssertSeeHTML(`value="https://bad.example/path"`).
			AssertSee("Enter a domain such as example.com").AssertSee("Choose Static / HTML or PHP").
			AssertSee("Choose automatic HTTPS or set it up later.")
		if request == hx {
			invalid.AssertOK().AssertDontSeeHTML(`<html`)
		} else {
			invalid.AssertUnprocessable().AssertSeeHTML(`<html`)
		}
	}

	client.Post(review, url.Values{"_token": {token[1]}, "domain": {"files.example"}, "workload": {"static"}}).
		AssertOK().AssertSeeHTML(`id="site-review-title"`).AssertSee("files.example").AssertSee("Automatic")
}
