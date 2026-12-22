package main

import (
	"flag"
	"path/filepath"
	"strings"

	goversion "github.com/bcomnes/goversion/v2/pkg"
)

// visitedFlags records the names of flags explicitly provided on the command line.
func visitedFlags(flags *flag.FlagSet) map[string]bool {
	visited := make(map[string]bool)
	flags.Visit(func(f *flag.Flag) {
		visited[f.Name] = true
	})
	return visited
}

// loadCLIConfig loads an explicit config file or discovers an optional repository config file.
func loadCLIConfig(searchDir, explicitPath string, explicitSet bool) (goversion.Config, string, error) {
	if explicitSet {
		if strings.TrimSpace(explicitPath) == "" {
			return goversion.Config{}, "", nil
		}
		absPath, err := filepath.Abs(explicitPath)
		if err != nil {
			return goversion.Config{}, "", err
		}
		cfg, err := goversion.LoadConfigFile(absPath)
		return cfg, absPath, err
	}
	return goversion.LoadConfig(searchDir)
}

// resolveConfigWorkDir resolves a config-provided workDir relative to the config file's project root.
func resolveConfigWorkDir(configPath, workDir string) string {
	if workDir == "" || filepath.IsAbs(workDir) || configPath == "" {
		return workDir
	}
	baseDir := filepath.Dir(configPath)
	if filepath.Base(baseDir) == ".config" {
		baseDir = filepath.Dir(baseDir)
	}
	return filepath.Join(baseDir, workDir)
}

// normalizeRepeatableFlag treats a single empty value (such as -release-asset="")
// as an explicit clear of a repeatable flag slice.
func normalizeRepeatableFlag(values []string) []string {
	if len(values) == 1 && strings.TrimSpace(values[0]) == "" {
		return nil
	}
	return values
}
