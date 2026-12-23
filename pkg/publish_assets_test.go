package goversion

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestResolvePublishReleaseAssets(t *testing.T) {
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "dist", "tool_1.0.0_darwin_arm64.tar.gz"), "darwin")
	mustWriteFile(t, filepath.Join(dir, "dist", "tool_1.0.0_linux_amd64.tar.gz"), "linux")
	mustWriteFile(t, filepath.Join(dir, "dist", "SHA256SUMS.txt"), "sums")
	if err := os.MkdirAll(filepath.Join(dir, "dist", "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}

	assets, warnings, err := resolvePublishReleaseAssets(
		dir,
		[]string{"dist/*.tar.gz", "dist/SHA256SUMS.txt"},
		"dist",
		false,
	)
	if err != nil {
		t.Fatalf("resolvePublishReleaseAssets returned error: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	want := []string{
		filepath.Join("dist", "SHA256SUMS.txt"),
		filepath.Join("dist", "tool_1.0.0_darwin_arm64.tar.gz"),
		filepath.Join("dist", "tool_1.0.0_linux_amd64.tar.gz"),
	}
	if !reflect.DeepEqual(assets, want) {
		t.Fatalf("got assets %v, want %v", assets, want)
	}
}

func TestResolvePublishReleaseAssetsErrorsAndDryRunWarnings(t *testing.T) {
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "a", "dup.tar.gz"), "a")
	mustWriteFile(t, filepath.Join(dir, "b", "dup.tar.gz"), "b")
	mustWriteFile(t, filepath.Join(dir, "regular.txt"), "file")

	// Missing assets fail on real publish, warn on dry run.
	if _, _, err := resolvePublishReleaseAssets(dir, []string{"dist/*.tar.gz"}, "", false); err == nil || !strings.Contains(err.Error(), "matched no regular files") {
		t.Fatalf("expected missing asset error, got %v", err)
	}
	assets, warnings, err := resolvePublishReleaseAssets(dir, []string{"dist/*.tar.gz"}, "missing-dir", true)
	if err != nil {
		t.Fatalf("dry run resolution returned unexpected error: %v", err)
	}
	if len(assets) != 0 || len(warnings) != 2 {
		t.Fatalf("expected 0 assets and 2 warnings in dry run, got assets=%v warnings=%v", assets, warnings)
	}

	// Duplicate basenames are rejected.
	if _, _, err := resolvePublishReleaseAssets(dir, []string{"a/dup.tar.gz", "b/dup.tar.gz"}, "", false); err == nil || !strings.Contains(err.Error(), "duplicate release asset filename") {
		t.Fatalf("expected duplicate basename error, got %v", err)
	}

	// Directory passed as literal asset is rejected even in dry run.
	if _, _, err := resolvePublishReleaseAssets(dir, []string{"a"}, "", true); err == nil || !strings.Contains(err.Error(), "ReleaseAssetsDir") {
		t.Fatalf("expected directory error for literal asset, got %v", err)
	}

	// Regular file passed as assets dir is rejected even in dry run.
	if _, _, err := resolvePublishReleaseAssets(dir, nil, "regular.txt", true); err == nil || !strings.Contains(err.Error(), "is not a directory") {
		t.Fatalf("expected not-a-directory error, got %v", err)
	}

	// Bad glob syntax is rejected even in dry run.
	if _, _, err := resolvePublishReleaseAssets(dir, []string{"dist/["}, "", true); err == nil || !strings.Contains(err.Error(), "invalid release asset pattern") {
		t.Fatalf("expected bad glob pattern error, got %v", err)
	}
}

func TestPublishUploadsReleaseAssets(t *testing.T) {
	dir := writePublishFixture(t, "example.com/acme/tool", "1.2.3")
	mustWriteFile(t, filepath.Join(dir, "dist", "SHA256SUMS.txt"), "sums")
	mustWriteFile(t, filepath.Join(dir, "dist", "tool_1.2.3.tar.gz"), "tarball")

	head := "3333333333333333333333333333333333333333"
	tag := "v1.2.3"
	remoteURL := "git@github.com:acme/tool.git"
	releaseURL := "https://github.com/acme/tool/releases/tag/" + tag

	runner := preflightRunnerWithRefs(t, dir, head, tag, remoteURL, "", "")
	runner.commands = append(runner.commands,
		publishTestCommand{name: "gh", args: []string{"auth", "status", "--hostname", "github.com"}},
		publishTestCommand{name: "git", args: []string{"push", "--atomic", "origin", "HEAD:refs/heads/main", "refs/tags/" + tag + ":refs/tags/" + tag}},
		remoteTagCommand(tag, head),
		remoteBranchCommand(head),
		publishTestCommand{name: "gh", args: []string{"repo", "view", remoteURL, "--json", "nameWithOwner", "--jq", ".nameWithOwner"}, out: "acme/tool\n"},
		publishTestCommand{name: "gh", args: []string{"release", "view", tag, "--repo", "github.com/acme/tool", "--json", "url,isDraft,isImmutable,assets"}, out: "release not found\n", err: errors.New("not found")},
		publishTestCommand{name: "gh", args: []string{"release", "create", tag, "--verify-tag", "--generate-notes", "--title", tag, "--repo", "github.com/acme/tool", "--draft"}, out: releaseURL + "\n"},
		publishTestCommand{name: "gh", args: []string{"release", "upload", tag, "--repo", "github.com/acme/tool", "--clobber", "--", filepath.Join("dist", "SHA256SUMS.txt"), filepath.Join("dist", "tool_1.2.3.tar.gz")}},
		publishTestCommand{name: "gh", args: []string{"release", "edit", tag, "--repo", "github.com/acme/tool", "--draft=false", "--verify-tag"}, out: releaseURL + "\n"},
	)

	var events []ReleaseAssetUploadProgress
	meta, err := publish(context.Background(), PublishOptions{
		WorkDir:          dir,
		NoProxy:          true,
		ReleaseAssetsDir: "dist",
		OnReleaseAssetUpload: func(event ReleaseAssetUploadProgress) {
			events = append(events, event)
		},
	}, runner)
	if err != nil {
		t.Fatalf("publish returned error: %v", err)
	}
	runner.done()
	if meta.ReleaseAssetsStatus != PublishStepCompleted {
		t.Fatalf("got ReleaseAssetsStatus=%q, want %q", meta.ReleaseAssetsStatus, PublishStepCompleted)
	}
	wantAssets := []string{filepath.Join("dist", "SHA256SUMS.txt"), filepath.Join("dist", "tool_1.2.3.tar.gz")}
	if !reflect.DeepEqual(meta.ReleaseAssets, wantAssets) {
		t.Fatalf("got ReleaseAssets=%v, want %v", meta.ReleaseAssets, wantAssets)
	}
	wantEvents := []ReleaseAssetUploadProgress{{AssetCount: 2}, {AssetCount: 2, Done: true}}
	if !reflect.DeepEqual(events, wantEvents) {
		t.Fatalf("got upload events %+v, want %+v", events, wantEvents)
	}
}

func TestPublishMissingAssetsAbortsBeforePush(t *testing.T) {
	dir := writePublishFixture(t, "example.com/acme/tool", "1.2.3")
	head := "4444444444444444444444444444444444444444"
	tag := "v1.2.3"
	runner := preflightRunnerWithRefs(t, dir, head, tag, "git@github.com:acme/tool.git", "", "")
	runner.commands = append(runner.commands,
		publishTestCommand{name: "gh", args: []string{"auth", "status", "--hostname", "github.com"}},
	)

	meta, err := publish(context.Background(), PublishOptions{
		WorkDir:       dir,
		ReleaseAssets: []string{"dist/*.tar.gz"},
	}, runner)
	if err == nil || !strings.Contains(err.Error(), "matched no regular files") {
		t.Fatalf("expected missing assets error before push, got %v", err)
	}
	runner.done()
	if meta.BranchStatus != PublishStepPlanned || meta.TagStatus != PublishStepPlanned {
		t.Fatalf("expected git push not to run, got branch=%q tag=%q", meta.BranchStatus, meta.TagStatus)
	}
}

func TestPublishReleaseAssetsSkippedUnderNoReleaseAndDryRunPreview(t *testing.T) {
	dir := writePublishFixture(t, "example.com/acme/tool", "1.2.3")
	head := "5555555555555555555555555555555555555555"
	tag := "v1.2.3"
	remoteURL := "git@github.com:acme/tool.git"

	// Skipped under -no-release even if dist/ does not exist.
	runner := preflightRunnerWithRefs(t, dir, head, tag, remoteURL, head, head)
	meta, err := publish(context.Background(), PublishOptions{
		WorkDir:          dir,
		DryRun:           true,
		NoRelease:        true,
		NoProxy:          true,
		ReleaseAssetsDir: "dist",
	}, runner)
	if err != nil {
		t.Fatalf("dry run with -no-release returned error: %v", err)
	}
	runner.done()
	if meta.ReleaseAssetsStatus != PublishStepSkipped {
		t.Fatalf("got ReleaseAssetsStatus=%q, want skipped", meta.ReleaseAssetsStatus)
	}

	// Dry run previews existing assets when release is enabled.
	mustWriteFile(t, filepath.Join(dir, "dist", "app.tar.gz"), "bin")
	runner = preflightRunnerWithRefs(t, dir, head, tag, remoteURL, head, head)
	runner.commands = append(runner.commands,
		publishTestCommand{name: "gh", args: []string{"auth", "status", "--hostname", "github.com"}},
		publishTestCommand{name: "gh", args: []string{"repo", "view", remoteURL, "--json", "nameWithOwner", "--jq", ".nameWithOwner"}, out: "acme/tool\n"},
		publishTestCommand{name: "gh", args: []string{"release", "view", tag, "--repo", "github.com/acme/tool", "--json", "url,isDraft,isImmutable,assets"}, out: "release not found\n", err: errors.New("not found")},
	)
	meta, err = publish(context.Background(), PublishOptions{
		WorkDir:          dir,
		DryRun:           true,
		NoProxy:          true,
		ReleaseAssetsDir: "dist",
	}, runner)
	if err != nil {
		t.Fatalf("dry run preview returned error: %v", err)
	}
	runner.done()
	if meta.ReleaseAssetsStatus != PublishStepPlanned || !reflect.DeepEqual(meta.ReleaseAssets, []string{filepath.Join("dist", "app.tar.gz")}) {
		t.Fatalf("unexpected dry run asset metadata: status=%q assets=%v", meta.ReleaseAssetsStatus, meta.ReleaseAssets)
	}
}

func TestPublishUploadsReleaseAssetsOnReusedRelease(t *testing.T) {
	dir := writePublishFixture(t, "example.com/acme/tool", "1.2.3")
	mustWriteFile(t, filepath.Join(dir, "dist", "app.tar.gz"), "bin")
	head := "6666666666666666666666666666666666666666"
	tag := "v1.2.3"
	remoteURL := "git@github.com:acme/tool.git"
	releaseURL := "https://github.com/acme/tool/releases/tag/" + tag

	runner := preflightRunnerWithRefs(t, dir, head, tag, remoteURL, head, head)
	runner.commands = append(runner.commands,
		publishTestCommand{name: "gh", args: []string{"auth", "status", "--hostname", "github.com"}},
		remoteTagCommand(tag, head),
		remoteBranchCommand(head),
		publishTestCommand{name: "gh", args: []string{"repo", "view", remoteURL, "--json", "nameWithOwner", "--jq", ".nameWithOwner"}, out: "acme/tool\n"},
		publishTestCommand{name: "gh", args: []string{"release", "view", tag, "--repo", "github.com/acme/tool", "--json", "url,isDraft,isImmutable,assets"}, out: `{"url":"` + releaseURL + `"}`},
		publishTestCommand{name: "gh", args: []string{"release", "upload", tag, "--repo", "github.com/acme/tool", "--clobber", "--", filepath.Join("dist", "app.tar.gz")}},
	)

	meta, err := publish(context.Background(), PublishOptions{
		WorkDir:       dir,
		NoProxy:       true,
		ReleaseAssets: []string{"dist/*.tar.gz"},
	}, runner)
	if err != nil {
		t.Fatalf("publish returned error: %v", err)
	}
	runner.done()
	if meta.ReleaseStatus != PublishStepReused || meta.ReleaseAssetsStatus != PublishStepCompleted {
		t.Fatalf("unexpected statuses: release=%q assets=%q", meta.ReleaseStatus, meta.ReleaseAssetsStatus)
	}
}

type prePublishAssetRunner struct {
	*publishTestRunner
	onPrePublish func()
}

func (r *prePublishAssetRunner) Run(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error) {
	out, err := r.publishTestRunner.Run(ctx, dir, env, name, args...)
	if err == nil && len(args) >= 2 && args[1] == "build-assets" && r.onPrePublish != nil {
		r.onPrePublish()
	}
	return out, err
}

func TestPublishPrePublishGeneratesReleaseAssets(t *testing.T) {
	dir := writePublishFixture(t, "example.com/acme/tool", "1.2.3")
	head := "7777777777777777777777777777777777777777"
	tag := "v1.2.3"
	remoteURL := "git@github.com:acme/tool.git"
	releaseURL := "https://github.com/acme/tool/releases/tag/" + tag
	shell, shellFlag := publishHookShell()
	wantEnv := []string{
		"GOVERSION_VERSION=1.2.3",
		"GOVERSION_TAG=v1.2.3",
		"GOVERSION_COMMIT=" + head,
		"GOVERSION_BRANCH=main",
		"GOVERSION_MODULE_PATH=example.com/acme/tool",
		"GOVERSION_DRY_RUN=false",
	}

	base := preflightRunnerWithRefs(t, dir, head, tag, remoteURL, "", "")
	base.commands = append(base.commands,
		publishTestCommand{name: "gh", args: []string{"auth", "status", "--hostname", "github.com"}},
		publishTestCommand{name: shell, args: []string{shellFlag, "build-assets"}, env: wantEnv},
		publishTestCommand{name: "git", args: []string{"push", "--atomic", "origin", "HEAD:refs/heads/main", "refs/tags/" + tag + ":refs/tags/" + tag}},
		remoteTagCommand(tag, head),
		remoteBranchCommand(head),
		publishTestCommand{name: "gh", args: []string{"repo", "view", remoteURL, "--json", "nameWithOwner", "--jq", ".nameWithOwner"}, out: "acme/tool\n"},
		publishTestCommand{name: "gh", args: []string{"release", "view", tag, "--repo", "github.com/acme/tool", "--json", "url,isDraft,isImmutable,assets"}, out: "release not found\n", err: errors.New("not found")},
		publishTestCommand{name: "gh", args: []string{"release", "create", tag, "--verify-tag", "--generate-notes", "--title", tag, "--repo", "github.com/acme/tool", "--draft"}, out: releaseURL + "\n"},
		publishTestCommand{name: "gh", args: []string{"release", "upload", tag, "--repo", "github.com/acme/tool", "--clobber", "--", filepath.Join("dist", "generated.tar.gz")}},
		publishTestCommand{name: "gh", args: []string{"release", "edit", tag, "--repo", "github.com/acme/tool", "--draft=false", "--verify-tag"}, out: releaseURL + "\n"},
	)
	runner := &prePublishAssetRunner{
		publishTestRunner: base,
		onPrePublish: func() {
			mustWriteFile(t, filepath.Join(dir, "dist", "generated.tar.gz"), "built-during-pre-publish")
		},
	}

	meta, err := publish(context.Background(), PublishOptions{
		WorkDir:          dir,
		NoProxy:          true,
		PrePublish:       "build-assets",
		ReleaseAssetsDir: "dist",
	}, runner)
	if err != nil {
		t.Fatalf("publish returned error: %v", err)
	}
	base.done()
	if meta.PrePublishStatus != PublishStepCompleted || meta.ReleaseAssetsStatus != PublishStepCompleted {
		t.Fatalf("unexpected statuses: pre=%q assets=%q", meta.PrePublishStatus, meta.ReleaseAssetsStatus)
	}
	if !reflect.DeepEqual(meta.ReleaseAssets, []string{filepath.Join("dist", "generated.tar.gz")}) {
		t.Fatalf("unexpected uploaded assets: %v", meta.ReleaseAssets)
	}
}

func TestPublishReleaseAssetsFailBeforePrePublishWhenGHUnavailable(t *testing.T) {
	dir := writePublishFixture(t, "example.com/acme/tool", "1.2.3")
	head := "8888888888888888888888888888888888888888"
	tag := "v1.2.3"
	remoteURL := "git@github.com:acme/tool.git"

	t.Run("gh missing fails before pre-publish", func(t *testing.T) {
		runner := preflightRunnerWithRefs(t, dir, head, tag, remoteURL, "", "")
		runner.lookErr = errors.New("not found")

		meta, err := publish(context.Background(), PublishOptions{
			WorkDir:          dir,
			PrePublish:       "expensive-build",
			ReleaseAssetsDir: "dist",
		}, runner)
		if err == nil || !strings.Contains(err.Error(), "gh was not found") {
			t.Fatalf("expected missing gh error, got %v", err)
		}
		runner.done()
		if meta.PrePublishStatus != PublishStepPending {
			t.Fatalf("expected pre-publish not to run, got %q", meta.PrePublishStatus)
		}
	})

	t.Run("gh unauthenticated fails before pre-publish", func(t *testing.T) {
		runner := preflightRunnerWithRefs(t, dir, head, tag, remoteURL, "", "")
		runner.commands = append(runner.commands,
			publishTestCommand{name: "gh", args: []string{"auth", "status", "--hostname", "github.com"}, out: "not logged in\n", err: errors.New("exit 1")},
		)

		meta, err := publish(context.Background(), PublishOptions{
			WorkDir:       dir,
			PrePublish:    "expensive-build",
			ReleaseAssets: []string{"dist/*.tar.gz"},
		}, runner)
		if err == nil || !strings.Contains(err.Error(), "check GitHub authentication") {
			t.Fatalf("expected gh auth error, got %v", err)
		}
		runner.done()
		if meta.PrePublishStatus != PublishStepPending {
			t.Fatalf("expected pre-publish not to run, got %q", meta.PrePublishStatus)
		}
	})
}
