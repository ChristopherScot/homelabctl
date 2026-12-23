package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/ChristopherScot/homelabctl/internal/config"
	"github.com/ChristopherScot/homelabctl/internal/render"
	"github.com/ChristopherScot/homelabctl/internal/textdiff"
	"github.com/spf13/cobra"
)

func diffCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "diff",
		Short: "show what rendering would change in deploy/",
		Long: "Compare a fresh render with the files on disk in deploy/<service>/.\n" +
			"Ignore blank lines, full-line comments and trailing spaces. Treat\n" +
			"image, digest and newTag fields alike and mask their values.\n\n" +
			"Exit 1 on differences or errors. To see changes to the masked fields,\n" +
			"save local edits first, then run homelabctl render and inspect git diff.",
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			path, err := findConfig()
			if err != nil {
				return err
			}
			return runDiff(path)
		},
	}
	return cmd
}

func runDiff(cfgPath string) error {
	c, err := config.Load(cfgPath)
	if err != nil {
		return err
	}

	dir := deployDir(cfgPath, c)
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("%s does not exist; run `homelabctl render` first", dir)
	}

	src, err := withServiceFiles(gitSource(cfgPath), c, cfgPath)
	if err != nil {
		return err
	}
	outs, err := render.All(c, src)
	if err != nil {
		return err
	}

	var changed []string
	for _, o := range outs {
		live, err := os.ReadFile(filepath.Join(dir, o.Path))
		switch {
		case os.IsNotExist(err):
			fmt.Printf("\n--- %s (new)\n", o.Path)
			printDiff("", o.Body)
			changed = append(changed, o.Path)
			continue
		case err != nil:
			return err
		}
		if normalise(string(live)) == normalise(o.Body) {
			continue
		}
		fmt.Printf("\n--- %s\n", o.Path)
		printDiff(string(live), o.Body)
		changed = append(changed, o.Path)
	}

	for _, extra := range unrenderedFiles(dir, outs) {
		fmt.Printf("\n--- %s (in the repo, not generated)\n", extra)
		changed = append(changed, extra)
	}

	if len(changed) == 0 {
		fmt.Printf("%s is up to date with %s\n", dir, cfgPath)
		return nil
	}
	sort.Strings(changed)
	return fmt.Errorf("%d file(s) differ: %s", len(changed), strings.Join(changed, ", "))
}

// Masking the key as well as the value makes tags and digests compare equal.
// CI runs render and git diff to catch manual image edits.
var imageLine = regexp.MustCompile(`(?m)^(\s*)(?:-\s+)?(?:image|digest|newTag):.*$`)

func maskImage(s string) string {
	return imageLine.ReplaceAllString(s, "${1}image: <managed by image-updater>")
}

func unrenderedFiles(dir string, outs []render.Output) []string {
	generated := map[string]bool{}
	for _, o := range outs {
		generated[o.Path] = true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var extra []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") || generated[e.Name()] {
			continue
		}
		extra = append(extra, e.Name())
	}
	sort.Strings(extra)
	return extra
}

// Keep indentation. It changes the YAML structure.
func normalise(s string) string {
	s = maskImage(s)
	var keep []string
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		keep = append(keep, strings.TrimRight(line, " "))
	}
	return strings.Join(keep, "\n")
}

// For --overwrite, show local edits including comments and blank lines. Only
// trailing newlines can disappear.
func printRawDiff(oldBody, newBody string) {
	old := strings.Split(strings.TrimRight(oldBody, "\n"), "\n")
	nw := strings.Split(strings.TrimRight(newBody, "\n"), "\n")
	for _, h := range textdiff.Hunks(old, nw) {
		for _, line := range h {
			fmt.Printf("  %s\n", line)
		}
	}
}

func printDiff(oldBody, newBody string) {
	old := strings.Split(normalise(oldBody), "\n")
	nw := strings.Split(normalise(newBody), "\n")
	for _, h := range textdiff.Hunks(old, nw) {
		for _, line := range h {
			fmt.Printf("  %s\n", line)
		}
	}
}
