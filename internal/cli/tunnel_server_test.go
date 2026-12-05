package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
)

// TestResolveServerAddr checks the --server flag and the "server" key fallback in .expose.yml.
func TestResolveServerAddr(t *testing.T) {
	tests := []struct {
		name    string
		config  string // empty means no .expose.yml is written
		flag    string
		want    string
		wantErr bool
	}{
		{"flag wins over config", "server: cfg.example.com:7890\n", "flag.example.com:7890", "flag.example.com:7890", false},
		{"config fallback", "port: 3000\nserver: cfg.example.com:7890\n", "", "cfg.example.com:7890", false},
		{"no config file", "", "", "", false},
		{"config without server", "port: 3000\n", "", "", false},
		{"malformed config", "port:\n  - [\n", "", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			prevDir, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chdir(tmpDir); err != nil {
				t.Fatal(err)
			}
			defer os.Chdir(prevDir)

			if tt.config != "" {
				if err := os.WriteFile(filepath.Join(tmpDir, ".expose.yml"), []byte(tt.config), 0644); err != nil {
					t.Fatal(err)
				}
			}

			cmd := &cobra.Command{}
			cmd.Flags().String("server", "", "")
			if tt.flag != "" {
				if err := cmd.Flags().Set("server", tt.flag); err != nil {
					t.Fatal(err)
				}
			}

			got, err := resolveServerAddr(cmd)
			if (err != nil) != tt.wantErr {
				t.Fatalf("resolveServerAddr() error = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("resolveServerAddr() = %q, want %q", got, tt.want)
			}
		})
	}
}
