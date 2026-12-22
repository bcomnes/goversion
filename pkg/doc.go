// Package goversion bumps semantic versions and publishes tagged Go module releases.
//
// Run updates a Go version file, applies configured project-file changes, creates a version commit, and tags that commit locally.
// Major bumps that change the module path also update self-references in Markdown and Go comments,
// including documentation links, badges, and example imports, while preserving pinned versions.
// DryRun reports the version and files that Run would update without changing files or Git state.
// Publish validates an existing version commit and tag, optionally runs pre-publish and post-publish hooks, publishes incomplete Git refs, creates or reuses a GitHub Release with optional release asset uploads, and seeds the Go module proxy.
// LoadConfig and LoadConfigFile read optional repository-level defaults from .config/goversion.json, goversion.json, or .goversion.json.
// Publish is resumable, so retrying after a failure reuses completed remote Git and GitHub Release steps.
package goversion
