//go:build !darwin

package config

import "os"

func retainProfileFileOwner(*os.File) error { return nil }
