package sites_test

import (
	"net/url"
	"testing"

	"github.com/md-riaz/NovaPanel/next/internal/sites"
	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"
)

func TestProductionRequiresIdentity(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{Packages: []laravel.Package{sites.Package{}}})
	client.Get(client.Route("sites.index")).AssertUnauthorized()
	client.Get(client.Route("sites.create")).AssertUnauthorized()
	client.Get(client.Route("sites.show", "site", "atlas")).AssertUnauthorized()
	client.Post(client.Route("sites.review"), url.Values{
		"domain": {"example.com"}, "workload": {"static"},
	}).AssertUnauthorized()
}
