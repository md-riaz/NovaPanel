//go:build !linux

package hostruntime

import (
	"context"
	"errors"
)

func Serve(context.Context, Config) error {
	return errors.New("the privileged host runtime requires Linux")
}

func RecoverConfiguration(Config) error { return Serve(context.Background(), Config{}) }
