package config

import (
	"os"

	"github.com/misty-org/misty-server/internal/platform/serverenv"
)

const Port = "8080"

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
