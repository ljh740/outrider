//go:build !darwin && !linux

package proc

import "errors"

var errUnsupported = errors.New("not supported on this platform")

func Get(int) (Info, bool)  { return Info{}, false }
func List() ([]Info, error) { return nil, errUnsupported }
func Args(int) []string     { return nil }
func Boot() (string, error) { return "", errUnsupported }
