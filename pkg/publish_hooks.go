package goversion

import (
	"context"
	"io"
	"runtime"
	"strconv"
	"strings"
)

// publishHookEnv returns the structured environment variables exposed to publish lifecycle hooks.
func publishHookEnv(meta PublishMeta, dryRun bool) []string {
	return []string{
		"GOVERSION_VERSION=" + strings.TrimPrefix(meta.Version, "v"),
		"GOVERSION_TAG=" + meta.Tag,
		"GOVERSION_COMMIT=" + meta.ReleaseCommit,
		"GOVERSION_BRANCH=" + meta.Branch,
		"GOVERSION_MODULE_PATH=" + meta.ModulePath,
		"GOVERSION_DRY_RUN=" + strconv.FormatBool(dryRun),
	}
}

// publishHookShell returns the platform shell executable and command flag for publish hooks.
func publishHookShell() (string, string) {
	if runtime.GOOS == "windows" {
		return "cmd", "/C"
	}
	return "sh", "-c"
}

// planPublishHook reports whether a publish lifecycle hook would run during a dry run.
func planPublishHook(command string) PublishStepStatus {
	if strings.TrimSpace(command) == "" {
		return PublishStepSkipped
	}
	return PublishStepPlanned
}

// runPublishHook executes a configured pre-publish or post-publish command in workDir.
func runPublishHook(ctx context.Context, stage, command, workDir string, meta PublishMeta, runner publishCommandRunner, progress io.Writer) (PublishStepStatus, error) {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return PublishStepSkipped, nil
	}
	if err := ctx.Err(); err != nil {
		return PublishStepPending, err
	}

	publishProgress(progress, "Running "+stage+" hook")
	shell, flag := publishHookShell()
	output, err := runner.Run(ctx, workDir, publishHookEnv(meta, false), shell, flag, trimmed)
	if err != nil {
		return PublishStepPending, publishCommandError("run "+stage+" hook", output, err, shell, flag, trimmed)
	}
	return PublishStepCompleted, nil
}
