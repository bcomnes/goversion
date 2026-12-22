package goversion

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type publishGitState struct {
	remoteURL          string
	remoteBranchCommit string
	remoteTagCommit    string
	remoteMajorCommit  string
	localTagObject     string // Non-empty for tag-only publication.
}

// resolveTaggedPublish pins the requested tag object and its release commit before reading metadata.
func resolveTaggedPublish(ctx context.Context, workDir string, meta *PublishMeta, runner publishCommandRunner) (string, publishGitState, error) {
	var state publishGitState
	run := func(action string, args ...string) (string, error) {
		out, err := runner.RunCaptured(ctx, workDir, nil, "git", args...)
		if err != nil {
			return "", publishCommandError(action, out, err, "git", args...)
		}
		return strings.TrimSpace(string(out)), nil
	}
	ref := "refs/tags/" + meta.Tag
	if _, err := run("validate local tag name", "check-ref-format", ref); err != nil {
		return "", state, err
	}
	root, err := run("find git repository root", "rev-parse", "--show-toplevel")
	if err != nil {
		return "", state, err
	}
	meta.HeadCommit, err = run("resolve HEAD", "rev-parse", "--verify", "HEAD")
	if err != nil {
		return "", state, err
	}
	state.localTagObject, err = run("resolve local tag "+meta.Tag, "show-ref", "--verify", "--hash", ref)
	if err != nil {
		return "", state, err
	}
	meta.ReleaseCommit, err = run("resolve release commit for "+meta.Tag, "rev-parse", "--verify", state.localTagObject+"^{commit}")
	return root, state, err
}

// taggedPublishReader reads regular files by repository-relative path from a pinned commit.
func taggedPublishReader(ctx context.Context, root, commit string, runner publishCommandRunner) func(string) ([]byte, error) {
	return func(path string) ([]byte, error) {
		rel, err := filepath.Rel(root, path)
		if err != nil || !filepath.IsLocal(rel) {
			return nil, fmt.Errorf("path %q is outside Git repository %q", path, root)
		}
		rel = filepath.ToSlash(rel)
		args := []string{"--literal-pathspecs", "ls-tree", "--full-tree", "-z", commit, "--", rel}
		out, err := runner.RunCaptured(ctx, root, nil, "git", args...)
		if err != nil {
			return nil, publishCommandError("inspect tagged file "+rel, out, err, "git", args...)
		}
		if len(out) == 0 {
			return nil, os.ErrNotExist
		}
		entry, name, _ := strings.Cut(strings.TrimSuffix(string(out), "\x00"), "\t")
		fields := strings.Fields(entry)
		if name != rel || len(fields) != 3 || (fields[0] != "100644" && fields[0] != "100755") || fields[1] != "blob" {
			return nil, fmt.Errorf("%q is not a regular file at release commit %s", rel, commit)
		}
		args = []string{"cat-file", "blob", fields[2]}
		out, err = runner.RunCaptured(ctx, root, nil, "git", args...)
		if err != nil {
			return nil, publishCommandError("read tagged file "+rel, out, err, "git", args...)
		}
		return out, nil
	}
}

// inspectPublishGit validates local Git state and records the corresponding remote refs.
func inspectPublishGit(ctx context.Context, workDir, modPath string, meta *PublishMeta, runner publishCommandRunner) (publishGitState, error) {
	var state publishGitState

	if output, err := runner.Run(ctx, workDir, nil, "git", "status", "--porcelain"); err != nil {
		return state, publishCommandError("inspect git worktree", output, err, "git", "status", "--porcelain")
	} else if strings.TrimSpace(string(output)) != "" {
		return state, fmt.Errorf("git worktree is not clean; commit or stash changes before publishing:\n%s", strings.TrimSpace(string(output)))
	}

	rootOutput, err := runner.Run(ctx, workDir, nil, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return state, publishCommandError("find git repository root", rootOutput, err, "git", "rev-parse", "--show-toplevel")
	}
	meta.Tag, err = moduleVersionTag(strings.TrimSpace(string(rootOutput)), filepath.Dir(modPath), meta.Version)
	if err != nil {
		return state, err
	}

	branchOutput, err := runner.Run(ctx, workDir, nil, "git", "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		return state, publishCommandError("determine current branch (detached HEAD is not publishable)", branchOutput, err, "git", "symbolic-ref", "--quiet", "--short", "HEAD")
	}
	meta.Branch = strings.TrimSpace(string(branchOutput))
	if meta.Branch == "" {
		return state, errors.New("current git branch is empty")
	}

	headOutput, err := runner.Run(ctx, workDir, nil, "git", "rev-parse", "--verify", "HEAD")
	if err != nil {
		return state, publishCommandError("resolve HEAD", headOutput, err, "git", "rev-parse", "--verify", "HEAD")
	}
	meta.HeadCommit = strings.TrimSpace(string(headOutput))

	localTagRef := "refs/tags/" + meta.Tag + "^{commit}"
	localTagOutput, err := runner.Run(ctx, workDir, nil, "git", "rev-parse", "--verify", localTagRef)
	if err != nil {
		return state, publishCommandError("resolve local tag "+meta.Tag, localTagOutput, err, "git", "rev-parse", "--verify", localTagRef)
	}
	if localTagCommit := strings.TrimSpace(string(localTagOutput)); localTagCommit != meta.HeadCommit {
		return state, fmt.Errorf("local tag %s resolves to %s, not HEAD %s; use publish -tag %s to publish that revision without pushing the branch", meta.Tag, localTagCommit, meta.HeadCommit, meta.Tag)
	}

	meta.ReleaseCommit = meta.HeadCommit
	err = inspectPublishRemote(ctx, workDir, meta, &state, runner)
	return state, err
}

// inspectPublishRemote records the remote refs involved in this publication.
func inspectPublishRemote(ctx context.Context, workDir string, meta *PublishMeta, state *publishGitState, runner publishCommandRunner) error {
	remoteOutput, err := runner.Run(ctx, workDir, nil, "git", "remote", "get-url", meta.Remote)
	if err != nil {
		return publishCommandError("find git remote "+meta.Remote, remoteOutput, err, "git", "remote", "get-url", meta.Remote)
	}
	state.remoteURL = strings.TrimSpace(string(remoteOutput))
	if state.remoteURL == "" {
		return fmt.Errorf("git remote %s has an empty URL", meta.Remote)
	}

	state.remoteTagCommit, err = inspectRemoteTag(ctx, workDir, meta.Remote, meta.Tag, runner)
	if err != nil {
		return err
	}
	if state.remoteTagCommit != "" && state.remoteTagCommit != meta.ReleaseCommit {
		if state.localTagObject == "" {
			return fmt.Errorf("remote tag %s on %s resolves to %s, not HEAD %s", meta.Tag, meta.Remote, state.remoteTagCommit, meta.HeadCommit)
		}
		return fmt.Errorf("remote tag %s on %s resolves to %s, not release commit %s", meta.Tag, meta.Remote, state.remoteTagCommit, meta.ReleaseCommit)
	}
	meta.TagStatus = statusForRemoteCommit(state.remoteTagCommit, meta.ReleaseCommit)
	if state.localTagObject != "" {
		meta.BranchStatus = PublishStepSkipped
		return nil
	}
	state.remoteBranchCommit, err = inspectRemoteBranch(ctx, workDir, meta.Remote, meta.Branch, runner)
	if err != nil {
		return err
	}
	meta.BranchStatus = statusForRemoteCommit(state.remoteBranchCommit, meta.HeadCommit)
	return nil
}

// inspectPublishMajorBranch records the opt-in moving major branch checkpoint.
func inspectPublishMajorBranch(ctx context.Context, workDir string, meta *PublishMeta, state *publishGitState, runner publishCommandRunner, enabled bool) error {
	if !enabled {
		meta.MajorBranchStatus = PublishStepSkipped
		return nil
	}
	remoteCommit, err := inspectRemoteBranch(ctx, workDir, meta.Remote, meta.MajorBranch, runner)
	if err != nil {
		return err
	}
	state.remoteMajorCommit = remoteCommit
	meta.MajorBranchStatus = statusForRemoteCommit(remoteCommit, meta.HeadCommit)
	return nil
}

// publishMajorBranch validates or publishes the opt-in moving major branch using the observed remote value as a lease.
func publishMajorBranch(ctx context.Context, workDir string, meta *PublishMeta, state publishGitState, runner publishCommandRunner, dryRun, enabled bool) error {
	if !enabled {
		meta.MajorBranchStatus = PublishStepSkipped
		return nil
	}
	if state.remoteMajorCommit == meta.HeadCommit {
		meta.MajorBranchStatus = PublishStepReused
		return nil
	}

	ref := "refs/heads/" + meta.MajorBranch
	lease := "--force-with-lease=" + ref + ":" + state.remoteMajorCommit
	if dryRun {
		args := []string{"push", "--dry-run", lease, meta.Remote, meta.HeadCommit + ":" + ref}
		output, err := runner.Run(ctx, workDir, nil, "git", args...)
		if err != nil {
			return publishCommandError("validate moving major branch "+meta.MajorBranch, output, err, "git", args...)
		}
		meta.MajorBranchStatus = PublishStepPlanned
		return nil
	}

	updateArgs := []string{"update-ref", ref, meta.HeadCommit}
	if output, err := runner.Run(ctx, workDir, nil, "git", updateArgs...); err != nil {
		return publishCommandError("update local moving major branch "+meta.MajorBranch, output, err, "git", updateArgs...)
	}
	pushArgs := []string{"push", lease, meta.Remote, ref + ":" + ref}
	if output, err := runner.Run(ctx, workDir, nil, "git", pushArgs...); err != nil {
		return publishCommandError("publish moving major branch "+meta.MajorBranch, output, err, "git", pushArgs...)
	}
	remoteCommit, err := inspectRemoteBranch(ctx, workDir, meta.Remote, meta.MajorBranch, runner)
	if err != nil {
		return err
	}
	if remoteCommit != meta.HeadCommit {
		return fmt.Errorf("remote major branch %s on %s resolves to %q after push, expected HEAD %s", meta.MajorBranch, meta.Remote, remoteCommit, meta.HeadCommit)
	}
	meta.MajorBranchStatus = PublishStepCompleted
	return nil
}

// statusForRemoteCommit reports whether a matching remote commit can be reused.
func statusForRemoteCommit(remoteCommit, headCommit string) PublishStepStatus {
	if remoteCommit == headCommit {
		return PublishStepReused
	}
	return PublishStepPlanned
}

// validatePublishGitRefs dry-runs the atomic push required by the publish plan.
func validatePublishGitRefs(ctx context.Context, workDir string, meta *PublishMeta, state publishGitState, runner publishCommandRunner) error {
	refspecs := publishGitRefspecs(meta, state)
	if len(refspecs) == 0 {
		return nil
	}
	args := publishPushArgs(meta, state, true, refspecs)
	output, err := runner.Run(ctx, workDir, nil, "git", args...)
	if err != nil {
		return publishCommandError("validate Git ref publication", output, err, "git", args...)
	}
	return nil
}

// publishGitRefs atomically pushes missing refs and verifies their resulting commits.
func publishGitRefs(ctx context.Context, workDir string, meta *PublishMeta, state publishGitState, runner publishCommandRunner) error {
	refspecs := publishGitRefspecs(meta, state)
	if len(refspecs) != 0 {
		pushArgs := publishPushArgs(meta, state, false, refspecs)
		pushOutput, err := runner.Run(ctx, workDir, nil, "git", pushArgs...)
		if err != nil {
			return publishCommandError("atomically publish Git refs", pushOutput, err, "git", pushArgs...)
		}
		if state.localTagObject == "" && state.remoteBranchCommit != meta.HeadCommit {
			meta.BranchStatus = PublishStepCompleted
		}
		if state.remoteTagCommit == "" {
			meta.TagStatus = PublishStepCompleted
		}
	}

	remoteTagCommit, err := inspectRemoteTag(ctx, workDir, meta.Remote, meta.Tag, runner)
	if err != nil {
		return err
	}
	if remoteTagCommit != meta.ReleaseCommit {
		return fmt.Errorf("remote tag %s on %s resolves to %q after push, expected release commit %s", meta.Tag, meta.Remote, remoteTagCommit, meta.ReleaseCommit)
	}
	if state.localTagObject != "" {
		return nil
	}
	remoteBranchCommit, err := inspectRemoteBranch(ctx, workDir, meta.Remote, meta.Branch, runner)
	if err != nil {
		return err
	}
	if remoteBranchCommit != meta.HeadCommit {
		return fmt.Errorf("remote branch %s on %s resolves to %q after push, expected HEAD %s", meta.Branch, meta.Remote, remoteBranchCommit, meta.HeadCommit)
	}
	return nil
}

// publishPushArgs prevents Git configuration from adding unrelated refs or submodule pushes in tag-only mode.
func publishPushArgs(meta *PublishMeta, state publishGitState, dryRun bool, refspecs []string) []string {
	args := []string{"push"}
	if dryRun {
		args = append(args, "--dry-run")
	}
	args = append(args, "--atomic")
	if state.localTagObject != "" {
		args = append(args, "--no-follow-tags", "--recurse-submodules=no")
	}
	return append(append(args, meta.Remote), refspecs...)
}

// publishGitRefspecs builds refspecs only for branch and tag state not already published.
func publishGitRefspecs(meta *PublishMeta, state publishGitState) []string {
	var refspecs []string
	if state.localTagObject == "" && state.remoteBranchCommit != meta.HeadCommit {
		refspecs = append(refspecs, "HEAD:refs/heads/"+meta.Branch)
	}
	if state.remoteTagCommit == "" {
		ref := "refs/tags/" + meta.Tag
		source := ref
		if state.localTagObject != "" {
			source = state.localTagObject
		}
		refspecs = append(refspecs, source+":"+ref)
	}
	return refspecs
}

// inspectRemoteBranch resolves a remote branch commit, returning an empty value when absent.
func inspectRemoteBranch(ctx context.Context, workDir, remote, branch string, runner publishCommandRunner) (string, error) {
	args := []string{"ls-remote", "--heads", remote, "refs/heads/" + branch}
	output, err := runner.Run(ctx, workDir, nil, "git", args...)
	if err != nil {
		return "", publishCommandError("inspect remote branch "+branch, output, err, "git", args...)
	}
	fields := strings.Fields(string(output))
	if len(fields) == 0 {
		return "", nil
	}
	if len(fields) != 2 || fields[1] != "refs/heads/"+branch {
		return "", fmt.Errorf("unexpected git ls-remote output for branch %s: %s", branch, strings.TrimSpace(string(output)))
	}
	return fields[0], nil
}

// inspectRemoteTag resolves a remote tag commit, peeling annotated tags when necessary.
func inspectRemoteTag(ctx context.Context, workDir, remote, tag string, runner publishCommandRunner) (string, error) {
	args := []string{"ls-remote", "--tags", remote, "refs/tags/" + tag, "refs/tags/" + tag + "^{}"}
	output, err := runner.Run(ctx, workDir, nil, "git", args...)
	if err != nil {
		return "", publishCommandError("inspect remote tag "+tag, output, err, "git", args...)
	}

	var exact, peeled string
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		switch fields[1] {
		case "refs/tags/" + tag:
			exact = fields[0]
		case "refs/tags/" + tag + "^{}":
			peeled = fields[0]
		}
	}
	if peeled != "" {
		return peeled, nil
	}
	return exact, nil
}
