package main

import (
	"archive/zip"
	"bytes"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	goversion "github.com/bcomnes/goversion/v2/pkg"
)

func TestPrintProxyStepDefaultsEmptyProxy(t *testing.T) {
	var output bytes.Buffer
	printProxyStep(&output, goversion.PublishMeta{ProxyStatus: goversion.PublishStepCompleted}, "")
	if !strings.Contains(output.String(), "seeded https://proxy.golang.org") {
		t.Fatalf("unexpected proxy output: %s", output.String())
	}
}

func TestCLIPublishHelp(t *testing.T) {
	out, err := runCLI([]string{"publish", "-help"})
	if err != nil {
		t.Fatalf("publish help failed: %v\n%s", err, out)
	}
	for _, want := range []string{
		"goversion publish [options]",
		"-timeout duration",
		"-major-branch",
		"-tag string",
		"-stage-release",
		"-finalize-release",
		"-expected-release-asset",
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

func TestCLIPublishSkipsV0MajorBranch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}
	workDir, remoteDir := initPublishTestRepo(t, "example.com/acme/tool", "0.2.3")
	args := []string{"-workdir", workDir, "-no-release", "-no-proxy", "-major-branch"}
	for _, mode := range []string{"dry run", "publish"} {
		t.Run(mode, func(t *testing.T) {
			publishArgs := args
			if mode == "dry run" {
				publishArgs = append(publishArgs, "-dry")
			}
			var output, progress bytes.Buffer
			if code := runPublishCommand(publishArgs, &output, &progress); code != 0 {
				t.Fatalf("publish exited with %d:\n%s\n%s", code, output.String(), progress.String())
			}
			if !strings.Contains(progress.String(), "Notice: moving major branches start at v1 because v0 releases may break compatibility") {
				t.Errorf("missing v0 notice:\n%s", progress.String())
			}
			if !strings.Contains(output.String(), "Major:   skipped") {
				t.Errorf("expected major branch to be skipped:\n%s", output.String())
			}
			if local := runTestCmd(t, workDir, "git", "for-each-ref", "refs/heads/v0"); local != "" {
				t.Errorf("unexpected local v0 ref: %s", local)
			}
			if remote := runTestCmd(t, workDir, "git", "--git-dir", remoteDir, "for-each-ref", "refs/heads/v0"); remote != "" {
				t.Errorf("unexpected remote v0 ref: %s", remote)
			}
		})
	}
	head := runTestCmd(t, workDir, "git", "rev-parse", "HEAD")
	if tag := runTestCmd(t, workDir, "git", "--git-dir", remoteDir, "rev-parse", "refs/tags/v0.2.3^{commit}"); tag != head {
		t.Errorf("published tag points to %s, want %s", tag, head)
	}
}

func TestCLIPublishTaggedRevision(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}
	workDir, remoteDir := initPublishTestRepo(t, "example.com/acme/tool", "1.2.3")
	git := func(args ...string) string {
		t.Helper()
		return runTestCmd(t, workDir, append([]string{"git"}, args...)...)
	}
	remoteRefs := func() string { return git("--git-dir", remoteDir, "show-ref") }
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(workDir, path), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const tag = "tools/v1.2.3"
	if err := os.Mkdir(filepath.Join(workDir, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	write("tools/go.mod", "module example.com/acme/tool/tools\n\ngo 1.25\n")
	write("tools/version.go", "package tools\nconst Version = \"1.2.3\"\n")
	git("add", "tools")
	git("commit", "-m", "tagged module")
	git("tag", "-a", "-m", "nested release", tag)
	releaseCommit := git("rev-parse", "HEAD")
	tagObject := git("rev-parse", "refs/tags/"+tag)
	git("push", "origin", "HEAD:refs/heads/release-test")
	initialRefs := remoteRefs()

	write("tools/go.mod", "module example.com/acme/different/v2\n\ngo 1.25\n")
	write("tools/version.go", "package tools\nconst Version = \"2.0.0\"\n")
	git("add", "tools")
	git("commit", "-m", "later module metadata")
	head := git("rev-parse", "HEAD")

	publishTag := func(tag string, extra ...string) (string, error) {
		t.Helper()
		args := append([]string{"publish", "-workdir", "tools", "-tag", tag, "-no-release", "-no-proxy"}, extra...)
		cmd := exec.Command(os.Args[0], args...)
		cmd.Dir = workDir
		cmd.Env = append(os.Environ(), "GO_HELPER_PROCESS=1")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	if out, err := publishTag(""); err == nil || !strings.Contains(out, "requires a non-empty local tag name") {
		t.Fatalf("expected an explicit empty tag to fail: %v\n%s", err, out)
	}
	git("tag", "tools/v1.2.4", releaseCommit)
	if out, err := publishTag("tools/v1.2.4", "-dry"); err == nil || !strings.Contains(out, "does not match release metadata") {
		t.Fatalf("expected mismatched tag to fail: %v\n%s", err, out)
	}
	if out, err := publishTag(tag, "-major-branch"); err == nil || !strings.Contains(out, "cannot be combined") {
		t.Fatalf("expected incompatible options to fail: %v\n%s", err, out)
	}
	out, err := publishTag(tag, "-dry")
	if err != nil {
		t.Fatalf("tag dry run failed: %v\n%s", err, out)
	}
	for _, want := range []string{"Module:  example.com/acme/tool/tools", "Version: v1.2.3", "Commit:  " + releaseCommit, "Branch:  skipped", "Tag:     would publish tag", "Proxy:   skipped"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry run missing %q:\n%s", want, out)
		}
	}
	if refs := remoteRefs(); refs != initialRefs {
		t.Fatalf("dry run or rejected publish changed remote refs:\n%s", refs)
	}

	git("push", "origin", head+":refs/tags/"+tag)
	conflictingRefs := remoteRefs()
	if out, err := publishTag(tag); err == nil || !strings.Contains(out, "not release commit "+releaseCommit) {
		t.Fatalf("expected remote tag conflict: %v\n%s", err, out)
	}
	if refs := remoteRefs(); refs != conflictingRefs {
		t.Fatalf("conflict changed remote refs:\n%s", refs)
	}
	git("push", "origin", ":refs/tags/"+tag)

	if out, err := publishTag(tag); err != nil {
		t.Fatalf("tag publish failed: %v\n%s", err, out)
	}
	if refs := remoteRefs(); refs != initialRefs+"\n"+tagObject+" refs/tags/"+tag {
		t.Fatalf("expected only the annotated tag to be added, got:\n%s", refs)
	}
	if got := git("rev-parse", "HEAD"); got != head {
		t.Fatalf("local HEAD moved from %s to %s", head, got)
	}
	if out, err := publishTag(tag); err != nil || !strings.Contains(out, "Tag:     already current") {
		t.Fatalf("expected matching remote tag to be reused: %v\n%s", err, out)
	}

	proxy := taggedTestProxy(t)
	out, err = publishTag(tag, "-no-proxy=false", "-proxy", proxy)
	if err != nil || !strings.Contains(out, "Proxy:   seeded "+proxy) {
		t.Fatalf("expected proxy seeding for the tagged module and version: %v\n%s", err, out)
	}
}

// taggedTestProxy provides only the tagged module version, not the checkout's module.
func taggedTestProxy(t *testing.T) string {
	t.Helper()
	const modulePath = "example.com/acme/tool/tools"
	const version = "v1.2.3"
	const mod = "module " + modulePath + "\n\ngo 1.25\n"
	proxy := t.TempDir()
	dir := filepath.Join(proxy, modulePath, "@v")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for ext, data := range map[string]string{".mod": mod, ".info": `{"Version":"v1.2.3","Time":"2026-01-01T00:00:00Z"}`} {
		if err := os.WriteFile(filepath.Join(dir, version+ext), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	file, err := os.Create(filepath.Join(dir, version+".zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	archive := zip.NewWriter(file)
	entry, err := archive.Create(modulePath + "@" + version + "/go.mod")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write([]byte(mod)); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.ToSlash(proxy)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return (&url.URL{Scheme: "file", Path: path}).String()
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
