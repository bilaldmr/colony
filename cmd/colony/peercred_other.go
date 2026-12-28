//go:build !linux && !darwin

package main

import "errors"

func sockUID(int) (int, error) { return 0, errors.New("colony agent runs on Linux only") }
