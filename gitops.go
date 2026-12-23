package main

// The ApplicationSet reads */argocd.json in the GitOps repository. Each entry
// points to manifests in a service repository.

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

const gitopsRepoEnv = "HOMELAB_REPO"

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

// openGitOpsPR needs the local checkout only for discovery. An empty URL on
// success means the entry matches or a PR already exists.
func openGitOpsPR(name, entry string) (string, error) {
	slug := gitopsSlug()
	if slug == "" {
		return "", fmt.Errorf("could not find the GitOps repo; set %s to a checkout of it", gitopsRepoEnv)
	}
	path := name + "/" + render.AppEntryFile
	branch := "register-" + name

	// Fetch the SHA separately because the base64 content can span lines.
	var existing, blobSHA string
	if out, err := exec.Command("gh", "api", "repos/"+slug+"/contents/"+path, "--jq", ".sha").Output(); err == nil {
		blobSHA = strings.TrimSpace(string(out))
	}
	// A retry must use the file SHA from the registration branch if present.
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
		// Match the diagnostic. gh uses the same exit status for an existing
		// PR and an authentication failure.
		if strings.Contains(stderr.String(), "already exists") {
			return "", nil
		}
		return "", fmt.Errorf("opening the PR on %s: %w\n%s",
			slug, err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(pr)), nil
}
