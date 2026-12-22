package main

import (
	"flag"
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
func loadCLIConfig(searchDir, explicitPath string, explicitSet bool) (goversion.Config, error) {
	if explicitSet {
		if strings.TrimSpace(explicitPath) == "" {
			return goversion.Config{}, nil
		}
		return goversion.LoadConfigFile(explicitPath)
	}
	cfg, _, err := goversion.LoadConfig(searchDir)
	return cfg, err
}
