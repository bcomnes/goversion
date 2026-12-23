package goversion

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/mod/semver"
)

type githubReleaseOptions struct {
	disabled         bool
	stage, finalize  bool
	expectedAssets   []string
	dryRun           bool
	authVerified     bool
	assetsConfigured bool
	assetPatterns    []string
	assetsDir        string
	resolvedAssets   []string
	progress         io.Writer
	onAssetUpload    func(ReleaseAssetUploadProgress)
}

// preflightGitHubReleaseAuth verifies that gh is installed and authenticated for remoteURL.
// It is used to fail early before expensive builds when GitHub release operations are required.
func preflightGitHubReleaseAuth(ctx context.Context, workDir, remoteURL string, runner publishCommandRunner) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := runner.LookPath("gh"); err != nil {
		return errors.New("gh was not found and is required for this release operation; install GitHub CLI and run gh auth login")
	}
	authArgs := []string{"auth", "status"}
	if host := gitRemoteHost(remoteURL); host != "" {
		authArgs = append(authArgs, "--hostname", host)
	}
	authOutput, err := runner.Run(ctx, workDir, nil, "gh", authArgs...)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return publishCommandError("check GitHub authentication", authOutput, err, "gh", authArgs...)
		}
		return publishCommandError("check GitHub authentication (required for this release operation; run gh auth login)", authOutput, err, "gh", authArgs...)
	}
	return nil
}

// publishGitHubRelease plans, creates, or reuses the GitHub Release for meta.Tag
// and handles any configured release asset planning or upload within the GitHub domain.
func publishGitHubRelease(ctx context.Context, workDir, remoteURL string, meta *PublishMeta, runner publishCommandRunner, opts githubReleaseOptions) error {
	if opts.disabled {
		publishProgress(opts.progress, "Skipping GitHub Release")
		meta.ReleaseStatus = PublishStepSkipped
		meta.ReleaseAssetsStatus = PublishStepSkipped
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if opts.dryRun {
		publishProgress(opts.progress, "Checking GitHub Release")
	} else {
		publishProgress(opts.progress, "Creating or reusing GitHub Release")
	}
	if !opts.authVerified {
		if opts.assetsConfigured || opts.stage || opts.finalize {
			if err := preflightGitHubReleaseAuth(ctx, workDir, remoteURL, runner); err != nil {
				return err
			}
		} else {
			if _, err := runner.LookPath("gh"); err != nil {
				meta.ReleaseStatus = PublishStepSkipped
				meta.ReleaseAssetsStatus = PublishStepSkipped
				meta.Warnings = append(meta.Warnings, "GitHub release skipped because gh was not found; install GitHub CLI and run gh auth login before publishing the release")
				return nil
			}

			authArgs := []string{"auth", "status"}
			if host := gitRemoteHost(remoteURL); host != "" {
				authArgs = append(authArgs, "--hostname", host)
			}
			authOutput, err := runner.Run(ctx, workDir, nil, "gh", authArgs...)
			if err != nil {
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					return publishCommandError("check GitHub authentication", authOutput, err, "gh", authArgs...)
				}
				meta.ReleaseStatus = PublishStepSkipped
				meta.ReleaseAssetsStatus = PublishStepSkipped
				warning := "GitHub release skipped because gh authentication failed; run gh auth login and retry"
				if detail := strings.TrimSpace(string(authOutput)); detail != "" {
					warning += ": " + detail
				}
				meta.Warnings = append(meta.Warnings, warning)
				return nil
			}
		}
	}

	repoArgs := []string{"repo", "view", remoteURL, "--json", "nameWithOwner", "--jq", ".nameWithOwner"}
	repoOutput, err := runner.RunStdout(ctx, workDir, nil, "gh", repoArgs...)
	if err != nil {
		return publishCommandError("resolve GitHub repository for remote", repoOutput, err, "gh", repoArgs...)
	}
	repo := strings.TrimSpace(string(repoOutput))
	if repo == "" {
		return errors.New("gh repo view returned an empty repository name")
	}
	if host := gitRemoteHost(remoteURL); host != "" {
		repo = host + "/" + repo
	}

	viewArgs := []string{"release", "view", meta.Tag, "--repo", repo, "--json", "url,isDraft,isImmutable,assets"}
	viewOutput, viewErr := runner.RunStdout(ctx, workDir, nil, "gh", viewArgs...)
	if viewErr == nil {
		return reuseGitHubRelease(ctx, workDir, repo, meta, runner, opts, viewOutput)
	}
	if !githubReleaseNotFound(viewOutput) {
		return publishCommandError("inspect GitHub release", viewOutput, viewErr, "gh", viewArgs...)
	}
	if opts.finalize {
		return fmt.Errorf("cannot finalize %s: no GitHub release exists; stage it first", meta.Tag)
	}
	if opts.dryRun {
		meta.ReleaseStatus = PublishStepPlanned
		return finalizeGitHubReleaseAssets(ctx, workDir, repo, meta, runner, opts)
	}

	createArgs := []string{"release", "create", meta.Tag, "--verify-tag", "--generate-notes", "--title", meta.Tag, "--repo", repo, "--draft"}
	if semver.Prerelease(meta.Version) != "" {
		createArgs = append(createArgs, "--prerelease")
	}
	createOutput, err := runner.RunStdout(ctx, workDir, nil, "gh", createArgs...)
	if err == nil {
		if err := recordReleaseURL(meta, createOutput); err != nil {
			return err
		}
		if err := finishGitHubDraft(ctx, workDir, repo, meta, runner, opts); err != nil {
			return err
		}
		meta.ReleaseStatus = PublishStepCompleted
		return nil
	}
	if strings.Contains(strings.ToLower(string(createOutput)), "already exists") {
		viewOutput, viewErr = runner.RunStdout(ctx, workDir, nil, "gh", viewArgs...)
		if viewErr == nil {
			return reuseGitHubRelease(ctx, workDir, repo, meta, runner, opts, viewOutput)
		}
	}
	return publishCommandError("create GitHub release", createOutput, err, "gh", createArgs...)
}

type githubReleaseAsset struct {
	Name, Digest, State string
}

// reuseGitHubRelease resumes drafts and handles already published releases without unlocking them.
func reuseGitHubRelease(ctx context.Context, workDir, repo string, meta *PublishMeta, runner publishCommandRunner, opts githubReleaseOptions, output []byte) error {
	var release struct {
		URL                  string
		IsDraft, IsImmutable bool
		Assets               []githubReleaseAsset
	}
	if err := json.Unmarshal(output, &release); err != nil {
		return fmt.Errorf("decode GitHub release: %w", err)
	}
	if err := recordReleaseURL(meta, []byte(release.URL)); err != nil {
		return err
	}
	if opts.stage && !release.IsDraft {
		return fmt.Errorf("cannot stage %s: the GitHub release is already published", meta.Tag)
	}
	if opts.finalize {
		uploaded := make(map[string]bool, len(release.Assets))
		for _, asset := range release.Assets {
			if asset.State == "uploaded" {
				uploaded[asset.Name] = true
			}
		}
		for _, name := range opts.expectedAssets {
			if !uploaded[name] {
				return fmt.Errorf("cannot finalize %s: expected asset %q is not uploaded", meta.Tag, name)
			}
		}
		meta.ReleaseAssetsStatus = PublishStepSkipped
		meta.ReleaseStatus = PublishStepReused
		if release.IsDraft {
			if opts.dryRun {
				meta.ReleaseStatus = PublishStepPlanned
				return nil
			}
			if err := publishGitHubDraft(ctx, workDir, repo, meta, runner, opts.progress); err != nil {
				meta.ReleaseStatus = PublishStepPending
				return err
			}
			meta.ReleaseStatus = PublishStepCompleted
		}
		return nil
	}
	if release.IsDraft && !opts.stage {
		if opts.dryRun {
			meta.ReleaseStatus = PublishStepPlanned
			return finalizeGitHubReleaseAssets(ctx, workDir, repo, meta, runner, opts)
		}
		if err := finishGitHubDraft(ctx, workDir, repo, meta, runner, opts); err != nil {
			return err
		}
		meta.ReleaseStatus = PublishStepCompleted
		return nil
	}
	if release.IsImmutable && !release.IsDraft && opts.assetsConfigured {
		assets := opts.resolvedAssets
		if opts.dryRun {
			var warnings []string
			var err error
			assets, warnings, err = resolvePublishReleaseAssets(workDir, opts.assetPatterns, opts.assetsDir, true)
			if err != nil {
				return err
			}
			meta.Warnings = append(meta.Warnings, warnings...)
		}
		if err := verifyImmutableReleaseAssets(ctx, workDir, release.Assets, assets); err != nil {
			return fmt.Errorf("immutable GitHub release %s cannot be updated: %w", meta.Tag, err)
		}
		meta.ReleaseAssets = append([]string(nil), assets...)
		meta.ReleaseAssetsStatus = PublishStepReused
	} else if err := finalizeGitHubReleaseAssets(ctx, workDir, repo, meta, runner, opts); err != nil {
		return err
	}
	meta.ReleaseStatus = PublishStepReused
	return nil
}

// finishGitHubDraft publishes a draft only after its assets are uploaded.
func finishGitHubDraft(ctx context.Context, workDir, repo string, meta *PublishMeta, runner publishCommandRunner, opts githubReleaseOptions) error {
	if err := finalizeGitHubReleaseAssets(ctx, workDir, repo, meta, runner, opts); err != nil {
		return err
	}
	if opts.stage {
		return nil
	}
	return publishGitHubDraft(ctx, workDir, repo, meta, runner, opts.progress)
}

// publishGitHubDraft changes only the GitHub release publication state.
func publishGitHubDraft(ctx context.Context, workDir, repo string, meta *PublishMeta, runner publishCommandRunner, progress io.Writer) error {
	publishProgress(progress, "Publishing GitHub Release draft")
	args := []string{"release", "edit", meta.Tag, "--repo", repo, "--draft=false", "--verify-tag"}
	output, err := runner.RunStdout(ctx, workDir, nil, "gh", args...)
	if err != nil {
		return publishCommandError("publish GitHub release draft", output, err, "gh", args...)
	}
	return recordReleaseURL(meta, output)
}

// verifyImmutableReleaseAssets checks that an immutable release already contains the requested files.
func verifyImmutableReleaseAssets(ctx context.Context, workDir string, remote []githubReleaseAsset, local []string) error {
	digests := make(map[string]string, len(remote))
	for _, asset := range remote {
		if asset.State == "uploaded" {
			digests[asset.Name] = asset.Digest
		}
	}
	for _, path := range local {
		name := filepath.Base(path)
		digest := digests[name]
		if digest == "" {
			return fmt.Errorf("asset %q is missing or has no published digest", name)
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(workDir, path)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		hash := sha256.New()
		_, err = io.Copy(hash, file)
		file.Close()
		if err != nil {
			return err
		}
		if digest != fmt.Sprintf("sha256:%x", hash.Sum(nil)) {
			return fmt.Errorf("asset %q does not match the published digest", name)
		}
	}
	return nil
}

// finalizeGitHubReleaseAssets plans or uploads configured assets for an active GitHub Release.
func finalizeGitHubReleaseAssets(ctx context.Context, workDir, repo string, meta *PublishMeta, runner publishCommandRunner, opts githubReleaseOptions) error {
	if !opts.assetsConfigured {
		meta.ReleaseAssetsStatus = PublishStepSkipped
		return nil
	}
	if opts.dryRun {
		assets, warnings, err := resolvePublishReleaseAssets(workDir, opts.assetPatterns, opts.assetsDir, true)
		if err != nil {
			return err
		}
		meta.ReleaseAssets = assets
		meta.Warnings = append(meta.Warnings, warnings...)
		meta.ReleaseAssetsStatus = PublishStepPlanned
		return nil
	}
	if opts.onAssetUpload == nil {
		publishProgress(opts.progress, "Uploading GitHub Release assets")
		return uploadGitHubReleaseAssets(ctx, workDir, repo, opts.resolvedAssets, meta, runner)
	}

	event := ReleaseAssetUploadProgress{AssetCount: len(opts.resolvedAssets)}
	opts.onAssetUpload(event)
	event.Err = uploadGitHubReleaseAssets(ctx, workDir, repo, opts.resolvedAssets, meta, runner)
	event.Done = true
	opts.onAssetUpload(event)
	return event.Err
}

// uploadGitHubReleaseAssets uploads resolved release assets to the GitHub Release using gh.
func uploadGitHubReleaseAssets(ctx context.Context, workDir, repo string, assets []string, meta *PublishMeta, runner publishCommandRunner) error {
	args := make([]string, 0, 7+len(assets))
	args = append(args, "release", "upload", meta.Tag, "--repo", repo, "--clobber", "--")
	args = append(args, assets...)
	output, err := runner.Run(ctx, workDir, nil, "gh", args...)
	if err != nil {
		return publishCommandError("upload GitHub release assets", output, err, "gh", args...)
	}
	meta.ReleaseAssets = append([]string(nil), assets...)
	meta.ReleaseAssetsStatus = PublishStepCompleted
	return nil
}

// recordReleaseURL stores and validates a URL returned by a gh release command.
func recordReleaseURL(meta *PublishMeta, output []byte) error {
	releaseURL := strings.TrimSpace(string(output))
	if releaseURL == "" {
		return errors.New("gh release command returned an empty release URL")
	}
	meta.ReleaseURL = releaseURL
	return nil
}

// githubReleaseNotFound recognizes gh output indicating that a release is absent.
func githubReleaseNotFound(output []byte) bool {
	detail := strings.ToLower(string(output))
	return strings.Contains(detail, "release not found") || strings.Contains(detail, "http 404")
}

// gitRemoteHost extracts the host from URL-style and SCP-style Git remotes.
func gitRemoteHost(remote string) string {
	if parsed, err := url.Parse(remote); err == nil && parsed.Hostname() != "" {
		return parsed.Hostname()
	}
	left, _, found := strings.Cut(remote, ":")
	if !found {
		return ""
	}
	if _, host, found := strings.Cut(left, "@"); found {
		return host
	}
	return left
}
