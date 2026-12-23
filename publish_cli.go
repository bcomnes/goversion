package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	goversion "github.com/bcomnes/goversion/v2/pkg"
)

// runPublishCommand parses publish flags, runs publication, and reports its result.
func runPublishCommand(arguments []string, output, errorOutput io.Writer) int {
	flags := flag.NewFlagSet("goversion publish", flag.ContinueOnError)
	flags.SetOutput(errorOutput)
	configPath := flags.String("config", "", "Path to a goversion JSON config file (defaults to .config/goversion.json, goversion.json, or .goversion.json)")
	versionFile := flags.String("version-file", "./version.go", "Path to the Go file containing the published version")
	workDir := flags.String("workdir", ".", "Go module working directory")
	tag := flags.String("tag", "", "Publish this exact local release tag without pushing the current branch")
	remote := flags.String("remote", "origin", "Git remote to publish to")
	proxy := flags.String("proxy", "https://proxy.golang.org", "Go module proxy to seed after publishing")
	timeout := flags.Duration("timeout", 2*time.Minute, "Maximum duration of each external command; use a negative duration to disable")
	prePublish := flags.String("pre-publish", "", "Shell command to execute after preflight validation and before pushing Git refs")
	postPublish := flags.String("post-publish", "", "Shell command to execute after publishing completes")
	stageRelease := flags.Bool("stage-release", false, "Upload assets to a draft without publishing the release")
	finalizeRelease := flags.Bool("finalize-release", false, "Publish an existing draft without uploading assets or running pre-publish")
	var expectedAssets arrayFlags
	flags.Var(&expectedAssets, "expected-release-asset", "Exact uploaded asset name required before finalization. May be repeated.")
	var releaseAssets arrayFlags
	flags.Var(&releaseAssets, "release-asset", "File path or glob pattern to upload to the GitHub Release. May be repeated.")
	releaseAssetsDir := flags.String("release-assets-dir", "", "Directory of regular files to upload to the GitHub Release")
	dryRun := flags.Bool("dry", false, "Validate preconditions and preview publishing without executing hooks or changing remote state")
	noProxy := flags.Bool("no-proxy", false, "Push and create the GitHub release without seeding a Go module proxy")
	noRelease := flags.Bool("no-release", false, "Push and seed the Go proxy without creating a GitHub Release or uploading assets")
	majorBranch := flags.Bool("major-branch", false, "Create or advance the moving vN branch after all other publish steps succeed")
	help := flags.Bool("help", false, "Show publish help and exit")
	flags.Usage = func() { printPublishUsage(flags.Output(), flags) }

	if err := flags.Parse(arguments); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if *help {
		printPublishUsage(output, flags)
		return 0
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(errorOutput, "Error: goversion publish does not accept positional arguments")
		printPublishUsage(errorOutput, flags)
		return 2
	}

	setFlags := visitedFlags(flags)
	if setFlags["tag"] && *tag == "" {
		fmt.Fprintln(errorOutput, "Error: -tag requires a non-empty local tag name")
		return 2
	}
	searchDir := "."
	if setFlags["workdir"] {
		searchDir = *workDir
	}
	cfg, loadedConfigPath, err := loadCLIConfig(searchDir, *configPath, setFlags["config"])
	if err != nil {
		fmt.Fprintln(errorOutput, "Error:", err)
		return 1
	}

	uploadReporter := newReleaseAssetUploadReporter(errorOutput)
	options := goversion.PublishOptions{
		Tag:                   *tag,
		WorkDir:               *workDir,
		VersionFile:           *versionFile,
		Remote:                *remote,
		Proxy:                 *proxy,
		DryRun:                *dryRun,
		NoProxy:               *noProxy,
		NoRelease:             *noRelease,
		StageRelease:          *stageRelease,
		FinalizeRelease:       *finalizeRelease,
		ExpectedReleaseAssets: expectedAssets,
		MajorBranch:           *majorBranch,
		PrePublish:            *prePublish,
		PostPublish:           *postPublish,
		ReleaseAssets:         releaseAssets,
		ReleaseAssetsDir:      *releaseAssetsDir,
		Timeout:               *timeout,
		Progress:              uploadReporter,
		OnReleaseAssetUpload:  uploadReporter.report,
	}
	if err := applyPublishConfig(&options, cfg, loadedConfigPath, setFlags); err != nil {
		fmt.Fprintln(errorOutput, "Error:", err)
		return 1
	}

	assetsConfigured := !options.FinalizeRelease && (len(options.ReleaseAssets) > 0 || strings.TrimSpace(options.ReleaseAssetsDir) != "")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	meta, err := goversion.PublishContext(ctx, options)
	if err != nil {
		fmt.Fprintln(errorOutput, "Error:", err)
		return 1
	}
	for _, warning := range meta.Warnings {
		fmt.Fprintln(errorOutput, "Warning:", warning)
	}

	if options.DryRun {
		fmt.Fprintln(output, "Publish dry run successful; no remote state was changed.")
	} else if options.StageRelease {
		fmt.Fprintln(output, "GitHub release staged successfully!")
	} else {
		fmt.Fprintln(output, "Go module published successfully!")
	}
	fmt.Fprintf(output, "Module:  %s\n", meta.ModulePath)
	fmt.Fprintf(output, "Version: %s\n", meta.Version)
	fmt.Fprintf(output, "Tag:     %s\n", meta.Tag)
	fmt.Fprintf(output, "Commit:  %s\n", meta.ReleaseCommit)
	fmt.Fprintf(output, "Remote:  %s\n", meta.Remote)
	printHookStep(output, "Pre", meta.PrePublishStatus, options.PrePublish)
	printPublishStep(output, "Branch", meta.BranchStatus, "publish branch", "published", "already current")
	printPublishStep(output, "Tag", meta.TagStatus, "publish tag", "published", "already current")
	printReleaseStep(output, meta, options.StageRelease)
	printReleaseAssetsStep(output, meta, assetsConfigured)
	printProxyStep(output, meta, options.Proxy)
	printPublishStep(output, "Major", meta.MajorBranchStatus, "publish "+meta.MajorBranch, "published "+meta.MajorBranch, meta.MajorBranch+" already current")
	printHookStep(output, "Post", meta.PostPublishStatus, options.PostPublish)
	return 0
}

type releaseAssetUploadReporter struct {
	output         io.Writer
	interactive    bool
	mu             sync.Mutex
	spinnerVisible bool
	partialLine    bool
	stop           func()
}

// newReleaseAssetUploadReporter enables animation when stderr is a terminal device.
func newReleaseAssetUploadReporter(output io.Writer) *releaseAssetUploadReporter {
	reporter := &releaseAssetUploadReporter{output: output}
	if file, ok := output.(*os.File); ok && os.Getenv("TERM") != "dumb" {
		info, err := file.Stat()
		reporter.interactive = err == nil && info.Mode()&os.ModeCharDevice != 0
	}
	return reporter
}

// Write serializes command output and upload status lines to stderr.
func (reporter *releaseAssetUploadReporter) Write(data []byte) (int, error) {
	reporter.mu.Lock()
	defer reporter.mu.Unlock()
	reporter.clearSpinner()
	n, err := reporter.output.Write(data)
	if n > 0 {
		reporter.partialLine = data[n-1] != '\n'
	}
	return n, err
}

// clearSpinner erases the transient frame while the caller holds mu.
func (reporter *releaseAssetUploadReporter) clearSpinner() {
	if reporter.spinnerVisible {
		fmt.Fprint(reporter.output, "\r \r")
		reporter.spinnerVisible = false
	}
}

// showSpinner draws a frame only when it can be erased without touching command output.
func (reporter *releaseAssetUploadReporter) showSpinner(frame byte) {
	reporter.mu.Lock()
	defer reporter.mu.Unlock()
	if !reporter.partialLine {
		fmt.Fprintf(reporter.output, "\r%c", frame)
		reporter.spinnerVisible = true
	}
}

// report displays upload status with a terminal spinner or periodic log lines.
func (reporter *releaseAssetUploadReporter) report(event goversion.ReleaseAssetUploadProgress) {
	count := event.AssetCount
	if event.Done {
		reporter.stop()
		if event.Err == nil {
			fmt.Fprintf(reporter, "==> Uploaded %d GitHub Release %s\n", count, pluralizeAsset(count))
		}
		return
	}

	fmt.Fprintf(reporter, "==> Uploading %d GitHub Release %s...\n", count, pluralizeAsset(count))
	started := time.Now()
	interval := 5 * time.Second
	if reporter.interactive {
		interval = 120 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		const frames = `|/-\`
		frame := 0
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if reporter.interactive {
					reporter.showSpinner(frames[frame])
					frame = (frame + 1) % len(frames)
				} else {
					fmt.Fprintf(reporter, "==> Still uploading %d GitHub Release %s (%s elapsed)...\n", count, pluralizeAsset(count), time.Since(started).Truncate(time.Second))
				}
			}
		}
	}()
	reporter.stop = func() {
		ticker.Stop()
		close(stop)
		<-stopped
		reporter.mu.Lock()
		defer reporter.mu.Unlock()
		reporter.clearSpinner()
	}
}

// applyPublishConfig fills unset publish CLI options from a loaded repository config.
func applyPublishConfig(options *goversion.PublishOptions, cfg goversion.Config, configPath string, setFlags map[string]bool) error {
	if !setFlags["workdir"] && cfg.WorkDir != "" {
		options.WorkDir = resolveConfigWorkDir(configPath, cfg.WorkDir)
	}
	if !setFlags["version-file"] && cfg.VersionFile != "" {
		options.VersionFile = cfg.VersionFile
	}
	if !setFlags["remote"] && cfg.Publish.Remote != "" {
		options.Remote = cfg.Publish.Remote
	}
	if !setFlags["proxy"] && cfg.Publish.Proxy != "" {
		options.Proxy = cfg.Publish.Proxy
	}
	if !setFlags["timeout"] && strings.TrimSpace(cfg.Publish.Timeout) != "" {
		parsedTimeout, err := time.ParseDuration(cfg.Publish.Timeout)
		if err != nil {
			return err
		}
		options.Timeout = parsedTimeout
	}
	if !setFlags["no-proxy"] && cfg.Publish.NoProxy != nil {
		options.NoProxy = *cfg.Publish.NoProxy
	}
	if !setFlags["no-release"] && cfg.Publish.NoRelease != nil {
		options.NoRelease = *cfg.Publish.NoRelease
	}
	if !setFlags["major-branch"] && cfg.Publish.MajorBranch != nil {
		options.MajorBranch = *cfg.Publish.MajorBranch
	}
	if !setFlags["pre-publish"] && cfg.Publish.PrePublish != "" {
		options.PrePublish = cfg.Publish.PrePublish
	}
	if !setFlags["post-publish"] && cfg.Publish.PostPublish != "" {
		options.PostPublish = cfg.Publish.PostPublish
	}
	if setFlags["release-asset"] {
		options.ReleaseAssets = normalizeRepeatableFlag(options.ReleaseAssets)
	} else if len(cfg.Publish.ReleaseAssets) > 0 {
		options.ReleaseAssets = append([]string(nil), cfg.Publish.ReleaseAssets...)
	}
	if !setFlags["release-assets-dir"] && cfg.Publish.ReleaseAssetsDir != "" {
		options.ReleaseAssetsDir = cfg.Publish.ReleaseAssetsDir
	}
	return nil
}

// printPublishStep formats the status of a Git publication step.
func printPublishStep(output io.Writer, label string, status goversion.PublishStepStatus, planned, completed, reused string) {
	detail := string(status)
	switch status {
	case goversion.PublishStepPlanned:
		detail = "would " + planned
	case goversion.PublishStepCompleted:
		detail = completed
	case goversion.PublishStepReused:
		detail = reused
	case goversion.PublishStepSkipped:
		detail = "skipped"
	}
	fmt.Fprintf(output, "%-8s %s\n", label+":", detail)
}

// printReleaseStep reports whether the GitHub Release was planned, created, reused, or skipped.
func printReleaseStep(output io.Writer, meta goversion.PublishMeta, staging bool) {
	detail := string(meta.ReleaseStatus)
	switch meta.ReleaseStatus {
	case goversion.PublishStepPlanned:
		detail = "would publish through gh"
		if staging {
			detail = "would create a draft through gh"
		} else if meta.ReleaseURL != "" {
			detail = "would publish draft at " + meta.ReleaseURL
		}
	case goversion.PublishStepCompleted:
		detail = "published at " + meta.ReleaseURL
		if staging {
			detail = "draft created at " + meta.ReleaseURL
		}
	case goversion.PublishStepReused:
		detail = "already exists at " + meta.ReleaseURL
		if staging {
			detail = "reused draft at " + meta.ReleaseURL
		}
	case goversion.PublishStepSkipped:
		detail = "skipped"
	}
	fmt.Fprintf(output, "%-8s %s\n", "Release:", detail)
}

// printProxyStep reports proxy seeding status and the resulting documentation URL.
func printProxyStep(output io.Writer, meta goversion.PublishMeta, proxy string) {
	if proxy == "" {
		proxy = "https://proxy.golang.org"
	}
	detail := string(meta.ProxyStatus)
	switch meta.ProxyStatus {
	case goversion.PublishStepPlanned:
		detail = "would seed " + proxy
	case goversion.PublishStepCompleted:
		detail = "seeded " + proxy
	case goversion.PublishStepSkipped:
		detail = "skipped"
	}
	fmt.Fprintf(output, "%-8s %s\n", "Proxy:", detail)
	if meta.ProxyStatus != goversion.PublishStepSkipped {
		fmt.Fprintf(output, "%-8s https://pkg.go.dev/%s@%s\n", "Docs:", meta.ModulePath, meta.Version)
	}
}

// printHookStep reports the status of a configured pre-publish or post-publish hook.
func printHookStep(output io.Writer, label string, status goversion.PublishStepStatus, command string) {
	if status == goversion.PublishStepSkipped {
		return
	}
	detail := string(status)
	switch status {
	case goversion.PublishStepPlanned:
		detail = "would run " + strings.TrimSpace(command)
	case goversion.PublishStepCompleted:
		detail = "completed"
	}
	fmt.Fprintf(output, "%-8s %s\n", label+":", detail)
}

// printReleaseAssetsStep reports planned, uploaded, or skipped release assets when configured.
func printReleaseAssetsStep(output io.Writer, meta goversion.PublishMeta, configured bool) {
	if !configured {
		return
	}
	switch meta.ReleaseAssetsStatus {
	case goversion.PublishStepPlanned:
		if len(meta.ReleaseAssets) == 0 {
			fmt.Fprintf(output, "%-8s %s\n", "Assets:", "would upload matching assets")
			return
		}
		fmt.Fprintf(output, "%-8s would upload %d %s\n", "Assets:", len(meta.ReleaseAssets), pluralizeAsset(len(meta.ReleaseAssets)))
		for _, asset := range meta.ReleaseAssets {
			fmt.Fprintf(output, "  %s\n", asset)
		}
	case goversion.PublishStepCompleted, goversion.PublishStepReused:
		action := "uploaded"
		if meta.ReleaseAssetsStatus == goversion.PublishStepReused {
			action = "verified"
			if len(meta.ReleaseAssets) == 0 {
				fmt.Fprintf(output, "%-8s no local files to verify; immutable assets cannot be replaced\n", "Assets:")
				return
			}
		}
		fmt.Fprintf(output, "%-8s %s %d %s\n", "Assets:", action, len(meta.ReleaseAssets), pluralizeAsset(len(meta.ReleaseAssets)))
		for _, asset := range meta.ReleaseAssets {
			fmt.Fprintf(output, "  %s\n", asset)
		}
	case goversion.PublishStepSkipped:
		fmt.Fprintf(output, "%-8s %s\n", "Assets:", "skipped")
	default:
		fmt.Fprintf(output, "%-8s %s\n", "Assets:", string(meta.ReleaseAssetsStatus))
	}
}

// pluralizeAsset returns "asset" or "assets" based on count.
func pluralizeAsset(count int) string {
	if count == 1 {
		return "asset"
	}
	return "assets"
}

// printPublishUsage writes help for the publish subcommand.
func printPublishUsage(output io.Writer, flags *flag.FlagSet) {
	fmt.Fprintln(output, `Usage:
  goversion publish [options]

Publishes an existing goversion commit and tag as a Go module.
The command validates local and remote preconditions, optionally runs -pre-publish, atomically publishes incomplete Git refs, creates or reuses a GitHub Release through gh when available, optionally uploads release assets, seeds the Go module proxy, and optionally runs -post-publish.
With -tag, it reads release metadata from the tagged commit and does not push the current branch.
Hooks and release assets still use the configured working directory.
With -major-branch (incompatible with -tag), it creates or advances the moving vN branch used by GitHub Actions after the release and proxy steps succeed.

With -dry, goversion publish acts as a fail-early preflight check: it exits non-zero on any local or remote precondition failure without executing hooks or mutating remote state.
Hook commands receive GOVERSION_VERSION, GOVERSION_TAG, GOVERSION_COMMIT, GOVERSION_BRANCH, GOVERSION_MODULE_PATH, and GOVERSION_DRY_RUN.

Run goversion <version-bump>, validate the local release, then run goversion publish.

Options:`)
	flags.SetOutput(output)
	flags.PrintDefaults()
}
