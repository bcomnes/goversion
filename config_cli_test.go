package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLoadCLIConfigExplicitRelativePath(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "goversion.json")
	if err := os.WriteFile(configPath, []byte(`{"workDir":"module"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relativePath, err := filepath.Rel(cwd, configPath)
	if err != nil {
		t.Skipf("cannot express config path relative to working directory: %v", err)
	}
	_, loadedPath, err := loadCLIConfig(".", relativePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if loadedPath != configPath {
		t.Fatalf("loaded path = %q, want %q", loadedPath, configPath)
	}
	if got, want := resolveConfigWorkDir(loadedPath, "module"), filepath.Join(filepath.Dir(configPath), "module"); got != want {
		t.Fatalf("resolved workdir = %q, want %q", got, want)
	}
}

func TestCLIVersionUsesDotConfigAndAllowsOverrides(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}

	workDir := t.TempDir()
	runGitInDir := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = workDir
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, output)
		}
		return strings.TrimSpace(string(output))
	}

	runGitInDir("init")
	runGitInDir("config", "user.email", "test@example.com")
	runGitInDir("config", "user.name", "Test User")

	if err := os.MkdirAll(filepath.Join(workDir, "internal"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workDir, ".config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "internal", "version.go"), []byte("package internal\n\nvar Version = \"1.0.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "other_version.go"), []byte("package main\n\nvar Version = \"2.0.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "meta.txt"), []byte("version: 1.0.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, ".config", "goversion.json"), []byte(`{
		"versionFile": "internal/version.go",
		"bumpFiles": ["meta.txt"]
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitInDir("add", ".")
	runGitInDir("commit", "-m", "initial")

	// Dry run picks up versionFile and bumpFiles from .config/goversion.json.
	cmd := exec.Command(os.Args[0], "-dry", "patch")
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(), "GO_HELPER_PROCESS=1")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("dry run with .config/goversion.json failed: %v\n%s", err, output)
	}
	outStr := string(output)
	for _, want := range []string{"Old Version: 1.0.0", "New Version: 1.0.1", "internal/version.go", "meta.txt"} {
		if !strings.Contains(outStr, want) {
			t.Errorf("dry run output missing %q:\n%s", want, outStr)
		}
	}

	// Explicit CLI -version-file overrides .config/goversion.json.
	cmd = exec.Command(os.Args[0], "-dry", "-version-file", "other_version.go", "minor")
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(), "GO_HELPER_PROCESS=1")
	output, err = cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("dry run with CLI override failed: %v\n%s", err, output)
	}
	outStr = string(output)
	for _, want := range []string{"Old Version: 2.0.0", "New Version: 2.1.0", "other_version.go"} {
		if !strings.Contains(outStr, want) {
			t.Errorf("override output missing %q:\n%s", want, outStr)
		}
	}

	// Real bump commits using .config/goversion.json defaults.
	cmd = exec.Command(os.Args[0], "patch")
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(), "GO_HELPER_PROCESS=1")
	output, err = cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bump with .config/goversion.json failed: %v\n%s", err, output)
	}
	metaBytes, err := os.ReadFile(filepath.Join(workDir, "meta.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(metaBytes)) != "version: 1.0.1" {
		t.Fatalf("expected meta.txt bumped to 1.0.1, got %q", string(metaBytes))
	}
}

func TestCLIPublishUsesDotConfigAndAllowsOverrides(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}
	if runtime.GOOS == "windows" {
		t.Skip("shell hook test uses POSIX shell syntax")
	}

	workDir, remoteDir := initPublishTestRepo(t, "example.com/acme/tool", "1.2.3")
	if err := os.MkdirAll(filepath.Join(workDir, ".config"), 0o755); err != nil {
		t.Fatal(err)
	}
	configContent := `{
		"publish": {
			"noRelease": true,
			"noProxy": true,
			"prePublish": "printf 'pre:%s:%s\n' \"$GOVERSION_VERSION\" \"$GOVERSION_TAG\" >> hook.log",
			"postPublish": "printf 'post:%s:%s\n' \"$GOVERSION_MODULE_PATH\" \"$GOVERSION_DRY_RUN\" >> hook.log"
		}
	}`
	if err := os.WriteFile(filepath.Join(workDir, ".config", "goversion.json"), []byte(configContent), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestCmd(t, workDir, "git", "add", ".config/goversion.json")
	runTestCmd(t, workDir, "git", "commit", "--amend", "--no-edit")
	runTestCmd(t, workDir, "git", "tag", "-f", "v1.2.3")

	// Dry run plans hooks without executing them.
	dryCmd := exec.Command(os.Args[0], "publish", "-dry")
	dryCmd.Dir = workDir
	dryCmd.Env = append(os.Environ(), "GO_HELPER_PROCESS=1")
	dryOut, err := dryCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("publish -dry failed: %v\n%s", err, dryOut)
	}
	for _, want := range []string{"Publish dry run successful", "Pre:     would run", "Post:    would run"} {
		if !strings.Contains(string(dryOut), want) {
			t.Errorf("dry run output missing %q:\n%s", want, dryOut)
		}
	}
	if _, err := os.Stat(filepath.Join(workDir, "hook.log")); !os.IsNotExist(err) {
		t.Fatalf("dry run should not have executed hooks")
	}

	// Real publish executes configured hooks and pushes to local remote.
	pubCmd := exec.Command(os.Args[0], "publish")
	pubCmd.Dir = workDir
	pubCmd.Env = append(os.Environ(), "GO_HELPER_PROCESS=1")
	pubOut, err := pubCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("publish with .config/goversion.json failed: %v\n%s", err, pubOut)
	}
	logBytes, err := os.ReadFile(filepath.Join(workDir, "hook.log"))
	if err != nil {
		t.Fatalf("expected hook.log to be written: %v", err)
	}
	wantLog := "pre:1.2.3:v1.2.3\npost:example.com/acme/tool:false\n"
	if string(logBytes) != wantLog {
		t.Fatalf("got hook.log %q, want %q", string(logBytes), wantLog)
	}

	// Verify explicit CLI flags override config (e.g. disabling hooks with empty string).
	if err := os.Remove(filepath.Join(workDir, "hook.log")); err != nil {
		t.Fatal(err)
	}
	overrideCmd := exec.Command(os.Args[0], "publish", "-pre-publish=", "-post-publish=")
	overrideCmd.Dir = workDir
	overrideCmd.Env = append(os.Environ(), "GO_HELPER_PROCESS=1")
	overrideOut, err := overrideCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("publish with empty hook override failed: %v\n%s", err, overrideOut)
	}
	if _, err := os.Stat(filepath.Join(workDir, "hook.log")); !os.IsNotExist(err) {
		t.Fatalf("explicit empty hook flags should have suppressed configured hooks")
	}

	// Verify remote actually received the commit and tag.
	head := runTestCmd(t, workDir, "git", "rev-parse", "HEAD")
	remoteTag := runTestCmd(t, workDir, "git", "--git-dir", remoteDir, "rev-parse", "refs/tags/v1.2.3^{commit}")
	if remoteTag != head {
		t.Fatalf("remote tag %s != HEAD %s", remoteTag, head)
	}
}

func TestCLIMissingExplicitConfigFails(t *testing.T) {
	workDir := t.TempDir()
	cmd := exec.Command(os.Args[0], "publish", "-config", "does-not-exist.json")
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(), "GO_HELPER_PROCESS=1")
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected missing -config to fail, output:\n%s", output)
	}
	if !strings.Contains(string(output), "read config") {
		t.Fatalf("unexpected error output:\n%s", output)
	}
}

func TestCLIConfigWorkDirResolvedFromConfigBaseDir(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}

	repoDir := t.TempDir()
	runTestCmd(t, repoDir, "git", "init")
	runTestCmd(t, repoDir, "git", "config", "user.email", "test@example.com")
	runTestCmd(t, repoDir, "git", "config", "user.name", "Test User")

	nestedDir := filepath.Join(repoDir, "tools", "widget")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repoDir, ".config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nestedDir, "go.mod"), []byte("module example.com/acme/repo/tools/widget\n\ngo 1.25\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nestedDir, "version.go"), []byte("package widget\n\nvar Version = \"1.0.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".config", "goversion.json"), []byte(`{"workDir":"tools/widget"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestCmd(t, repoDir, "git", "add", ".")
	runTestCmd(t, repoDir, "git", "commit", "-m", "initial")

	// Invoking from inside tools/widget still resolves workDir relative to repo root.
	cmd := exec.Command(os.Args[0], "-dry", "patch")
	cmd.Dir = nestedDir
	cmd.Env = append(os.Environ(), "GO_HELPER_PROCESS=1")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("dry run from nested dir failed: %v\n%s", err, output)
	}
	outStr := string(output)
	for _, want := range []string{"Old Version: 1.0.0", "New Version: 1.0.1", "Tag:         tools/widget/v1.0.1"} {
		if !strings.Contains(outStr, want) {
			t.Errorf("output missing %q:\n%s", want, outStr)
		}
	}
}

func TestCLIClearRepeatableConfigSlicesWithEmptyFlag(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}

	workDir, _ := initPublishTestRepo(t, "example.com/acme/tool", "1.2.3")
	if err := os.MkdirAll(filepath.Join(workDir, ".config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "meta.txt"), []byte("version: 1.2.3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	configContent := `{
		"bumpFiles": ["meta.txt"],
		"publish": {
			"noRelease": true,
			"noProxy": true,
			"releaseAssets": ["dist/*.tar.gz"],
			"releaseAssetsDir": "dist"
		}
	}`
	if err := os.WriteFile(filepath.Join(workDir, ".config", "goversion.json"), []byte(configContent), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestCmd(t, workDir, "git", "add", ".")
	runTestCmd(t, workDir, "git", "commit", "--amend", "--no-edit")
	runTestCmd(t, workDir, "git", "tag", "-f", "v1.2.3")

	// Clearing bumpFiles with -bump-file="" excludes meta.txt from dry run.
	bumpCmd := exec.Command(os.Args[0], "-dry", "-bump-file=", "patch")
	bumpCmd.Dir = workDir
	bumpCmd.Env = append(os.Environ(), "GO_HELPER_PROCESS=1")
	bumpOut, err := bumpCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("dry bump with -bump-file= failed: %v\n%s", err, bumpOut)
	}
	if strings.Contains(string(bumpOut), "meta.txt") {
		t.Fatalf("expected -bump-file= to clear config bumpFiles:\n%s", bumpOut)
	}

	// Clearing releaseAssets and releaseAssetsDir with empty flags succeeds without failing on missing dist/.
	pubCmd := exec.Command(os.Args[0], "publish", "-release-asset=", "-release-assets-dir=")
	pubCmd.Dir = workDir
	pubCmd.Env = append(os.Environ(), "GO_HELPER_PROCESS=1")
	pubOut, err := pubCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("publish with -release-asset= -release-assets-dir= failed: %v\n%s", err, pubOut)
	}
	if strings.Contains(string(pubOut), "Assets:") {
		t.Fatalf("expected cleared release assets to omit Assets line:\n%s", pubOut)
	}
}
