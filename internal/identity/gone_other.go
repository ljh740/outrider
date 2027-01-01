//go:build !darwin && !linux

package identity

import "errors"

func processGone(int) (bool, error) { return false, errors.New("not supported on this platform") }
