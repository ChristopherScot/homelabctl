package main

// The homelab ApplicationSet discovers services through */argocd.json in the
// GitOps repository. Each entry points back to manifests in the service
// repository. Review the registration in a pull request before Argo CD picks
// it up.

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/ChristopherScot/homelabctl/internal/render"
)

// gitopsRepoEnv points to the local GitOps checkout.
const gitopsRepoEnv = "HOMELAB_REPO"

// gitopsSlug reads owner/repo from the origin of HOMELAB_REPO or ~/homelab. An
// unavailable checkout or unsupported remote yields an empty string.
func gitopsSlug() string {
	dir := strings.TrimSpace(os.Getenv(gitopsRepoEnv))
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = home + "/homelab"
	}
	out, err := exec.Command("git", "-C", dir, "remote", "get-url", "origin").Output()
	if err != nil {
		return ""
	}
	url := strings.TrimSuffix(strings.TrimSpace(string(out)), ".git")
	if rest, ok := strings.CutPrefix(url, "git@github.com:"); ok {
		return rest
	}
	if rest, ok := strings.CutPrefix(url, "https://github.com/"); ok {
		return rest
	}
	return ""
}

// openGitOpsPR proposes adding or updating <name>/argocd.json on GitHub. Only
// repository discovery needs a local checkout. The GitHub API handles the
// branch and file writes. On success, an empty URL means the entry
// already matches or the registration branch already has a pull request.
func openGitOpsPR(name, entry string) (string, error) {
	slug := gitopsSlug()
	if slug == "" {
		return "", fmt.Errorf("could not find the GitOps repo; set %s to a checkout of it", gitopsRepoEnv)
	}
	path := name + "/" + render.AppEntryFile
	branch := "register-" + name

	// Read the blob SHA for the write and the default branch contents for
	// comparison. Fetch them separately because the base64 content can
	// contain newlines.
	var existing, blobSHA string
	if out, err := exec.Command("gh", "api", "repos/"+slug+"/contents/"+path, "--jq", ".sha").Output(); err == nil {
		blobSHA = strings.TrimSpace(string(out))
	}
	// A previous run may have updated the registration branch. Its file
	// SHA takes precedence when replacing that file.
	if out, err := exec.Command("gh", "api",
		"repos/"+slug+"/contents/"+path+"?ref="+branch, "--jq", ".sha").Output(); err == nil {
		if s := strings.TrimSpace(string(out)); s != "" {
			blobSHA = s
		}
	}
	if blobSHA != "" {
		if out, err := exec.Command("gh", "api", "repos/"+slug+"/contents/"+path, "--jq", ".content").Output(); err == nil {
			if raw, err := base64.StdEncoding.DecodeString(
				strings.ReplaceAll(strings.TrimSpace(string(out)), "\n", "")); err == nil {
				existing = string(raw)
			}
		}
	}
	if existing == entry {
		return "", nil
	}

	head, err := capture("reading "+slug+" main",
		"gh", "api", "repos/"+slug+"/git/ref/heads/main", "--jq", ".object.sha")
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(string(head))

	// Try creating the branch from main. If it already exists, the next
	// write can reuse it.
	ref, _ := json.Marshal(map[string]string{"ref": "refs/heads/" + branch, "sha": sha})
	create := exec.Command("gh", "api", "--method", "POST", "repos/"+slug+"/git/refs", "--input", "-")
	create.Stdin = strings.NewReader(string(ref))
	_ = create.Run()

	fields := map[string]string{
		"message": "argo: register " + name,
		"content": base64.StdEncoding.EncodeToString([]byte(entry)),
		"branch":  branch,
	}
	if blobSHA != "" {
		// Replacing an existing file requires its current blob SHA.
		fields["message"] = "argo: update " + name
		fields["sha"] = blobSHA
	}
	body, _ := json.Marshal(fields)
	if err := runQuiet("writing "+path+" to "+slug, string(body),
		"gh", "api", "--method", "PUT", "repos/"+slug+"/contents/"+path, "--input", "-"); err != nil {
		return "", err
	}

	title, prBody := "argo: register "+name, "Adds `"+path+"` so the homelabctl-services "+
		"ApplicationSet generates an Application for `"+name+"`.\n\nIts manifests stay in "+
		"the service's own repo; this file only tells Argo where to find them."
	if blobSHA != "" {
		title = "argo: update " + name
		prBody = "Brings `" + path + "` up to date with what `homelabctl render` produces.\n\n" +
			"A stale entry renders an Application with fields the template expects and the " +
			"file does not carry."
	}
	cmd := exec.Command("gh", "pr", "create",
		"--repo", slug, "--head", branch, "--base", "main",
		"--title", title, "--body", prBody,
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	pr, err := cmd.Output()
	if err != nil {
		// The branch may already have a pull request. Match the
		// diagnostic because gh uses the same exit status for other
		// failures, including expired credentials.
		if strings.Contains(stderr.String(), "already exists") {
			return "", nil
		}
		return "", fmt.Errorf("opening the PR on %s: %w\n%s",
			slug, err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(pr)), nil
}
