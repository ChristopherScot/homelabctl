package main

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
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

	// Look up releases in the repository that contains this tool.
	repoName = "homelabctl"

	tagPrefix = ""

	maxBinarySize = 100 * 1024 * 1024
)

// Limit how long a slow GitHub request can delay startup.
var releaseClient = &http.Client{Timeout: 5 * time.Second}
var downloadClient = &http.Client{Timeout: 2 * time.Minute}

const updateRestartEnv = "_homelabctl_UPDATE_REEXEC"

// autoUpdate checks for a new release before Cobra runs. After installing
// one, exec starts the new binary with the same PID, arguments and streams.
func autoUpdate(root *cobra.Command) error {
	restarted := os.Getenv(updateRestartEnv) == strconv.Itoa(os.Getpid())
	os.Unsetenv(updateRestartEnv) // do not pass the one-use marker to child commands
	if restarted || version() == "dev" {
		return nil
	}
	// Let the update command handle its own check so --check stays read-only.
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
	// A failed restart must stop the command after we report the new version.
	if err := syscall.Exec(executable, os.Args, env); err != nil {
		return fmt.Errorf("start updated executable: %w", err)
	}
	return nil
}

type githubRelease struct {
	TagName string `json:"tag_name"`

	// The release list can include drafts and prereleases.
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

// latestRelease searches the first 100 releases. In a monorepo,
// the repository's latest release can belong to another tool.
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

// pickRelease takes the first stable release matching tagPrefix. With a
// nonempty prefix, fall back to the first stable release with this tool's
// archive so installs from before the tag change can still update.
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

// ensureV adds the leading v required by x/mod/semver.
func ensureV(v string) string {
	if strings.HasPrefix(v, "v") {
		return v
	}
	return "v" + v
}

// isNewer reports whether both versions are valid and latest is newer.
func isNewer(latest, current string) bool {
	if !semver.IsValid(latest) || !semver.IsValid(current) {
		return false
	}
	return semver.Compare(latest, current) > 0
}

// installFrom resolves symlinks before replacing the binary. installArchive
// stages the new file in the same directory so the rename is atomic.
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
		if err == io.EOF {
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
		// A damaged archive can contain the whole binary. Read through
		// the gzip trailer to check its checksum before installing.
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
