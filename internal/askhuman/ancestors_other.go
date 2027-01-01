//go:build !darwin

package askhuman

func LiveAncestors(run Runner) func() map[int]bool { return PsAncestors(run) }
