package config

import (
	"os"
	"strings"

	"github.com/misty-org/misty-server/internal/platform/serverenv"
)

func Port() string {
	return strings.TrimSpace(os.Getenv("MISTY_PORT"))
}

func Getenv(name string) string {
	return os.Getenv(name)
}

func LookupEnv(name string) (string, bool) {
	return os.LookupEnv(name)
}

func ApplyServerDefaults() error {
	values, err := serverenv.Defaults(os.Getenv)
	if err != nil {
		return err
	}
	for name, value := range values {
		if err := os.Setenv(name, value); err != nil {
			return err
		}
	}
	return nil
}
