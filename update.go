package main

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/mod/semver"
)

const (
	repoOwner = "ChristopherScot"

	// A release is per REPOSITORY. In a monorepo that is the PARENT repo,
	// not the service.
	repoName = "homelabctl"

	tagPrefix = ""

	maxBinarySize = 100 * 1024 * 1024
)

// Checks must not hold a command indefinitely when GitHub is unavailable.
var releaseClient = &http.Client{Timeout: 5 * time.Second}
var downloadClient = &http.Client{Timeout: 2 * time.Minute}

const updateRestartEnv = "_homelabctl_UPDATE_REEXEC"

// autoUpdate runs before Cobra or the TUI can execute user work. Exec keeps
// the PID, terminal, working directory and exit status of the original call.
func autoUpdate(root *cobra.Command) error {
	restarted := os.Getenv(updateRestartEnv) == strconv.Itoa(os.Getpid())
	os.Unsetenv(updateRestartEnv) // do not pass the one-use marker to child commands
	if restarted || version() == "dev" {
		return nil
	}
	// The explicit updater already checks; --check must remain read-only.
	command, _, err := root.Find(os.Args[1:])
	if err == nil && command.Parent() == root && command.Name() == "update" {
		return nil
	}
	rel, err := latestRelease()
	if err == nil && !isNewer(releaseVersion(rel.TagName), ensureV(version())) {
		return nil
	}
	if err == nil {
		err = installRelease(rel)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "update:", err, "— continuing with", version())
		return nil
	}
	fmt.Fprintln(os.Stderr, "updated to", rel.TagName)
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate updated executable: %w", err)
	}
	env := append(os.Environ(), updateRestartEnv+"="+strconv.Itoa(os.Getpid()))
	// If exec fails, do not silently execute the command on the old version
	// after reporting a successful installation.
	if err := syscall.Exec(executable, os.Args, env); err != nil {
		return fmt.Errorf("start updated executable: %w", err)
	}
	return nil
}

type githubRelease struct {
	TagName string `json:"tag_name"`

	// /releases returns drafts and prereleases, unlike /releases/latest.
	Draft      bool `json:"draft"`
	Prerelease bool `json:"prerelease"`

	Assets []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

func updateCmd() *cobra.Command {
	var checkOnly bool
	cmd := &cobra.Command{
		Use:   "update",
		Short: "update this binary to the latest release",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			return runUpdate(checkOnly)
		},
	}
	cmd.Flags().BoolVar(&checkOnly, "check", false, "report whether an update exists, install nothing")
	return cmd
}

func runUpdate(checkOnly bool) error {
	v := version()
	fmt.Printf("current version: %s\n", v)

	if v == "dev" {
		fmt.Println("running a dev build; not updating")
		return nil
	}
	current := ensureV(v)

	rel, err := latestRelease()
	if err != nil {
		return fmt.Errorf("check for updates: %w", err)
	}
	latest := releaseVersion(rel.TagName)
	if !isNewer(latest, current) {
		fmt.Println("already up to date")
		return nil
	}
	fmt.Printf("new version available: %s\n", latest)
	if checkOnly {
		fmt.Println("run 'homelabctl update' to install it")
		return nil
	}

	if err := installRelease(rel); err != nil {
		return err
	}
	fmt.Printf("updated to %s\n", rel.TagName)
	return nil
}

func installRelease(rel *githubRelease) error {
	want := assetName()
	for _, a := range rel.Assets {
		if a.Name == want {
			return installFrom(a.BrowserDownloadURL)
		}
	}
	return fmt.Errorf("release %s has no asset for %s/%s", rel.TagName, runtime.GOOS, runtime.GOARCH)
}

// latestRelease returns the newest release belonging to THIS tool.
// Not /releases/latest, which in a monorepo would be whichever sibling
// released most recently. Releases come back newest-first.
func latestRelease() (*githubRelease, error) {
	resp, err := releaseClient.Get(fmt.Sprintf("https://api.github.com/repos/%s/%s/releases?per_page=100", repoOwner, repoName))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("github api returned %s", resp.Status)
	}
	var rels []githubRelease
	if err := json.NewDecoder(resp.Body).Decode(&rels); err != nil {
		return nil, err
	}
	rel := pickRelease(rels)
	if rel == nil {
		return nil, fmt.Errorf("no homelabctl release found in %s/%s", repoOwner, repoName)
	}
	return rel, nil
}

// pickRelease prefers a prefixed tag, then falls back to any release with
// this tool's asset so pre-namespace releases stay installable.
func pickRelease(rels []githubRelease) *githubRelease {
	want := assetName()
	var fallback *githubRelease
	for i := range rels {
		r := &rels[i]
		if r.Draft || r.Prerelease {
			continue
		}
		if tagPrefix != "" && strings.HasPrefix(r.TagName, tagPrefix) {
			return r
		}
		if tagPrefix == "" {
			return r
		}
		if fallback == nil && hasAsset(r, want) {
			fallback = r
		}
	}
	return fallback
}

func hasAsset(r *githubRelease, name string) bool {
	for _, a := range r.Assets {
		if a.Name == name {
			return true
		}
	}
	return false
}

func assetName() string {
	return fmt.Sprintf("homelabctl_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
}

func releaseVersion(tag string) string {
	return ensureV(strings.TrimPrefix(tag, tagPrefix))
}

// ensureV normalises toward the leading "v" that x/mod/semver requires.
func ensureV(v string) string {
	if strings.HasPrefix(v, "v") {
		return v
	}
	return "v" + v
}

// isNewer uses x/mod/semver rather than a hand-rolled comparison: a
// pairwise compare reads "10" as older than "2" and goes silent the
// moment any component reaches double digits. An unparseable version
// returns false, leaving the caller on a working binary.
func isNewer(latest, current string) bool {
	if !semver.IsValid(latest) || !semver.IsValid(current) {
		return false
	}
	return semver.Compare(latest, current) > 0
}

// installFrom writes beside the executable and atomically renames the complete
// download over it. On our macOS/Linux targets the running process keeps its
// old inode until exec, and failed downloads never remove the installed binary.
func installFrom(url string) error {
	resp, err := downloadClient.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download returned %s", resp.Status)
	}
	binPath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate executable: %w", err)
	}
	binPath, err = filepath.EvalSymlinks(binPath)
	if err != nil {
		return fmt.Errorf("resolve executable: %w", err)
	}
	return installArchive(resp.Body, binPath)
}

func installArchive(archive io.Reader, binPath string) error {
	gz, err := gzip.NewReader(archive)
	if err != nil {
		return fmt.Errorf("decompress: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("archive contained no homelabctl binary")
		}
		if err != nil {
			return fmt.Errorf("read archive: %w", err)
		}
		if h.Name != "homelabctl" && h.Name != "./homelabctl" {
			continue
		}
		if h.Typeflag != tar.TypeReg || h.Size <= 0 || h.Size > maxBinarySize {
			return fmt.Errorf("invalid binary entry: type %d, size %d", h.Typeflag, h.Size)
		}
		f, err := os.CreateTemp(filepath.Dir(binPath), ".homelabctl-update-*")
		if err != nil {
			return fmt.Errorf("stage update: %w", err)
		}
		tmp := f.Name()
		defer os.Remove(tmp)
		defer f.Close()
		if _, err := io.CopyN(f, tr, h.Size); err != nil {
			return fmt.Errorf("write update: %w", err)
		}
		// Consume the gzip trailer before installing: a truncated or corrupt
		// response can contain all binary bytes but still fail its checksum.
		n, err := io.Copy(io.Discard, io.LimitReader(gz, maxBinarySize+1))
		if err != nil || n > maxBinarySize {
			return fmt.Errorf("invalid archive trailer: bytes=%d, error=%v", n, err)
		}
		if err := f.Chmod(0o755); err != nil {
			return err
		}
		if err := f.Sync(); err != nil {
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		if err := os.Rename(tmp, binPath); err != nil {
			return fmt.Errorf("install new binary: %w", err)
		}
		return nil
	}
}
