// Package main implements the goversion command-line tool for versioning and publishing Go releases.
//
// Use goversion with a semantic-version directive to update project files and create a local version commit and tag.
// Use the publish subcommand to validate preconditions, run optional pre-publish and post-publish hooks, publish incomplete Git refs, create or reuse a GitHub Release with optional asset uploads, and seed the Go module proxy.
// Both commands load optional repository defaults from .config/goversion.json, goversion.json, or .goversion.json while allowing explicit CLI flags to override them.
// Run either command with -help for its complete command reference.
package main
