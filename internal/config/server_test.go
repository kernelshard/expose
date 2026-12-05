package config

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLoad_Server checks that the optional "server" key is read from the config file.
func TestLoad_Server(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{"server set", "port: 3000\nserver: tunnel.example.com:7890\n", "tunnel.example.com:7890"},
		{"server absent", "port: 3000\n", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), DefaultConfigFile)
			if err := os.WriteFile(path, []byte(tt.content), 0644); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if cfg.Server != tt.want {
				t.Errorf("Server = %q, want %q", cfg.Server, tt.want)
			}
		})
	}
}
