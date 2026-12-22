package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIPublishHelp(t *testing.T) {
	out, err := runCLI([]string{"publish", "-help"})
	if err != nil {
		t.Fatalf("publish help failed: %v\n%s", err, out)
	}
	for _, want := range []string{
		"goversion publish [options]",
		"-timeout duration",
		"-major-branch",
		"-pre-publish string",
		"-post-publish string",
		"-release-asset value",
		"-release-assets-dir string",
		"-config string",
		"fail-early preflight check",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("publish help does not contain %q:\n%s", want, out)
		}
	}
}

func TestCLIPublishToLocalRemote(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}

	base := t.TempDir()
	remoteDir := filepath.Join(base, "remote.git")
	workDir := filepath.Join(base, "work")
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s failed: %v\n%s", strings.Join(args, " "), err, output)
		}
		return strings.TrimSpace(string(output))
	}

	run(base, "git", "init", "--bare", remoteDir)
	if err := os.Mkdir(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	run(workDir, "git", "init")
	run(workDir, "git", "branch", "-M", "master")
	run(workDir, "git", "config", "user.email", "test@example.com")
	run(workDir, "git", "config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(workDir, "go.mod"), []byte("module example.com/acme/tool\n\ngo 1.25\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "version.go"), []byte("package tool\n\nvar Version = \"1.2.3\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(workDir, "git", "add", ".")
	run(workDir, "git", "commit", "-m", "1.2.3")
	run(workDir, "git", "tag", "v1.2.3")
	run(workDir, "git", "remote", "add", "origin", remoteDir)

	cmd := exec.Command(os.Args[0], "publish", "-no-release", "-no-proxy", "-major-branch")
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(), "GO_HELPER_PROCESS=1")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("publish failed: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), "Go module published successfully!") || !strings.Contains(string(output), "==> Validating module and version...") {
		t.Fatalf("unexpected publish output:\n%s", output)
	}

	retry := exec.Command(os.Args[0], "publish", "-no-release", "-no-proxy", "-major-branch")
	retry.Dir = workDir
	retry.Env = append(os.Environ(), "GO_HELPER_PROCESS=1")
	retryOutput, err := retry.CombinedOutput()
	if err != nil {
		t.Fatalf("publish retry failed: %v\n%s", err, retryOutput)
	}
	if !strings.Contains(string(retryOutput), "Branch:  already current") || !strings.Contains(string(retryOutput), "Tag:     already current") || !strings.Contains(string(retryOutput), "Major:   v1 already current") {
		t.Fatalf("publish retry did not reuse completed Git refs:\n%s", retryOutput)
	}

	head := run(workDir, "git", "rev-parse", "HEAD")
	remoteTag := run(workDir, "git", "--git-dir", remoteDir, "rev-parse", "refs/tags/v1.2.3^{commit}")
	remoteBranch := run(workDir, "git", "--git-dir", remoteDir, "rev-parse", "refs/heads/master")
	remoteMajor := run(workDir, "git", "--git-dir", remoteDir, "rev-parse", "refs/heads/v1")
	if remoteTag != head || remoteBranch != head || remoteMajor != head {
		t.Fatalf("published refs do not match HEAD %s: tag=%s branch=%s major=%s", head, remoteTag, remoteBranch, remoteMajor)
	}

	if err := os.WriteFile(filepath.Join(workDir, "version.go"), []byte("package tool\n\nvar Version = \"1.2.4\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(workDir, "git", "add", "version.go")
	run(workDir, "git", "commit", "-m", "1.2.4")
	run(workDir, "git", "tag", "v1.2.4")
	advancedHead := run(workDir, "git", "rev-parse", "HEAD")
	advance := exec.Command(os.Args[0], "publish", "-no-release", "-no-proxy", "-major-branch")
	advance.Dir = workDir
	advance.Env = append(os.Environ(), "GO_HELPER_PROCESS=1")
	if output, err := advance.CombinedOutput(); err != nil {
		t.Fatalf("publish advancement failed: %v\n%s", err, output)
	}
	advancedMajor := run(workDir, "git", "--git-dir", remoteDir, "rev-parse", "refs/heads/v1")
	if advancedMajor != advancedHead {
		t.Fatalf("moving major branch was not advanced: got %s, want %s", advancedMajor, advancedHead)
	}
}

func TestCLIPublishPrePublishFailurePreventsPush(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}

	workDir, remoteDir := initPublishTestRepo(t, "example.com/acme/tool", "1.2.3")
	cmd := exec.Command(os.Args[0], "publish", "-no-release", "-no-proxy", "-pre-publish", "exit 1")
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(), "GO_HELPER_PROCESS=1")
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected pre-publish failure to exit non-zero:\n%s", output)
	}
	if !strings.Contains(string(output), "run pre-publish hook") {
		t.Fatalf("unexpected output:\n%s", output)
	}

	refs := runTestCmd(t, workDir, "git", "--git-dir", remoteDir, "show-ref")
	if refs != "" {
		t.Fatalf("expected bare remote to remain empty after failed pre-publish, got:\n%s", refs)
	}
}

func TestCLIPublishDryRunPreflightContract(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}

	runDry := func(dir string, extraArgs ...string) (string, error) {
		args := append([]string{"publish", "-dry", "-no-release", "-no-proxy"}, extraArgs...)
		cmd := exec.Command(os.Args[0], args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GO_HELPER_PROCESS=1")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	t.Run("valid repository exits zero without mutating remote", func(t *testing.T) {
		workDir, remoteDir := initPublishTestRepo(t, "example.com/acme/tool", "1.2.3")
		out, err := runDry(workDir)
		if err != nil {
			t.Fatalf("expected dry run to succeed, got %v\n%s", err, out)
		}
		if refs := runTestCmd(t, workDir, "git", "--git-dir", remoteDir, "show-ref"); refs != "" {
			t.Fatalf("dry run mutated remote refs:\n%s", refs)
		}
	})

	t.Run("dirty worktree exits non-zero", func(t *testing.T) {
		workDir, _ := initPublishTestRepo(t, "example.com/acme/tool", "1.2.3")
		if err := os.WriteFile(filepath.Join(workDir, "dirty.txt"), []byte("uncommitted\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		out, err := runDry(workDir)
		if err == nil || !strings.Contains(out, "worktree is not clean") {
			t.Fatalf("expected dirty worktree failure, err=%v\n%s", err, out)
		}
	})

	t.Run("mismatched go.mod major version exits non-zero", func(t *testing.T) {
		workDir, _ := initPublishTestRepo(t, "example.com/acme/tool", "2.0.0")
		out, err := runDry(workDir)
		if err == nil || !strings.Contains(out, "does not match module path") {
			t.Fatalf("expected module major mismatch failure, err=%v\n%s", err, out)
		}
	})

	t.Run("missing local tag exits non-zero", func(t *testing.T) {
		workDir, _ := initPublishTestRepo(t, "example.com/acme/tool", "1.2.3")
		runTestCmd(t, workDir, "git", "tag", "-d", "v1.2.3")
		out, err := runDry(workDir)
		if err == nil || !strings.Contains(out, "resolve local tag v1.2.3") {
			t.Fatalf("expected missing local tag failure, err=%v\n%s", err, out)
		}
	})

	t.Run("local tag behind HEAD exits non-zero", func(t *testing.T) {
		workDir, _ := initPublishTestRepo(t, "example.com/acme/tool", "1.2.3")
		if err := os.WriteFile(filepath.Join(workDir, "extra.txt"), []byte("after tag\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runTestCmd(t, workDir, "git", "add", "extra.txt")
		runTestCmd(t, workDir, "git", "commit", "-m", "extra")
		out, err := runDry(workDir)
		if err == nil || !strings.Contains(out, "not HEAD") {
			t.Fatalf("expected local tag mismatch failure, err=%v\n%s", err, out)
		}
	})

	t.Run("remote tag conflict exits non-zero", func(t *testing.T) {
		workDir, _ := initPublishTestRepo(t, "example.com/acme/tool", "1.2.3")
		runTestCmd(t, workDir, "git", "push", "origin", "refs/tags/v1.2.3:refs/tags/v1.2.3")
		if err := os.WriteFile(filepath.Join(workDir, "extra.txt"), []byte("new commit\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runTestCmd(t, workDir, "git", "add", "extra.txt")
		runTestCmd(t, workDir, "git", "commit", "-m", "retag")
		runTestCmd(t, workDir, "git", "tag", "-f", "v1.2.3")
		out, err := runDry(workDir)
		if err == nil || !strings.Contains(out, "remote tag v1.2.3 on origin resolves to") {
			t.Fatalf("expected remote tag conflict failure, err=%v\n%s", err, out)
		}
	})

	t.Run("detached HEAD exits non-zero", func(t *testing.T) {
		workDir, _ := initPublishTestRepo(t, "example.com/acme/tool", "1.2.3")
		runTestCmd(t, workDir, "git", "checkout", "--detach", "HEAD")
		out, err := runDry(workDir)
		if err == nil || !strings.Contains(out, "detached HEAD") {
			t.Fatalf("expected detached HEAD failure, err=%v\n%s", err, out)
		}
	})
}

func initPublishTestRepo(t *testing.T, modulePath, version string) (string, string) {
	t.Helper()
	base := t.TempDir()
	remoteDir := filepath.Join(base, "remote.git")
	workDir := filepath.Join(base, "work")

	runTestCmd(t, base, "git", "init", "--bare", remoteDir)
	if err := os.Mkdir(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runTestCmd(t, workDir, "git", "init")
	runTestCmd(t, workDir, "git", "branch", "-M", "master")
	runTestCmd(t, workDir, "git", "config", "user.email", "test@example.com")
	runTestCmd(t, workDir, "git", "config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(workDir, "go.mod"), []byte("module "+modulePath+"\n\ngo 1.25\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "version.go"), []byte("package tool\n\nvar Version = \""+version+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestCmd(t, workDir, "git", "add", ".")
	runTestCmd(t, workDir, "git", "commit", "-m", version)
	runTestCmd(t, workDir, "git", "tag", "v"+version)
	runTestCmd(t, workDir, "git", "remote", "add", "origin", remoteDir)
	return workDir, remoteDir
}

func runTestCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if err != nil && !(len(args) >= 3 && args[0] == "git" && args[len(args)-1] == "show-ref") {
		t.Fatalf("%s failed: %v\n%s", strings.Join(args, " "), err, output)
	}
	return strings.TrimSpace(string(output))
}
