package goversion

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var configFileNames = []string{
	filepath.Join(".config", "goversion.json"),
	"goversion.json",
	".goversion.json",
}

// Config defines optional repository-level defaults loaded from a goversion config file.
//
// WorkDir is resolved relative to the config file's project directory (the parent of .config/ when placed in .config/).
// All other relative paths in Config are resolved relative to the effective working directory,
// matching explicit CLI flag behavior.
type Config struct {
	// WorkDir is the default Go module working directory shared by versioning and publishing.
	WorkDir string `json:"workDir,omitempty"`
	// VersionFile is the default path to the Go file containing Version, shared by versioning and publishing.
	VersionFile string `json:"versionFile,omitempty"`
	// Files lists additional files staged and committed during version bumps.
	Files []string `json:"files,omitempty"`
	// BumpFiles lists additional files whose first semantic version is bumped.
	BumpFiles []string `json:"bumpFiles,omitempty"`
	// PostBump is the default post-bump script executed before committing.
	PostBump string `json:"postBump,omitempty"`
	// SkipDocs disables automatic major-version documentation updates by default when true.
	SkipDocs *bool `json:"skipDocs,omitempty"`
	// Publish configures defaults for publishing releases.
	Publish PublishConfig `json:"publish,omitempty"`
}

// PublishConfig defines optional repository-level defaults specific to publishing a release.
type PublishConfig struct {
	// Remote is the default Git remote to publish to.
	Remote string `json:"remote,omitempty"`
	// Proxy is the default Go module proxy to seed.
	Proxy string `json:"proxy,omitempty"`
	// Timeout is the default per-command timeout as a Go duration string such as "2m" or "-1s".
	Timeout string `json:"timeout,omitempty"`
	// NoProxy disables Go module proxy seeding by default when true.
	NoProxy *bool `json:"noProxy,omitempty"`
	// NoRelease disables GitHub Release creation and asset uploads by default when true.
	NoRelease *bool `json:"noRelease,omitempty"`
	// MajorBranch publishes the moving vN branch by default when true for v1 and later.
	MajorBranch *bool `json:"majorBranch,omitempty"`
	// PrePublish is the default shell command run after preflight validation and before pushing Git refs.
	PrePublish string `json:"prePublish,omitempty"`
	// PostPublish is the default shell command run after publishing completes.
	PostPublish string `json:"postPublish,omitempty"`
	// ReleaseAssets lists default asset paths or glob patterns uploaded to the GitHub Release.
	ReleaseAssets []string `json:"releaseAssets,omitempty"`
	// ReleaseAssetsDir is the default directory of regular files uploaded to the GitHub Release.
	ReleaseAssetsDir string `json:"releaseAssetsDir,omitempty"`
}

// LoadConfig discovers and loads an optional repository config file starting from dir.
//
// It searches dir and any parent directories up to the enclosing Git repository or Go module root,
// checking .config/goversion.json ahead of goversion.json and .goversion.json in each directory.
// When no config file exists, LoadConfig returns a zero Config, an empty path, and a nil error.
func LoadConfig(dir string) (Config, string, error) {
	path, err := findConfigFile(dir)
	if err != nil {
		return Config{}, "", err
	}
	if path == "" {
		return Config{}, "", nil
	}
	cfg, err := LoadConfigFile(path)
	if err != nil {
		return Config{}, path, err
	}
	return cfg, path, nil
}

// LoadConfigFile reads and parses a goversion JSON config file at path.
func LoadConfigFile(path string) (Config, error) {
	var cfg Config
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("read config %q: %w", path, err)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return cfg, fmt.Errorf("parse config %q: file is empty", path)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &object); err != nil {
		return cfg, fmt.Errorf("parse config %q: %w", path, err)
	}
	if object == nil {
		return cfg, fmt.Errorf("parse config %q: expected a JSON object", path)
	}
	if err := json.Unmarshal(trimmed, &cfg); err != nil {
		return cfg, fmt.Errorf("parse config %q: %w", path, err)
	}
	if strings.TrimSpace(cfg.Publish.Timeout) != "" {
		if _, err := time.ParseDuration(cfg.Publish.Timeout); err != nil {
			return cfg, fmt.Errorf("invalid publish.timeout %q in %q: %w", cfg.Publish.Timeout, path, err)
		}
	}
	return cfg, nil
}

// findConfigFile locates the highest-priority config file from startDir up to the repository boundary.
func findConfigFile(startDir string) (string, error) {
	if startDir == "" {
		startDir = "."
	}
	absStart, err := filepath.Abs(startDir)
	if err != nil {
		return "", fmt.Errorf("resolve config search directory %q: %w", startDir, err)
	}
	stopDir := configSearchStopDir(absStart)
	current := absStart
	for {
		for _, candidateName := range configFileNames {
			candidate := filepath.Join(current, candidateName)
			_, err := os.Stat(candidate)
			if err == nil {
				return candidate, nil
			}
			if !errors.Is(err, os.ErrNotExist) {
				return "", fmt.Errorf("stat config %q: %w", candidate, err)
			}
		}
		if current == stopDir {
			break
		}
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}
	return "", nil
}

// configSearchStopDir returns the outermost directory within the current repository or module to search.
func configSearchStopDir(startDir string) string {
	current := startDir
	goModDir := ""
	for {
		if pathExists(filepath.Join(current, ".git")) {
			return current
		}
		if goModDir == "" && pathExists(filepath.Join(current, "go.mod")) {
			goModDir = current
		}
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}
	if goModDir != "" {
		return goModDir
	}
	return startDir
}

// pathExists reports whether path exists on disk.
func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
