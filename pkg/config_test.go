package goversion

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLoadConfigPriority(t *testing.T) {
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, ".goversion.json"), `{"versionFile":"dot.go"}`)
	mustWriteFile(t, filepath.Join(dir, "goversion.json"), `{"versionFile":"root.go"}`)
	mustWriteFile(t, filepath.Join(dir, ".config", "goversion.json"), `{"versionFile":"dotconfig.go"}`)

	cfg, path, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig returned error: %v", err)
	}
	if want := filepath.Join(dir, ".config", "goversion.json"); path != want {
		t.Fatalf("got config path %q, want %q", path, want)
	}
	if cfg.VersionFile != "dotconfig.go" {
		t.Fatalf("got versionFile %q, want %q", cfg.VersionFile, "dotconfig.go")
	}

	if err := os.Remove(filepath.Join(dir, ".config", "goversion.json")); err != nil {
		t.Fatal(err)
	}
	cfg, path, err = LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig fallback returned error: %v", err)
	}
	if want := filepath.Join(dir, "goversion.json"); path != want || cfg.VersionFile != "root.go" {
		t.Fatalf("expected root goversion.json, got path=%q versionFile=%q", path, cfg.VersionFile)
	}

	if err := os.Remove(filepath.Join(dir, "goversion.json")); err != nil {
		t.Fatal(err)
	}
	cfg, path, err = LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig second fallback returned error: %v", err)
	}
	if want := filepath.Join(dir, ".goversion.json"); path != want || cfg.VersionFile != "dot.go" {
		t.Fatalf("expected .goversion.json, got path=%q versionFile=%q", path, cfg.VersionFile)
	}
}

func TestLoadConfigStopsAtGitRoot(t *testing.T) {
	outer := t.TempDir()
	mustWriteFile(t, filepath.Join(outer, ".config", "goversion.json"), `{"versionFile":"outer.go"}`)

	repo := filepath.Join(outer, "repo")
	sub := filepath.Join(repo, "cmd", "tool")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	cfg, path, err := LoadConfig(sub)
	if err != nil {
		t.Fatalf("LoadConfig returned error: %v", err)
	}
	if path != "" || cfg.VersionFile != "" {
		t.Fatalf("LoadConfig escaped git root: path=%q cfg=%+v", path, cfg)
	}

	repoCfg := filepath.Join(repo, ".config", "goversion.json")
	mustWriteFile(t, repoCfg, `{"versionFile":"internal/version.go"}`)
	cfg, path, err = LoadConfig(sub)
	if err != nil {
		t.Fatalf("LoadConfig from subdir returned error: %v", err)
	}
	if path != repoCfg || cfg.VersionFile != "internal/version.go" {
		t.Fatalf("got path=%q cfg=%+v, want %q", path, cfg, repoCfg)
	}
}

func TestLoadConfigFileAllFieldsAndUnknownKeys(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, ".config", "goversion.json")
	mustWriteFile(t, cfgPath, `{
		"$schema": "https://example.com/goversion.schema.json",
		"workDir": "tools/widget",
		"versionFile": "internal/version.go",
		"files": ["CHANGELOG.md", "docs/version.md"],
		"bumpFiles": ["docs/version.txt"],
		"postBump": "./scripts/post-bump.sh",
		"skipDocs": true,
		"publish": {
			"workDir": ".",
			"versionFile": "cmd/version.go",
			"remote": "upstream",
			"proxy": "https://proxy.example.com",
			"timeout": "5m",
			"noProxy": true,
			"noRelease": false,
			"majorBranch": true,
			"prePublish": "go test ./...",
			"postPublish": "./scripts/notify.sh",
			"releaseAssets": ["dist/*.tar.gz", "dist/SHA256SUMS.txt"],
			"releaseAssetsDir": "dist"
		}
	}`)

	cfg, err := LoadConfigFile(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfigFile returned error: %v", err)
	}
	if cfg.WorkDir != "tools/widget" || cfg.VersionFile != "internal/version.go" || cfg.PostBump != "./scripts/post-bump.sh" {
		t.Fatalf("unexpected top-level config: %+v", cfg)
	}
	if cfg.SkipDocs == nil || !*cfg.SkipDocs {
		t.Fatalf("expected skipDocs=true, got %v", cfg.SkipDocs)
	}
	if !reflect.DeepEqual(cfg.Files, []string{"CHANGELOG.md", "docs/version.md"}) {
		t.Fatalf("unexpected files: %v", cfg.Files)
	}
	if !reflect.DeepEqual(cfg.BumpFiles, []string{"docs/version.txt"}) {
		t.Fatalf("unexpected bumpFiles: %v", cfg.BumpFiles)
	}
	if cfg.Publish.WorkDir != "." || cfg.Publish.VersionFile != "cmd/version.go" || cfg.Publish.Remote != "upstream" || cfg.Publish.Proxy != "https://proxy.example.com" {
		t.Fatalf("unexpected publish config: %+v", cfg.Publish)
	}
	if cfg.Publish.Timeout != "5m" || cfg.Publish.PrePublish != "go test ./..." || cfg.Publish.PostPublish != "./scripts/notify.sh" || cfg.Publish.ReleaseAssetsDir != "dist" {
		t.Fatalf("unexpected publish hook/asset config: %+v", cfg.Publish)
	}
	if cfg.Publish.NoProxy == nil || !*cfg.Publish.NoProxy {
		t.Fatalf("expected publish.noProxy=true, got %v", cfg.Publish.NoProxy)
	}
	if cfg.Publish.NoRelease == nil || *cfg.Publish.NoRelease {
		t.Fatalf("expected publish.noRelease=false, got %v", cfg.Publish.NoRelease)
	}
	if cfg.Publish.MajorBranch == nil || !*cfg.Publish.MajorBranch {
		t.Fatalf("expected publish.majorBranch=true, got %v", cfg.Publish.MajorBranch)
	}
	if !reflect.DeepEqual(cfg.Publish.ReleaseAssets, []string{"dist/*.tar.gz", "dist/SHA256SUMS.txt"}) {
		t.Fatalf("unexpected publish.releaseAssets: %v", cfg.Publish.ReleaseAssets)
	}
}

func TestLoadConfigFileErrors(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{name: "empty file", content: "   ", wantErr: "file is empty"},
		{name: "json null", content: "null", wantErr: "expected a JSON object"},
		{name: "json array", content: "[]", wantErr: "parse config"},
		{name: "invalid json", content: "{bad", wantErr: "parse config"},
		{name: "invalid timeout", content: `{"publish":{"timeout":"notaduration"}}`, wantErr: "invalid publish.timeout"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(dir, strings.ReplaceAll(test.name, " ", "_")+".json")
			mustWriteFile(t, path, test.content)
			_, err := LoadConfigFile(path)
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("expected error containing %q, got %v", test.wantErr, err)
			}
		})
	}

	if _, err := LoadConfigFile(filepath.Join(dir, "missing.json")); err == nil || !strings.Contains(err.Error(), "read config") {
		t.Fatalf("expected missing file error, got %v", err)
	}
}

func mustWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
