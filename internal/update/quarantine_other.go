//go:build !darwin

package update

func clearQuarantine(string) error { return nil }
