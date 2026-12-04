//go:build !preview

package bootstrap

import (
	"testing"

	"go.laravel.com/laraveltest"
)

func TestProductionCannotEnablePreview(t *testing.T) {
	client := laraveltest.New(t, Options(true))
	client.Get("/sites").AssertUnauthorized().AssertDontSee("atlas.example")
	client.Get("/jobs").AssertUnauthorized().AssertDontSee("studio.example")
}
