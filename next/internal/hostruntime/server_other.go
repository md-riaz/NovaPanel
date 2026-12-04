//go:build !linux

package hostruntime

import (
	"context"
	"errors"
)

func Serve(context.Context, Config) error {
	return errors.New("the privileged host runtime requires Linux")
}
