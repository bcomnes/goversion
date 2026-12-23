package goversion

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
				publishTestCommand{name: "gh", args: []string{"release", "view", tag, "--repo", repo, "--json", "url,isDraft,isImmutable,assets"}, out: "release not found\n", err: errors.New("not found")},
			),
			wantStatus: PublishStepPlanned,
		},
		{
			name:   "dry run reuses existing release",
			dryRun: true,
			commands: append(baseCommands(),
				publishTestCommand{name: "gh", args: []string{"release", "view", tag, "--repo", repo, "--json", "url,isDraft,isImmutable,assets"}, out: `{"url":"` + releaseURL + `"}`},
			),
			wantStatus: PublishStepReused,
			wantURL:    releaseURL,
		},
		{
			name: "creates release",
			commands: append(baseCommands(),
				publishTestCommand{name: "gh", args: []string{"release", "view", tag, "--repo", repo, "--json", "url,isDraft,isImmutable,assets"}, out: "release not found\n", err: errors.New("not found")},
				publishTestCommand{name: "gh", args: []string{"release", "create", tag, "--verify-tag", "--generate-notes", "--title", tag, "--repo", repo, "--draft"}, out: releaseURL + "\n"},
				publishTestCommand{name: "gh", args: []string{"release", "edit", tag, "--repo", repo, "--draft=false", "--verify-tag"}, out: releaseURL + "\n"},
			),
			wantStatus: PublishStepCompleted,
			wantURL:    releaseURL,
		},
		{
			name: "release lookup error",
			commands: append(baseCommands(),
				publishTestCommand{name: "gh", args: []string{"release", "view", tag, "--repo", repo, "--json", "url,isDraft,isImmutable,assets"}, out: "connection reset\n", err: errors.New("exit 1")},
			),
			wantStatus: PublishStepPending,
			wantErr:    "inspect GitHub release",
		},
		{
			name: "release creation error",
			commands: append(baseCommands(),
				publishTestCommand{name: "gh", args: []string{"release", "view", tag, "--repo", repo, "--json", "url,isDraft,isImmutable,assets"}, out: "release not found\n", err: errors.New("not found")},
				publishTestCommand{name: "gh", args: []string{"release", "create", tag, "--verify-tag", "--generate-notes", "--title", tag, "--repo", repo, "--draft"}, out: "permission denied\n", err: errors.New("exit 1")},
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
	viewArgs := []string{"release", "view", "v1.2.3", "--repo", "github.com/acme/tool", "--json", "url,isDraft,isImmutable,assets"}
	runner := &publishTestRunner{t: t, commands: []publishTestCommand{
		{name: "gh", args: []string{"auth", "status", "--hostname", "github.com"}},
		{name: "gh", args: []string{"repo", "view", "git@github.com:acme/tool.git", "--json", "nameWithOwner", "--jq", ".nameWithOwner"}, out: "acme/tool\n"},
		{name: "gh", args: viewArgs, out: "release not found\n", err: errors.New("not found")},
		{name: "gh", args: []string{"release", "create", "v1.2.3", "--verify-tag", "--generate-notes", "--title", "v1.2.3", "--repo", "github.com/acme/tool", "--draft"}, out: "release already exists\n", err: errors.New("exit 1")},
		{name: "gh", args: viewArgs, out: `{"url":"` + releaseURL + `"}`},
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

func TestResumeGitHubDraft(t *testing.T) {
	const tag = "v1.2.3"
	const repo = "github.com/acme/tool"
	const releaseURL = "https://github.com/acme/tool/releases/tag/" + tag
	for _, fail := range []bool{true, false} {
		commands := []publishTestCommand{{name: "gh", args: []string{"release", "upload", tag, "--repo", repo, "--clobber", "--", "app.tar.gz"}}}
		if fail {
			commands[0].err = errors.New("upload failed")
		} else {
			commands = append(commands, publishTestCommand{name: "gh", args: []string{"release", "edit", tag, "--repo", repo, "--draft=false", "--verify-tag"}, out: releaseURL})
		}
		runner := &publishTestRunner{t: t, commands: commands}
		meta := PublishMeta{Tag: tag, ReleaseStatus: PublishStepPending}
		opts := githubReleaseOptions{assetsConfigured: true, resolvedAssets: []string{"app.tar.gz"}}
		var events []ReleaseAssetUploadProgress
		opts.onAssetUpload = func(event ReleaseAssetUploadProgress) {
			if calls := len(runner.calls); calls != len(events) {
				t.Fatalf("got %d command calls at upload event %+v, want %d", calls, event, len(events))
			}
			events = append(events, event)
		}
		err := reuseGitHubRelease(context.Background(), t.TempDir(), repo, &meta, runner, opts, []byte(`{"url":"`+releaseURL+`","isDraft":true}`))
		runner.done()
		if len(events) != 2 || events[0] != (ReleaseAssetUploadProgress{AssetCount: 1}) ||
			events[1] != (ReleaseAssetUploadProgress{AssetCount: 1, Done: true, Err: err}) {
			t.Fatalf("unexpected upload events: %+v", events)
		}
		if fail {
			if err == nil || !strings.Contains(err.Error(), "upload GitHub release assets") || meta.ReleaseStatus != PublishStepPending {
				t.Fatalf("failed upload must not publish: meta=%+v err=%v", meta, err)
			}
		} else if err != nil || meta.ReleaseStatus != PublishStepCompleted || meta.ReleaseAssetsStatus != PublishStepCompleted {
			t.Fatalf("draft retry did not publish: meta=%+v err=%v", meta, err)
		}
	}
}

func TestReuseImmutableGitHubRelease(t *testing.T) {
	const releaseURL = "https://github.com/acme/tool/releases/tag/v1.2.3"
	for _, test := range []struct {
		name, assets, wantError string
	}{
		{"matching", `[{"name":"app.tar.gz","digest":"sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad","state":"uploaded"}]`, ""},
		{"different", `[{"name":"app.tar.gz","digest":"sha256:other","state":"uploaded"}]`, "does not match"},
		{"missing", `[]`, "missing"},
	} {
		for _, dry := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/dry=%t", test.name, dry), func(t *testing.T) {
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, "app.tar.gz"), []byte("abc"), 0600); err != nil {
					t.Fatal(err)
				}
				runner := &publishTestRunner{t: t}
				meta := PublishMeta{Tag: "v1.2.3"}
				opts := githubReleaseOptions{dryRun: dry, assetPatterns: []string{"app.tar.gz"}, assetsConfigured: true, resolvedAssets: []string{"app.tar.gz"}}
				err := reuseGitHubRelease(context.Background(), dir, "github.com/acme/tool", &meta, runner, opts, []byte(`{"isImmutable":true,"url":"`+releaseURL+`","assets":`+test.assets+`}`))
				runner.done()
				if test.wantError != "" {
					if err == nil || !strings.Contains(err.Error(), test.wantError) {
						t.Fatalf("expected %q, got %v", test.wantError, err)
					}
				} else if err != nil || meta.ReleaseStatus != PublishStepReused || meta.ReleaseAssetsStatus != PublishStepReused {
					t.Fatalf("matching immutable release was not reused: meta=%+v err=%v", meta, err)
				}
			})
		}
	}
}

func TestGitHubStagingAndFinalization(t *testing.T) {
	const tag = "v1.2.3"
	const repo = "github.com/acme/tool"
	const releaseURL = "https://github.com/acme/tool/releases/tag/" + tag
	const draft = `{"url":"` + releaseURL + `","isDraft":true,"assets":[{"name":"linux.tar.gz","state":"uploaded"},{"name":"mac.tar.gz","state":"starter"},{"name":"linux.tar.gz","state":"starter"}]}`
	for _, test := range []struct {
		name      string
		opts      githubReleaseOptions
		commands  []publishTestCommand
		wantError string
	}{
		{name: "stage uploads without publishing", opts: githubReleaseOptions{stage: true, assetsConfigured: true, resolvedAssets: []string{"mac.tar.gz"}}, commands: []publishTestCommand{
			{name: "gh", args: []string{"release", "upload", tag, "--repo", repo, "--clobber", "--", "mac.tar.gz"}},
		}},
		{name: "finalize only edits the draft", opts: githubReleaseOptions{finalize: true, expectedAssets: []string{"linux.tar.gz"}}, commands: []publishTestCommand{
			{name: "gh", args: []string{"release", "edit", tag, "--repo", repo, "--draft=false", "--verify-tag"}, out: releaseURL},
		}},
		{name: "incomplete asset blocks finalization", opts: githubReleaseOptions{finalize: true, expectedAssets: []string{"mac.tar.gz"}}, wantError: "is not uploaded"},
		{name: "dry finalization does not edit", opts: githubReleaseOptions{finalize: true, dryRun: true, expectedAssets: []string{"linux.tar.gz"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			runner := &publishTestRunner{t: t, commands: test.commands}
			meta := PublishMeta{Tag: tag}
			err := reuseGitHubRelease(context.Background(), t.TempDir(), repo, &meta, runner, test.opts, []byte(draft))
			runner.done()
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) {
					t.Fatalf("expected %q, got %v", test.wantError, err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestGitHubReleasePartialFailureAndModeGuards(t *testing.T) {
	const tag = "v1.2.3"
	const remote = "git@github.com:acme/tool.git"
	const repo = "github.com/acme/tool"
	const draftURL = "https://github.com/acme/tool/releases/tag/draft"
	for _, test := range []struct {
		name, wantError, wantURL string
		opts                     githubReleaseOptions
		published                bool
	}{
		{name: "upload failure retains draft URL", wantError: "upload GitHub release assets", wantURL: draftURL, opts: githubReleaseOptions{assetsConfigured: true, resolvedAssets: []string{"tool.tar.gz"}}},
		{name: "finalize needs a release", wantError: "no GitHub release exists", opts: githubReleaseOptions{finalize: true}},
		{name: "stage refuses published release", wantError: "already published", published: true, wantURL: draftURL, opts: githubReleaseOptions{stage: true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.opts.authVerified = true
			view := publishTestCommand{name: "gh", args: []string{"release", "view", tag, "--repo", repo, "--json", "url,isDraft,isImmutable,assets"}, out: "release not found", err: errors.New("not found")}
			if test.published {
				view.out, view.err = `{"url":"`+draftURL+`"}`, nil
			}
			commands := []publishTestCommand{
				{name: "gh", args: []string{"repo", "view", remote, "--json", "nameWithOwner", "--jq", ".nameWithOwner"}, out: "acme/tool"}, view,
			}
			if test.opts.assetsConfigured {
				commands = append(commands,
					publishTestCommand{name: "gh", args: []string{"release", "create", tag, "--verify-tag", "--generate-notes", "--title", tag, "--repo", repo, "--draft"}, out: draftURL},
					publishTestCommand{name: "gh", args: []string{"release", "upload", tag, "--repo", repo, "--clobber", "--", "tool.tar.gz"}, err: errors.New("upload failed")},
				)
			}
			runner := &publishTestRunner{t: t, commands: commands}
			meta := PublishMeta{Tag: tag, Version: tag}
			err := publishGitHubRelease(context.Background(), t.TempDir(), remote, &meta, runner, test.opts)
			runner.done()
			if err == nil || !strings.Contains(err.Error(), test.wantError) || meta.ReleaseURL != test.wantURL {
				t.Fatalf("want error %q and URL %q: meta=%+v err=%v", test.wantError, test.wantURL, meta, err)
			}
		})
	}
}
