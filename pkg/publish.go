package goversion

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

const (
	defaultPublishRemote    = "origin"
	defaultPublishProxy     = "https://proxy.golang.org"
	defaultPublishTimeout   = 2 * time.Minute
	publishCommandWaitDelay = time.Second
)

// PublishStepStatus describes the state of one step in a publish operation.
type PublishStepStatus string

const (
	// PublishStepPending indicates that the step has not yet been evaluated.
	PublishStepPending PublishStepStatus = "pending"
	// PublishStepPlanned indicates that a dry run found an action would be performed.
	PublishStepPlanned PublishStepStatus = "planned"
	// PublishStepCompleted indicates that Publish performed the action successfully.
	PublishStepCompleted PublishStepStatus = "completed"
	// PublishStepReused indicates that the required remote state already existed.
	PublishStepReused PublishStepStatus = "reused"
	// PublishStepSkipped indicates that the step was disabled or unavailable.
	PublishStepSkipped PublishStepStatus = "skipped"
)

// PublishOptions configures a Go module publish operation.
type PublishOptions struct {
	// WorkDir is the directory from which to locate go.mod and run commands.
	// It defaults to the current directory.
	WorkDir string
	// VersionFile contains the version to publish and defaults to ./version.go within WorkDir.
	VersionFile string
	// Remote is the Git remote to publish to and defaults to origin.
	Remote string
	// Proxy is the Go module proxy to seed and defaults to https://proxy.golang.org.
	Proxy string
	// DryRun performs all local and remote preflight checks without publishing.
	DryRun bool
	// NoProxy skips Go module proxy seeding.
	NoProxy bool
	// NoRelease skips GitHub Release creation and release asset uploads.
	NoRelease bool
	// MajorBranch publishes a moving vN branch for GitHub Action consumers.
	MajorBranch bool
	// PrePublish is an optional shell command run after preflight validation and before pushing Git refs.
	// It receives GOVERSION_VERSION, GOVERSION_TAG, GOVERSION_COMMIT, GOVERSION_BRANCH,
	// GOVERSION_MODULE_PATH, and GOVERSION_DRY_RUN in its environment.
	// It is planned rather than executed during a dry run.
	PrePublish string
	// PostPublish is an optional shell command run after publishing completes.
	// It receives the same GOVERSION_* environment variables as PrePublish.
	// It is planned rather than executed during a dry run.
	PostPublish string
	// ReleaseAssets lists optional file paths or glob patterns uploaded to the GitHub Release via gh.
	// Relative paths are resolved against WorkDir.
	ReleaseAssets []string
	// ReleaseAssetsDir is an optional directory whose regular files are uploaded to the GitHub Release via gh.
	// Relative paths are resolved against WorkDir.
	ReleaseAssetsDir string
	// Timeout limits each external git, gh, go, and hook command.
	// It defaults to two minutes. A negative value disables the timeout.
	Timeout time.Duration
	// Progress receives status messages and live stdout and stderr from external commands.
	// Writes are best effort. It may be nil to disable progress and command output.
	Progress io.Writer
}

// PublishMeta describes the module release and the state of each publish step.
type PublishMeta struct {
	// ModulePath is the module directive read from go.mod.
	ModulePath string
	// Version is the published semantic version with a leading v prefix.
	Version string
	// Tag is the local and remote Git tag for Version.
	Tag string
	// HeadCommit is the commit identified by Tag.
	HeadCommit string
	// Branch is the current local branch published to Remote.
	Branch string
	// Remote is the Git remote used for publication.
	Remote string
	// MajorBranch is the moving major-version branch derived from Version, such as v2.
	MajorBranch string
	// PrePublishStatus describes whether the pre-publish hook was planned, completed, or skipped.
	PrePublishStatus PublishStepStatus
	// BranchStatus describes whether the remote branch was planned, completed, or reused.
	BranchStatus PublishStepStatus
	// TagStatus describes whether the remote tag was planned, completed, or reused.
	TagStatus PublishStepStatus
	// ReleaseStatus describes whether the GitHub Release was planned, completed, reused, or skipped.
	ReleaseStatus PublishStepStatus
	// ReleaseAssetsStatus describes whether GitHub Release asset upload was planned, completed, or skipped.
	ReleaseAssetsStatus PublishStepStatus
	// ProxyStatus describes whether proxy seeding was planned, completed, or skipped.
	ProxyStatus PublishStepStatus
	// MajorBranchStatus describes whether the moving major branch was planned, completed, reused, or skipped.
	MajorBranchStatus PublishStepStatus
	// PostPublishStatus describes whether the post-publish hook was planned, completed, or skipped.
	PostPublishStatus PublishStepStatus
	// ReleaseURL is the URL of the created or reused GitHub Release.
	ReleaseURL string
	// ReleaseAssets lists the resolved asset paths planned for upload or uploaded to the GitHub Release.
	ReleaseAssets []string
	// Warnings contains non-fatal conditions encountered while publishing.
	Warnings []string
}

type publishCommandRunner interface {
	Run(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error)
	RunCaptured(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error)
	LookPath(name string) (string, error)
	TempDir(pattern string) (string, error)
	Sleep(ctx context.Context, duration time.Duration) error
}

type execPublishCommandRunner struct {
	timeout time.Duration
	output  io.Writer
}

type publishCommandOutput struct {
	captured bytes.Buffer
	streamed io.Writer
}

// Write captures command output and optionally mirrors it to the progress writer.
func (output *publishCommandOutput) Write(data []byte) (int, error) {
	_, _ = output.captured.Write(data)
	if output.streamed != nil {
		_, _ = output.streamed.Write(data)
	}
	return len(data), nil
}

// Run executes a command while streaming and capturing its combined output.
func (runner execPublishCommandRunner) Run(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error) {
	return runner.run(ctx, dir, env, runner.output, name, args...)
}

// RunCaptured executes a command without streaming its captured output.
func (runner execPublishCommandRunner) RunCaptured(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error) {
	return runner.run(ctx, dir, env, nil, name, args...)
}

// run applies the configured cancellation, timeout, environment, and output handling.
func (runner execPublishCommandRunner) run(parent context.Context, dir string, env []string, streamed io.Writer, name string, args ...string) ([]byte, error) {
	if parent == nil {
		parent = context.Background()
	}
	ctx := parent
	cancel := func() {}
	if runner.timeout > 0 {
		ctx, cancel = context.WithTimeout(parent, runner.timeout)
	}
	defer cancel()

	output := publishCommandOutput{streamed: streamed}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout = &output
	cmd.Stderr = &output
	cmd.WaitDelay = publishCommandWaitDelay
	err := cmd.Run()
	if parentErr := parent.Err(); parentErr != nil {
		return output.captured.Bytes(), parentErr
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return output.captured.Bytes(), fmt.Errorf("command timed out after %s: %w", runner.timeout, ctxErr)
	}
	return output.captured.Bytes(), err
}

// LookPath resolves an executable using the process search path.
func (execPublishCommandRunner) LookPath(name string) (string, error) {
	return exec.LookPath(name)
}

// TempDir creates an isolated temporary directory for publication work.
func (execPublishCommandRunner) TempDir(pattern string) (string, error) {
	return os.MkdirTemp("", pattern)
}

// Sleep waits for duration or returns early when ctx is canceled.
func (execPublishCommandRunner) Sleep(ctx context.Context, duration time.Duration) error {
	if ctx == nil {
		ctx = context.Background()
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Publish publishes an existing version commit and tag as a Go module release.
//
// Publish validates the selected module, clean worktree, current branch,
// local version tag at HEAD, and remote refs before running any hooks or changing
// remote state. With DryRun enabled, Publish acts as a fail-early preflight check
// that returns a non-zero error on any local or remote precondition failure without
// executing hooks or mutating remote state.
//
// When publishing, Publish optionally runs PrePublish, pushes only incomplete
// Git refs, creates or reuses a GitHub Release through gh, optionally uploads
// release assets with --clobber, seeds the configured Go module proxy, optionally
// updates the moving major branch, and optionally runs PostPublish. Missing or
// unauthenticated gh support produces a warning and skips the GitHub Release and
// asset upload. Retrying Publish after a failure reuses completed Git refs and an
// existing GitHub Release before continuing.
func Publish(options PublishOptions) (PublishMeta, error) {
	return PublishContext(context.Background(), options)
}

// PublishContext behaves like Publish and cancels active external commands when ctx is done.
func PublishContext(ctx context.Context, options PublishOptions) (PublishMeta, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := options.Timeout
	if timeout == 0 {
		timeout = defaultPublishTimeout
	}
	return publish(ctx, options, execPublishCommandRunner{timeout: timeout, output: options.Progress})
}

// publish coordinates publication using an injectable command runner.
func publish(ctx context.Context, options PublishOptions, runner publishCommandRunner) (PublishMeta, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	meta := PublishMeta{
		PrePublishStatus:    PublishStepPending,
		BranchStatus:        PublishStepPending,
		TagStatus:           PublishStepPending,
		ReleaseStatus:       PublishStepPending,
		ReleaseAssetsStatus: PublishStepPending,
		ProxyStatus:         PublishStepPending,
		MajorBranchStatus:   PublishStepPending,
		PostPublishStatus:   PublishStepPending,
	}
	if err := ctx.Err(); err != nil {
		return meta, err
	}

	publishProgress(options.Progress, "Validating module and version")

	workDir := options.WorkDir
	if workDir == "" {
		workDir = "."
	}
	workDir, err := filepath.Abs(workDir)
	if err != nil {
		return meta, fmt.Errorf("resolve work directory: %w", err)
	}
	if info, err := os.Stat(workDir); err != nil {
		return meta, fmt.Errorf("stat work directory %q: %w", workDir, err)
	} else if !info.IsDir() {
		return meta, fmt.Errorf("work directory %q is not a directory", workDir)
	}

	remote := options.Remote
	if remote == "" {
		remote = defaultPublishRemote
	}
	proxy := options.Proxy
	if proxy == "" {
		proxy = defaultPublishProxy
	}
	meta.Remote = remote

	modPath, modulePath, err := findAndParseGoMod(workDir)
	if err != nil {
		return meta, err
	}
	meta.ModulePath = modulePath

	versionFile := options.VersionFile
	if versionFile == "" {
		versionFile = "./version.go"
	}
	if !filepath.IsAbs(versionFile) {
		versionFile = filepath.Join(workDir, versionFile)
	}
	version, err := readPublishVersion(versionFile)
	if err != nil {
		return meta, err
	}
	if !strings.HasPrefix(version, "v") {
		version = "v" + version
	}
	if !semver.IsValid(version) {
		return meta, fmt.Errorf("version %q from %q is not valid semantic versioning", version, versionFile)
	}
	if err := validateModuleMajor(modulePath, version); err != nil {
		return meta, err
	}
	meta.Version = version
	meta.MajorBranch = semver.Major(version)

	publishProgress(options.Progress, "Inspecting local and remote Git state")
	gitState, err := inspectPublishGit(ctx, workDir, modPath, &meta, runner)
	if err != nil {
		return meta, err
	}
	if err := inspectPublishMajorBranch(ctx, workDir, &meta, &gitState, runner, options.MajorBranch); err != nil {
		return meta, err
	}

	assetsConfigured := hasConfiguredReleaseAssets(options)
	if options.DryRun {
		publishProgress(options.Progress, "Validating Git ref publication (dry run)")
		if err := validatePublishGitRefs(ctx, workDir, &meta, gitState, runner); err != nil {
			return meta, err
		}
		meta.PrePublishStatus = planPublishHook(options.PrePublish)
		if err := publishGitHubRelease(ctx, workDir, gitState.remoteURL, &meta, runner, githubReleaseOptions{
			disabled:         options.NoRelease,
			dryRun:           true,
			assetsConfigured: assetsConfigured,
			assetPatterns:    options.ReleaseAssets,
			assetsDir:        options.ReleaseAssetsDir,
			progress:         options.Progress,
		}); err != nil {
			return meta, err
		}
		planPublishProxy(&meta, options.NoProxy)
		if options.MajorBranch {
			publishProgress(options.Progress, "Validating moving major branch publication (dry run)")
		} else {
			publishProgress(options.Progress, "Skipping moving major branch")
		}
		if err := publishMajorBranch(ctx, workDir, &meta, gitState, runner, true, options.MajorBranch); err != nil {
			return meta, err
		}
		meta.PostPublishStatus = planPublishHook(options.PostPublish)
		return meta, nil
	}

	if err := ctx.Err(); err != nil {
		return meta, err
	}
	githubAuthVerified := false
	if !options.NoRelease && assetsConfigured {
		publishProgress(options.Progress, "Checking GitHub CLI authentication")
		if err := preflightGitHubReleaseAuth(ctx, workDir, gitState.remoteURL, runner); err != nil {
			return meta, err
		}
		githubAuthVerified = true
	}

	if err := ctx.Err(); err != nil {
		return meta, err
	}
	meta.PrePublishStatus, err = runPublishHook(ctx, "pre-publish", options.PrePublish, workDir, meta, runner, options.Progress)
	if err != nil {
		return meta, err
	}

	if err := ctx.Err(); err != nil {
		return meta, err
	}
	var resolvedAssets []string
	if !options.NoRelease && assetsConfigured {
		resolvedAssets, _, err = resolvePublishReleaseAssets(workDir, options.ReleaseAssets, options.ReleaseAssetsDir, false)
		if err != nil {
			return meta, err
		}
	}

	if err := ctx.Err(); err != nil {
		return meta, err
	}
	publishProgress(options.Progress, "Publishing Git refs")
	if err := publishGitRefs(ctx, workDir, &meta, gitState, runner); err != nil {
		return meta, err
	}
	if err := publishGitHubRelease(ctx, workDir, gitState.remoteURL, &meta, runner, githubReleaseOptions{
		disabled:         options.NoRelease,
		dryRun:           false,
		authVerified:     githubAuthVerified,
		assetsConfigured: assetsConfigured,
		resolvedAssets:   resolvedAssets,
		progress:         options.Progress,
	}); err != nil {
		return meta, err
	}
	if options.NoProxy {
		publishProgress(options.Progress, "Skipping Go module proxy")
	} else {
		publishProgress(options.Progress, "Seeding Go module proxy")
	}
	if err := seedPublishProxy(ctx, filepath.Dir(modPath), proxy, &meta, runner, options.Progress, options.NoProxy); err != nil {
		return meta, err
	}
	if options.MajorBranch {
		publishProgress(options.Progress, "Publishing moving major branch")
	} else {
		publishProgress(options.Progress, "Skipping moving major branch")
	}
	if err := publishMajorBranch(ctx, workDir, &meta, gitState, runner, false, options.MajorBranch); err != nil {
		return meta, err
	}

	if err := ctx.Err(); err != nil {
		return meta, err
	}
	meta.PostPublishStatus, err = runPublishHook(ctx, "post-publish", options.PostPublish, workDir, meta, runner, options.Progress)
	if err != nil {
		return meta, err
	}

	return meta, nil
}

// publishProgress emits a formatted phase or retry message when output is enabled.
func publishProgress(output io.Writer, message string) {
	if output != nil {
		fmt.Fprintf(output, "==> %s...\n", message)
	}
}

// moduleVersionTag returns the canonical release tag for root and nested modules.
func moduleVersionTag(gitRoot, moduleDir, version string) (string, error) {
	return ModuleVersionTag(gitRoot, moduleDir, version)
}

// findAndParseGoMod finds the nearest go.mod and validates its module path.
func findAndParseGoMod(start string) (string, string, error) {
	dir := start
	for {
		path := filepath.Join(dir, "go.mod")
		data, err := os.ReadFile(path)
		if err == nil {
			file, err := modfile.Parse(path, data, nil)
			if err != nil {
				return "", "", fmt.Errorf("parse %q: %w", path, err)
			}
			if file.Module == nil || file.Module.Mod.Path == "" {
				return "", "", fmt.Errorf("go.mod %q has no module directive", path)
			}
			if err := module.CheckPath(file.Module.Mod.Path); err != nil {
				return "", "", fmt.Errorf("invalid module path %q: %w", file.Module.Mod.Path, err)
			}
			return path, file.Module.Mod.Path, nil
		}
		if !os.IsNotExist(err) {
			return "", "", fmt.Errorf("read %q: %w", path, err)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", "", fmt.Errorf("no go.mod found from %q or its parent directories", start)
		}
		dir = parent
	}
}

// readPublishVersion extracts the string-literal Version declaration from Go source.
func readPublishVersion(path string) (string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return "", fmt.Errorf("parse version file %q: %w", path, err)
	}
	for _, declaration := range file.Decls {
		generic, ok := declaration.(*ast.GenDecl)
		if !ok || (generic.Tok != token.VAR && generic.Tok != token.CONST) {
			continue
		}
		for _, specification := range generic.Specs {
			valueSpec, ok := specification.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for index, name := range valueSpec.Names {
				if name.Name != "Version" || index >= len(valueSpec.Values) {
					continue
				}
				literal, ok := valueSpec.Values[index].(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					return "", fmt.Errorf("Version in %q must be a string literal", path)
				}
				version, err := strconv.Unquote(literal.Value)
				if err != nil {
					return "", fmt.Errorf("parse Version in %q: %w", path, err)
				}
				return version, nil
			}
		}
	}
	return "", fmt.Errorf("Version string declaration not found in %q", path)
}

// validateModuleMajor checks that version matches the module path's major-version suffix.
func validateModuleMajor(modulePath, version string) error {
	_, pathMajor, ok := module.SplitPathVersion(modulePath)
	if !ok {
		return fmt.Errorf("module path %q has an invalid major version suffix", modulePath)
	}
	if err := module.CheckPathMajor(version, pathMajor); err != nil {
		return fmt.Errorf("version %s does not match module path %q: %w", version, modulePath, err)
	}
	return nil
}

// publishCommandError adds command and captured-output context to an execution failure.
func publishCommandError(action string, output []byte, err error, name string, args ...string) error {
	command := strings.Join(append([]string{name}, args...), " ")
	detail := strings.TrimSpace(string(output))
	if detail == "" {
		return fmt.Errorf("%s: %s failed: %w", action, command, err)
	}
	return fmt.Errorf("%s: %s failed: %w; output: %s", action, command, err, detail)
}
