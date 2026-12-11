//go:build !linux && !darwin

package engine

import "errors"

func freeBytes(string) (uint64, error) { return 0, errors.New("statfs: unsupported platform") }
