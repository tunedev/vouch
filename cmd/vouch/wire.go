package main

import (
	"os"

	"github.com/tunedev/vouch/internal/config"
)

func loadConfig() (config.Config, error) {
	home, err := config.Home(os.Getenv)
	if err != nil {
		return config.Config{}, err
	}
	return config.Load(home, os.Getenv)
}
