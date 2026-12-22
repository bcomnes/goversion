package goversion

import (
	"context"
	"errors"
	"io"
	"net/url"
	"strings"

	"golang.org/x/mod/semver"
)

type githubReleaseOptions struct {
	disabled         bool
	dryRun           bool
	authVerified     bool
	assetsConfigured bool
	assetPatterns    []string
	assetsDir        string
	resolvedAssets   []string
	progress         io.Writer
}

// preflightGitHubReleaseAuth verifies that gh is installed and authenticated for remoteURL.
// It is used to fail early before running expensive pre-publish builds when release assets are configured.
func preflightGitHubReleaseAuth(ctx context.Context, workDir, remoteURL string, runner publishCommandRunner) error {
	if _, err := runner.LookPath("gh"); err != nil {
		return errors.New("release assets are configured, but gh was not found; install GitHub CLI and run gh auth login, or disable GitHub Release creation to skip asset uploads")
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
		return publishCommandError("check GitHub authentication (required when release assets are configured; run gh auth login or disable GitHub Release creation)", authOutput, err, "gh", authArgs...)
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
	if opts.dryRun {
		publishProgress(opts.progress, "Checking GitHub Release")
	} else {
		publishProgress(opts.progress, "Creating or reusing GitHub Release")
	}
	if !opts.authVerified {
		if _, err := runner.LookPath("gh"); err != nil {
			if opts.assetsConfigured {
				return errors.New("release assets are configured, but gh was not found; install GitHub CLI and run gh auth login, or disable GitHub Release creation to skip asset uploads")
			}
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
			if opts.assetsConfigured {
				return publishCommandError("check GitHub authentication (required when release assets are configured; run gh auth login or disable GitHub Release creation)", authOutput, err, "gh", authArgs...)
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

	repoArgs := []string{"repo", "view", remoteURL, "--json", "nameWithOwner", "--jq", ".nameWithOwner"}
	repoOutput, err := runner.Run(ctx, workDir, nil, "gh", repoArgs...)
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

	viewArgs := []string{"release", "view", meta.Tag, "--repo", repo, "--json", "url", "--jq", ".url"}
	viewOutput, viewErr := runner.Run(ctx, workDir, nil, "gh", viewArgs...)
	if viewErr == nil {
		meta.ReleaseStatus = PublishStepReused
		if err := recordReleaseURL(meta, viewOutput); err != nil {
			return err
		}
		return finalizeGitHubReleaseAssets(ctx, workDir, repo, meta, runner, opts)
	}
	if !githubReleaseNotFound(viewOutput) {
		return publishCommandError("inspect GitHub release", viewOutput, viewErr, "gh", viewArgs...)
	}
	if opts.dryRun {
		meta.ReleaseStatus = PublishStepPlanned
		return finalizeGitHubReleaseAssets(ctx, workDir, repo, meta, runner, opts)
	}

	createArgs := []string{"release", "create", meta.Tag, "--verify-tag", "--generate-notes", "--title", meta.Tag, "--repo", repo}
	if semver.Prerelease(meta.Version) != "" {
		createArgs = append(createArgs, "--prerelease")
	}
	createOutput, err := runner.Run(ctx, workDir, nil, "gh", createArgs...)
	if err == nil {
		meta.ReleaseStatus = PublishStepCompleted
		if err := recordReleaseURL(meta, createOutput); err != nil {
			return err
		}
		return finalizeGitHubReleaseAssets(ctx, workDir, repo, meta, runner, opts)
	}
	if strings.Contains(strings.ToLower(string(createOutput)), "already exists") {
		viewOutput, viewErr = runner.Run(ctx, workDir, nil, "gh", viewArgs...)
		if viewErr == nil {
			meta.ReleaseStatus = PublishStepReused
			if err := recordReleaseURL(meta, viewOutput); err != nil {
				return err
			}
			return finalizeGitHubReleaseAssets(ctx, workDir, repo, meta, runner, opts)
		}
	}
	return publishCommandError("create GitHub release", createOutput, err, "gh", createArgs...)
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
	publishProgress(opts.progress, "Uploading GitHub Release assets")
	return uploadGitHubReleaseAssets(ctx, workDir, repo, opts.resolvedAssets, meta, runner)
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
	meta.ReleaseURL = strings.TrimSpace(string(output))
	if meta.ReleaseURL == "" {
		return errors.New("gh release command returned an empty release URL")
	}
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
