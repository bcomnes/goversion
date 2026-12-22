package goversion

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestPublishGitHubCanceledContext(t *testing.T) {
	for _, test := range []struct {
		name    string
		context func() (context.Context, context.CancelFunc)
		want    error
	}{
		{name: "canceled", context: func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx, cancel
		}, want: context.Canceled},
		{name: "deadline exceeded", context: func() (context.Context, context.CancelFunc) {
			return context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		}, want: context.DeadlineExceeded},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := test.context()
			defer cancel()
			if err := preflightGitHubReleaseAuth(ctx, "", "git@example.com:acme/tool.git", nil); !errors.Is(err, test.want) {
				t.Fatalf("preflight error = %v, want %v", err, test.want)
			}
			for _, opts := range []githubReleaseOptions{{}, {assetsConfigured: true}, {authVerified: true}, {dryRun: true}} {
				meta := PublishMeta{ReleaseStatus: PublishStepPending, ReleaseAssetsStatus: PublishStepPending}
				var progress bytes.Buffer
				opts.progress = &progress
				err := publishGitHubRelease(ctx, "", "git@example.com:acme/tool.git", &meta, nil, opts)
				if !errors.Is(err, test.want) {
					t.Fatalf("options %+v: error = %v, want %v", opts, err, test.want)
				}
				if meta.ReleaseStatus != PublishStepPending || meta.ReleaseAssetsStatus != PublishStepPending || len(meta.Warnings) != 0 || progress.Len() != 0 {
					t.Fatalf("canceled release changed state: meta=%+v progress=%q", meta, progress.String())
				}
			}
			meta := PublishMeta{ReleaseStatus: PublishStepPending, ReleaseAssetsStatus: PublishStepPending}
			if err := publishGitHubRelease(ctx, "", "", &meta, nil, githubReleaseOptions{disabled: true}); err != nil || meta.ReleaseStatus != PublishStepSkipped || meta.ReleaseAssetsStatus != PublishStepSkipped {
				t.Fatalf("disabled release: error=%v meta=%+v", err, meta)
			}
		})
	}
}

func TestPublishGitHubUnavailable(t *testing.T) {
	tests := []struct {
		name     string
		lookErr  error
		commands []publishTestCommand
		warning  string
	}{
		{
			name:    "gh missing",
			lookErr: errors.New("not found"),
			warning: "install GitHub CLI",
		},
		{
			name: "gh unauthenticated",
			commands: []publishTestCommand{
				{name: "gh", args: []string{"auth", "status", "--hostname", "example.com"}, out: "not logged in", err: errors.New("exit 1")},
			},
			warning: "gh auth login",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runner := &publishTestRunner{t: t, commands: test.commands, lookErr: test.lookErr}
			meta := PublishMeta{Tag: "v1.2.3", Version: "v1.2.3", ReleaseStatus: PublishStepPending}
			if err := publishGitHubRelease(context.Background(), t.TempDir(), "git@example.com:acme/tool.git", &meta, runner, githubReleaseOptions{}); err != nil {
				t.Fatalf("publishGitHubRelease returned error: %v", err)
			}
			runner.done()
			if meta.ReleaseStatus != PublishStepSkipped || len(meta.Warnings) != 1 || !strings.Contains(meta.Warnings[0], test.warning) {
				t.Fatalf("unexpected release metadata: %+v", meta)
			}
		})
	}
}

func TestPublishGitHubAuthenticationTimeoutIsFatal(t *testing.T) {
	runner := &publishTestRunner{t: t, commands: []publishTestCommand{
		{name: "gh", args: []string{"auth", "status", "--hostname", "example.com"}, err: context.DeadlineExceeded},
	}}
	meta := PublishMeta{Tag: "v1.2.3", Version: "v1.2.3", ReleaseStatus: PublishStepPending}

	err := publishGitHubRelease(context.Background(), t.TempDir(), "git@example.com:acme/tool.git", &meta, runner, githubReleaseOptions{})
	if err == nil || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "check GitHub authentication") {
		t.Fatalf("expected fatal authentication timeout, got %v", err)
	}
	runner.done()
	if meta.ReleaseStatus != PublishStepPending || len(meta.Warnings) != 0 {
		t.Fatalf("authentication timeout was incorrectly skipped: %+v", meta)
	}
}

func TestPublishGitHubReleaseStatuses(t *testing.T) {
	const (
		tag        = "v1.2.3"
		remoteURL  = "git@example.com:acme/tool.git"
		repo       = "example.com/acme/tool"
		releaseURL = "https://example.com/acme/tool/releases/tag/v1.2.3"
	)
	baseCommands := func() []publishTestCommand {
		return []publishTestCommand{
			{name: "gh", args: []string{"auth", "status", "--hostname", "example.com"}},
			{name: "gh", args: []string{"repo", "view", remoteURL, "--json", "nameWithOwner", "--jq", ".nameWithOwner"}, out: "acme/tool\n"},
		}
	}
	tests := []struct {
		name       string
		disabled   bool
		dryRun     bool
		commands   []publishTestCommand
		wantStatus PublishStepStatus
		wantURL    string
		wantErr    string
	}{
		{
			name:       "disabled",
			disabled:   true,
			wantStatus: PublishStepSkipped,
		},
		{
			name:   "dry run plans missing release",
			dryRun: true,
			commands: append(baseCommands(),
				publishTestCommand{name: "gh", args: []string{"release", "view", tag, "--repo", repo, "--json", "url", "--jq", ".url"}, out: "release not found\n", err: errors.New("not found")},
			),
			wantStatus: PublishStepPlanned,
		},
		{
			name:   "dry run reuses existing release",
			dryRun: true,
			commands: append(baseCommands(),
				publishTestCommand{name: "gh", args: []string{"release", "view", tag, "--repo", repo, "--json", "url", "--jq", ".url"}, out: releaseURL + "\n"},
			),
			wantStatus: PublishStepReused,
			wantURL:    releaseURL,
		},
		{
			name: "creates release",
			commands: append(baseCommands(),
				publishTestCommand{name: "gh", args: []string{"release", "view", tag, "--repo", repo, "--json", "url", "--jq", ".url"}, out: "release not found\n", err: errors.New("not found")},
				publishTestCommand{name: "gh", args: []string{"release", "create", tag, "--verify-tag", "--generate-notes", "--title", tag, "--repo", repo}, out: releaseURL + "\n"},
			),
			wantStatus: PublishStepCompleted,
			wantURL:    releaseURL,
		},
		{
			name: "release lookup error",
			commands: append(baseCommands(),
				publishTestCommand{name: "gh", args: []string{"release", "view", tag, "--repo", repo, "--json", "url", "--jq", ".url"}, out: "connection reset\n", err: errors.New("exit 1")},
			),
			wantStatus: PublishStepPending,
			wantErr:    "inspect GitHub release",
		},
		{
			name: "release creation error",
			commands: append(baseCommands(),
				publishTestCommand{name: "gh", args: []string{"release", "view", tag, "--repo", repo, "--json", "url", "--jq", ".url"}, out: "release not found\n", err: errors.New("not found")},
				publishTestCommand{name: "gh", args: []string{"release", "create", tag, "--verify-tag", "--generate-notes", "--title", tag, "--repo", repo}, out: "permission denied\n", err: errors.New("exit 1")},
			),
			wantStatus: PublishStepPending,
			wantErr:    "create GitHub release",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runner := &publishTestRunner{t: t, commands: test.commands}
			meta := PublishMeta{Tag: tag, Version: tag, ReleaseStatus: PublishStepPending}
			err := publishGitHubRelease(context.Background(), t.TempDir(), remoteURL, &meta, runner, githubReleaseOptions{disabled: test.disabled, dryRun: test.dryRun})
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("expected error containing %q, got %v", test.wantErr, err)
				}
			} else if err != nil {
				t.Fatalf("publishGitHubRelease returned error: %v", err)
			}
			runner.done()
			if meta.ReleaseStatus != test.wantStatus || meta.ReleaseURL != test.wantURL {
				t.Fatalf("unexpected release metadata: %+v", meta)
			}
		})
	}
}

func TestPublishGitHubReleaseCreateRaceReusesRelease(t *testing.T) {
	const releaseURL = "https://github.com/acme/tool/releases/tag/v1.2.3"
	viewArgs := []string{"release", "view", "v1.2.3", "--repo", "github.com/acme/tool", "--json", "url", "--jq", ".url"}
	runner := &publishTestRunner{t: t, commands: []publishTestCommand{
		{name: "gh", args: []string{"auth", "status", "--hostname", "github.com"}},
		{name: "gh", args: []string{"repo", "view", "git@github.com:acme/tool.git", "--json", "nameWithOwner", "--jq", ".nameWithOwner"}, out: "acme/tool\n"},
		{name: "gh", args: viewArgs, out: "release not found\n", err: errors.New("not found")},
		{name: "gh", args: []string{"release", "create", "v1.2.3", "--verify-tag", "--generate-notes", "--title", "v1.2.3", "--repo", "github.com/acme/tool"}, out: "release already exists\n", err: errors.New("exit 1")},
		{name: "gh", args: viewArgs, out: releaseURL + "\n"},
	}}
	meta := PublishMeta{Tag: "v1.2.3", Version: "v1.2.3", ReleaseStatus: PublishStepPending}

	if err := publishGitHubRelease(context.Background(), t.TempDir(), "git@github.com:acme/tool.git", &meta, runner, githubReleaseOptions{}); err != nil {
		t.Fatalf("publishGitHubRelease returned error: %v", err)
	}
	runner.done()
	if meta.ReleaseStatus != PublishStepReused || meta.ReleaseURL != releaseURL {
		t.Fatalf("unexpected release metadata: %+v", meta)
	}
}
