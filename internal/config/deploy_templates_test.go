package config

import (
	"strings"
	"testing"

	"github.com/joho/godotenv"
)

// The first install follows docs/deployment.md with these templates, so each
// must load in production once its placeholder passwords are replaced.
func TestLoadFromEnv_DeployTemplatesLoadInProduction(t *testing.T) {
	for _, name := range []string{"production.env.example", "migrate.env.example"} {
		t.Run(name, func(t *testing.T) {
			env, err := godotenv.Read("../../deploy/env/" + name)
			if err != nil {
				t.Fatal(err)
			}
			for key, value := range env {
				if i := strings.Index(value, "CHANGE_ME"); i >= 0 {
					rest := strings.TrimLeft(value[i:], "ABCDEFGHIJKLMNOPQRSTUVWXYZ_")
					env[key] = value[:i] + "Kx7!mQ2vRt9pLw" + rest
				}
			}
			cfg, err := LoadFromEnv(func(k string) string { return env[k] })
			if err != nil {
				t.Fatalf("template does not load: %v", err)
			}
			if !cfg.IsProduction() {
				t.Fatal("template is not a production config")
			}
		})
	}
}
