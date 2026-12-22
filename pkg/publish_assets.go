package goversion

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// hasConfiguredReleaseAssets reports whether any release asset paths, globs, or directory were configured.
func hasConfiguredReleaseAssets(options PublishOptions) bool {
	return len(options.ReleaseAssets) > 0 || strings.TrimSpace(options.ReleaseAssetsDir) != ""
}

// hasGlobMeta reports whether pattern contains filepath.Glob metacharacters.
func hasGlobMeta(pattern string) bool {
	return strings.ContainsAny(pattern, "*?[")
}

// resolvePublishReleaseAssets expands configured asset paths, globs, and directories into a sorted file list.
func resolvePublishReleaseAssets(workDir string, patterns []string, assetsDir string, allowMissing bool) ([]string, []string, error) {
	seenAbs := make(map[string]struct{})
	seenBase := make(map[string]string)
	var assets []string
	var warnings []string

	addAsset := func(path string) error {
		absPath, err := filepath.Abs(path)
		if err != nil {
			return fmt.Errorf("resolve release asset %q: %w", path, err)
		}
		if _, dup := seenAbs[absPath]; dup {
			return nil
		}
		formatted := formatAssetPath(workDir, absPath)
		base := filepath.Base(absPath)
		if prev, exists := seenBase[base]; exists {
			return fmt.Errorf("duplicate release asset filename %q (%q and %q); GitHub Release asset filenames must be unique", base, prev, formatted)
		}
		seenAbs[absPath] = struct{}{}
		seenBase[base] = formatted
		assets = append(assets, formatted)
		return nil
	}

	for _, raw := range patterns {
		pattern := strings.TrimSpace(raw)
		if pattern == "" {
			return nil, nil, errors.New("release asset path must not be empty")
		}
		resolved := pattern
		if !filepath.IsAbs(resolved) {
			resolved = filepath.Join(workDir, resolved)
		}
		matches, err := filepath.Glob(resolved)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid release asset pattern %q: %w", pattern, err)
		}

		isGlob := hasGlobMeta(pattern)
		matchedFiles := 0
		for _, match := range matches {
			info, err := os.Stat(match)
			if err != nil {
				return nil, nil, fmt.Errorf("stat release asset %q: %w", match, err)
			}
			if info.IsDir() {
				if !isGlob {
					return nil, nil, fmt.Errorf("release asset %q is a directory; use -release-assets-dir to upload files from a directory", pattern)
				}
				continue
			}
			if !info.Mode().IsRegular() {
				if !isGlob {
					return nil, nil, fmt.Errorf("release asset %q is not a regular file", pattern)
				}
				continue
			}
			if err := addAsset(match); err != nil {
				return nil, nil, err
			}
			matchedFiles++
		}
		if matchedFiles == 0 {
			if allowMissing {
				warnings = append(warnings, fmt.Sprintf("release asset %q does not match any files yet; ensure matching assets exist before publishing", pattern))
				continue
			}
			return nil, nil, fmt.Errorf("release asset %q matched no regular files", pattern)
		}
	}

	if dir := strings.TrimSpace(assetsDir); dir != "" {
		resolvedDir := dir
		if !filepath.IsAbs(resolvedDir) {
			resolvedDir = filepath.Join(workDir, resolvedDir)
		}
		info, err := os.Stat(resolvedDir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && allowMissing {
				warnings = append(warnings, fmt.Sprintf("release assets directory %q does not exist yet; ensure it is populated before publishing", dir))
			} else {
				return nil, nil, fmt.Errorf("stat release assets directory %q: %w", dir, err)
			}
		} else if !info.IsDir() {
			return nil, nil, fmt.Errorf("release assets directory %q is not a directory", dir)
		} else {
			entries, err := os.ReadDir(resolvedDir)
			if err != nil {
				return nil, nil, fmt.Errorf("read release assets directory %q: %w", dir, err)
			}
			matchedFiles := 0
			for _, entry := range entries {
				fullPath := filepath.Join(resolvedDir, entry.Name())
				entryInfo, err := os.Stat(fullPath)
				if err != nil {
					return nil, nil, fmt.Errorf("stat release asset %q: %w", fullPath, err)
				}
				if entryInfo.IsDir() || !entryInfo.Mode().IsRegular() {
					continue
				}
				if err := addAsset(fullPath); err != nil {
					return nil, nil, err
				}
				matchedFiles++
			}
			if matchedFiles == 0 {
				if allowMissing {
					warnings = append(warnings, fmt.Sprintf("release assets directory %q contains no files yet; ensure it is populated before publishing", dir))
				} else {
					return nil, nil, fmt.Errorf("release assets directory %q contains no regular files", dir)
				}
			}
		}
	}

	slices.Sort(assets)
	return assets, warnings, nil
}

// formatAssetPath formats absPath relative to workDir when it lies within workDir.
func formatAssetPath(workDir, absPath string) string {
	rel, err := filepath.Rel(workDir, absPath)
	if err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return rel
	}
	return absPath
}

// uploadGitHubReleaseAssets uploads resolved release assets to the GitHub Release using gh.
func uploadGitHubReleaseAssets(workDir, repo string, assets []string, meta *PublishMeta, runner publishCommandRunner) error {
	args := make([]string, 0, 7+len(assets))
	args = append(args, "release", "upload", meta.Tag, "--repo", repo, "--clobber", "--")
	args = append(args, assets...)
	output, err := runner.Run(workDir, nil, "gh", args...)
	if err != nil {
		return publishCommandError("upload GitHub release assets", output, err, "gh", args...)
	}
	meta.ReleaseAssets = append([]string(nil), assets...)
	meta.ReleaseAssetsStatus = PublishStepCompleted
	return nil
}
