package goversion

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestPublishHooksLifecycleAndEnv(t *testing.T) {
	dir := writePublishFixture(t, "example.com/acme/tool/v2", "2.1.0")
	head := "0123456789abcdef0123456789abcdef01234567"
	tag := "v2.1.0"
	remoteURL := "git@github.com:acme/tool.git"
	shell, shellFlag := publishHookShell()
	wantEnv := []string{
		"GOVERSION_VERSION=2.1.0",
		"GOVERSION_TAG=v2.1.0",
		"GOVERSION_COMMIT=" + head,
		"GOVERSION_BRANCH=main",
		"GOVERSION_MODULE_PATH=example.com/acme/tool/v2",
		"GOVERSION_DRY_RUN=false",
	}

	runner := preflightRunnerWithRefs(t, dir, head, tag, remoteURL, "", "")
	runner.commands = append(runner.commands,
		publishTestCommand{name: shell, args: []string{shellFlag, "go test ./..."}, env: wantEnv},
		publishTestCommand{name: "git", args: []string{"push", "--atomic", "origin", "HEAD:refs/heads/main", "refs/tags/" + tag + ":refs/tags/" + tag}},
		remoteTagCommand(tag, head),
		remoteBranchCommand(head),
		publishTestCommand{name: "gh", args: []string{"auth", "status", "--hostname", "github.com"}},
		publishTestCommand{name: "gh", args: []string{"repo", "view", remoteURL, "--json", "nameWithOwner", "--jq", ".nameWithOwner"}, out: "acme/tool\n"},
		publishTestCommand{name: "gh", args: []string{"release", "view", tag, "--repo", "github.com/acme/tool", "--json", "url,isDraft,isImmutable,assets"}, out: "release not found\n", err: errors.New("not found")},
		publishTestCommand{name: "gh", args: []string{"release", "create", tag, "--verify-tag", "--generate-notes", "--title", tag, "--repo", "github.com/acme/tool", "--draft"}, out: "https://github.com/acme/tool/releases/tag/" + tag + "\n"},
		publishTestCommand{name: "gh", args: []string{"release", "edit", tag, "--repo", "github.com/acme/tool", "--draft=false", "--verify-tag"}, out: "https://github.com/acme/tool/releases/tag/" + tag + "\n"},
		publishTestCommand{name: "go", args: []string{"mod", "download", "-json", "example.com/acme/tool/v2@" + tag}, env: []string{"GOWORK=off", "GOSUMDB=off", "GOPROXY=https://proxy.golang.org"}, out: "{\"Path\":\"example.com/acme/tool/v2\",\"Version\":\"" + tag + "\"}\n"},
		publishTestCommand{name: shell, args: []string{shellFlag, "./scripts/notify.sh"}, env: wantEnv},
	)

	var progress bytes.Buffer
	meta, err := publish(context.Background(), PublishOptions{
		WorkDir:     dir,
		PrePublish:  "go test ./...",
		PostPublish: "./scripts/notify.sh",
		Progress:    &progress,
	}, runner)
	if err != nil {
		t.Fatalf("publish returned error: %v", err)
	}
	runner.done()
	assertPublishStatuses(t, meta, PublishStepCompleted, PublishStepCompleted, PublishStepCompleted, PublishStepCompleted)
	if meta.PrePublishStatus != PublishStepCompleted || meta.PostPublishStatus != PublishStepCompleted {
		t.Fatalf("unexpected hook statuses: pre=%q post=%q", meta.PrePublishStatus, meta.PostPublishStatus)
	}
	for _, want := range []string{"Running pre-publish hook", "Running post-publish hook"} {
		if !strings.Contains(progress.String(), want) {
			t.Errorf("progress output missing %q: %s", want, progress.String())
		}
	}
}

func TestPublishPrePublishFailureAbortsBeforePush(t *testing.T) {
	dir := writePublishFixture(t, "example.com/acme/tool", "1.2.3")
	head := "1111111111111111111111111111111111111111"
	tag := "v1.2.3"
	shell, shellFlag := publishHookShell()
	wantEnv := []string{
		"GOVERSION_VERSION=1.2.3",
		"GOVERSION_TAG=v1.2.3",
		"GOVERSION_COMMIT=" + head,
		"GOVERSION_BRANCH=main",
		"GOVERSION_MODULE_PATH=example.com/acme/tool",
		"GOVERSION_DRY_RUN=false",
	}

	runner := preflightRunnerWithRefs(t, dir, head, tag, "git@github.com:acme/tool.git", "", "")
	runner.commands = append(runner.commands,
		publishTestCommand{name: shell, args: []string{shellFlag, "exit 1"}, env: wantEnv, out: "tests failed\n", err: errors.New("exit 1")},
	)

	meta, err := publish(context.Background(), PublishOptions{
		WorkDir:     dir,
		PrePublish:  "exit 1",
		PostPublish: "echo should-not-run",
	}, runner)
	if err == nil || !strings.Contains(err.Error(), "run pre-publish hook") || !strings.Contains(err.Error(), "tests failed") {
		t.Fatalf("expected pre-publish failure, got %v", err)
	}
	runner.done()
	if meta.BranchStatus != PublishStepPlanned || meta.TagStatus != PublishStepPlanned {
		t.Fatalf("expected git refs to remain unpushed, got branch=%q tag=%q", meta.BranchStatus, meta.TagStatus)
	}
	if meta.PostPublishStatus != PublishStepPending {
		t.Fatalf("expected post-publish to remain pending, got %q", meta.PostPublishStatus)
	}
}

func TestPublishDryRunPlansHooksWithoutExecuting(t *testing.T) {
	dir := writePublishFixture(t, "example.com/acme/tool", "1.2.3")
	head := "2222222222222222222222222222222222222222"
	tag := "v1.2.3"
	runner := preflightRunnerWithRefs(t, dir, head, tag, "git@github.com:acme/tool.git", head, head)

	meta, err := publish(context.Background(), PublishOptions{
		WorkDir:     dir,
		DryRun:      true,
		NoRelease:   true,
		NoProxy:     true,
		PrePublish:  "echo pre",
		PostPublish: "echo post",
	}, runner)
	if err != nil {
		t.Fatalf("dry run returned error: %v", err)
	}
	runner.done()
	if meta.PrePublishStatus != PublishStepPlanned || meta.PostPublishStatus != PublishStepPlanned {
		t.Fatalf("expected planned hook statuses, got pre=%q post=%q", meta.PrePublishStatus, meta.PostPublishStatus)
	}
}

func TestRunPublishHookRealShellExecution(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell test uses POSIX shell syntax")
	}

	dir := t.TempDir()
	outFile := filepath.Join(dir, "env.txt")
	var progress bytes.Buffer
	runner := execPublishCommandRunner{timeout: 10 * time.Second, output: &progress}
	meta := PublishMeta{
		ModulePath:    "example.com/acme/tool",
		Version:       "v1.2.3",
		Tag:           "v1.2.3",
		ReleaseCommit: "abcdef0123456789abcdef0123456789abcdef01",
		Branch:        "main",
	}

	cmd := `printf '%s|%s|%s|%s|%s|%s\n' "$GOVERSION_VERSION" "$GOVERSION_TAG" "$GOVERSION_COMMIT" "$GOVERSION_BRANCH" "$GOVERSION_MODULE_PATH" "$GOVERSION_DRY_RUN" > env.txt && echo hook-ran`
	status, err := runPublishHook(context.Background(), "pre-publish", cmd, dir, meta, runner, &progress)
	if err != nil {
		t.Fatalf("runPublishHook returned error: %v", err)
	}
	if status != PublishStepCompleted {
		t.Fatalf("got status %q, want %q", status, PublishStepCompleted)
	}
	data, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	want := "1.2.3|v1.2.3|abcdef0123456789abcdef0123456789abcdef01|main|example.com/acme/tool|false\n"
	if string(data) != want {
		t.Fatalf("got env output %q, want %q", string(data), want)
	}
	if !strings.Contains(progress.String(), "hook-ran") {
		t.Fatalf("expected streamed hook output in progress, got %q", progress.String())
	}
}
